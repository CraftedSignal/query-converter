package converter

import (
	"fmt"
	"slices"
	"strings"

	leql "github.com/craftedsignal/leql-parser"
)

type leqlColumn struct{ source, output string }

func leqlProjectionStages(projections []leql.Projection) ([]queryStage, error) {
	fields, copies := []string{}, []fieldAssignment{}
	for _, projection := range projections {
		field := projection.Field
		if field == "" {
			return nil, fmt.Errorf("LEQL SELECT needs an authoritative key literal.")
		}
		if strings.Contains(field, ".") {
			return nil, fmt.Errorf("LEQL dotted keys can address nested values, including quoted SELECT keys. An explicit field mapping must preserve this access before selecting a flat target column.")
		}
		output := field
		if projection.Alias != "" {
			output = projection.Alias
		}
		if slices.Contains(fields, output) {
			return nil, fmt.Errorf("Duplicate SELECT output names need an explicit target schema policy.")
		}
		fields = append(fields, output)
		if output != field {
			copies = append(copies, fieldAssignment{field: output, value: &scalarExpr{kind: "field", text: field, flatField: true, valueType: scalarType{nullable: true}}})
		}
	}
	stages, err := assignmentStages(copies, true)
	if err != nil || len(stages) == 1 && stages[0].assignmentPolicy == assignmentSnapshot {
		// SELECT aliases read a single input snapshot. Once the output schema is
		// closed by SELECT, transient keys may safely replace unused input keys:
		// every referenced input and returned key is excluded from allocation,
		// and the final projection removes all transient keys.
		if _, invalid := assignmentStages(copies, false); invalid != nil {
			return nil, invalid
		}
		used := map[string]bool{}
		for _, projection := range projections {
			used[projection.Field] = true
			used[projection.Alias] = true
		}
		snapshot, outputs := []fieldAssignment{}, []fieldAssignment{}
		for _, copy := range copies {
			key := ""
			for i := 1; key == ""; i++ {
				candidate := fmt.Sprintf("__qc_select_source_%d", i)
				if !used[candidate] {
					key, used[candidate] = candidate, true
				}
			}
			snapshot = append(snapshot, fieldAssignment{field: key, value: copy.value})
			outputs = append(outputs, fieldAssignment{field: copy.field, value: &scalarExpr{kind: "field", text: key, flatField: true, valueType: scalarType{nullable: true}}})
		}
		stages, _ = assignmentStages(snapshot, false)
		assignments, _ := assignmentStages(outputs, false)
		stages = append(stages, assignments...)
	}
	return append(stages, queryStage{kind: "project", fields: fields}), nil
}

// SELECT is syntactically first in LEQL but WHERE reads input keys before
// aliases/projection. Track every column copy back to its input identity before
// moving a filter. A closed projection never makes a removed key visible again.
func leqlPlanColumns(p parsedSource) ([]leqlColumn, *filter, error) {
	columns, visible, removed := map[string]string{}, []string{}, map[string]bool{}
	closed, changed := false, false
	resolve := func(name string) (string, error) {
		if removed[name] || closed && !slices.Contains(visible, name) {
			return "", fmt.Errorf("LEQL SELECT cannot read removed column %q before moving its filter/projection.", name)
		}
		if original, ok := columns[name]; ok {
			return original, nil
		}
		return name, nil
	}
	var body *filter
	for _, stage := range p.stages {
		if reason := structuredFieldMappingReason(stage.fieldAccesses); reason != "" {
			return nil, nil, fmt.Errorf("%s", reason)
		}
		switch stage.kind {
		case "filter":
			f, err := leqlInputFilter(stage.expression, resolve)
			if err != nil {
				return nil, nil, err
			}
			if body == nil {
				body = f
			} else {
				body = group("and", body, f)
			}
		case "assign":
			if stage.assignmentPolicy == assignmentSnapshot {
				return nil, nil, fmt.Errorf("LEQL snapshot aliases need an explicit input-key snapshot lowering.")
			}
			changed = true
			for _, a := range stage.assignments {
				if a.value == nil || a.value.kind != "field" || strings.Contains(a.value.text, ".") && !a.value.flatField {
					return nil, nil, fmt.Errorf("LEQL SELECT aliases key literals; this computed result needs a typed runtime expression counterpart.")
				}
				original, err := resolve(a.value.text)
				if err != nil {
					return nil, nil, err
				}
				columns[a.field], removed[a.field] = original, false
				if closed && !slices.Contains(visible, a.field) {
					visible = append(visible, a.field)
				}
			}
		case "rename":
			changed = true
			copies, destinations := map[string]string{}, map[string]string{}
			for _, a := range stage.assignments {
				if a.value == nil || a.value.kind != "field" {
					return nil, nil, fmt.Errorf("A SELECT rename needs an authoritative source key.")
				}
				original, err := resolve(a.value.text)
				if err != nil {
					return nil, nil, err
				}
				copies[a.field], destinations[a.value.text] = original, a.field
			}
			for source := range destinations {
				delete(columns, source)
				removed[source] = true
			}
			for output, original := range copies {
				columns[output], removed[output] = original, false
			}
			for i, field := range visible {
				if destination, ok := destinations[field]; ok {
					visible[i] = destination
				}
			}
		case "project":
			selected := map[string]string{}
			for _, field := range stage.fields {
				if _, duplicate := selected[field]; duplicate {
					return nil, nil, fmt.Errorf("Duplicate projected names need an explicit output schema.")
				}
				original, err := resolve(field)
				if err != nil {
					return nil, nil, err
				}
				selected[field] = original
			}
			columns, visible, closed, changed = selected, slices.Clone(stage.fields), true, true
		case "drop":
			changed = true
			for _, field := range stage.fields {
				delete(columns, field)
				removed[field] = true
			}
			visible = slices.DeleteFunc(visible, func(field string) bool { return slices.Contains(stage.fields, field) })
		default:
			return nil, nil, fmt.Errorf("LEQL SELECT cannot absorb the ordered %q stage into an event key selection.", stage.kind)
		}
	}
	if changed && (!closed || len(visible) == 0) {
		return nil, nil, fmt.Errorf("A LEQL key selection needs an explicit nonempty output schema; it cannot enumerate unknown event fields.")
	}
	if body == nil {
		return nil, nil, fmt.Errorf("The pinned LEQL SELECT profile requires WHERE; no verified all-events predicate is represented here.")
	}
	result := []leqlColumn{}
	for _, field := range visible {
		result = append(result, leqlColumn{source: columns[field], output: field})
	}
	return result, body, nil
}

func leqlInputFilter(f *filter, resolve func(string) (string, error)) (*filter, error) {
	if f == nil {
		return nil, nil
	}
	copy := *f
	if f.field != "" {
		var err error
		copy.field, err = resolve(f.field)
		if err != nil {
			return nil, err
		}
	}
	if f.kind == "field" {
		var err error
		copy.value, err = resolve(f.value)
		if err != nil {
			return nil, err
		}
	}
	copy.children = make([]*filter, len(f.children))
	for i, child := range f.children {
		var err error
		copy.children[i], err = leqlInputFilter(child, resolve)
		if err != nil {
			return nil, err
		}
	}
	return &copy, nil
}

func lowerLEQLProjection(p parsedSource) (parsedSource, error) {
	columns, body, err := leqlPlanColumns(p)
	if err != nil {
		return p, err
	}
	projections := []leql.Projection{}
	for _, column := range columns {
		projection := leql.Projection{Field: column.source}
		if column.source != column.output {
			projection.Alias = column.output
		}
		projections = append(projections, projection)
	}
	stages := []queryStage{{kind: "filter", expression: body}}
	if len(projections) > 0 {
		selection, err := leqlProjectionStages(projections)
		if err != nil {
			return p, err
		}
		stages = append(stages, selection...)
	}
	p.stages = stages
	return p, nil
}

func leqlSelectKey(field string) (string, bool) {
	if fieldName.MatchString(field) && !strings.Contains(field, ".") {
		switch strings.ToLower(field) {
		case "select", "where", "from", "as", "and", "or", "not", "groupby", "calculate", "sort", "limit", "having", "timeslice", "loose":
		default:
			return field, true
		}
	}
	return quotedLEQL(field)
}

func validateLEQLProjection(p parsedSource) error {
	columns, body, err := leqlPlanColumns(p)
	if err != nil {
		return err
	}
	for _, column := range columns {
		if strings.Contains(column.source, ".") {
			return fmt.Errorf("LEQL dotted input keys address nested values; quoting does not prove a flat column mapping. Supply an explicit field mapping before translating this selection.")
		}
		if _, ok := leqlSelectKey(column.source); !ok {
			return fmt.Errorf("The SELECT key needs unambiguous LEQL key quoting.")
		}
		if _, ok := leqlSelectKey(column.output); !ok {
			return fmt.Errorf("The SELECT output name needs unambiguous LEQL alias quoting.")
		}
	}
	if leqlNestedKey(body) {
		return fmt.Errorf("LEQL dotted input keys address nested values; an explicit field mapping is required to preserve this predicate's column identity.")
	}
	return validateFilter(lowerFilterTruth(body, "leql"), "leql")
}

func leqlNestedKey(f *filter) bool {
	if f == nil {
		return false
	}
	if strings.Contains(f.field, ".") || f.kind == "field" && strings.Contains(f.value, ".") {
		return true
	}
	for _, child := range f.children {
		if leqlNestedKey(child) {
			return true
		}
	}
	return false
}

func emitLEQLProjection(p parsedSource) string {
	columns, body, _ := leqlPlanColumns(p)
	var out strings.Builder
	if len(columns) > 0 {
		parts := []string{}
		for _, column := range columns {
			part, _ := leqlSelectKey(column.source)
			if column.source != column.output {
				alias, _ := leqlSelectKey(column.output)
				part += " as " + alias
			}
			parts = append(parts, part)
		}
		out.WriteString("select(" + strings.Join(parts, ", ") + ") ")
	}
	out.WriteString("where(" + emitFilter(body, "leql") + ")")
	return out.String()
}
