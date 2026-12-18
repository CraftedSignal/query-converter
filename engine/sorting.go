package converter

import (
	"fmt"
	"slices"
	"strings"

	spl "github.com/craftedsignal/spl-parser"
)

func normalizedSortStage(prior []queryStage, stage queryStage) queryStage {
	stage.sorting = slices.Clone(stage.sorting)
	for i, key := range stage.sorting {
		if sortFieldNonNull(prior, key.field) {
			stage.sorting[i].nullOrder = "nonnull"
		}
	}
	return stage
}

func sortFieldNonNull(stages []queryStage, field string) bool {
	if priorNonNull(stages, field) {
		return true
	}
	for i := len(stages) - 1; i >= 0; i-- {
		s := stages[i]
		switch s.kind {
		case "assign", "rename":
			for _, a := range s.assignments {
				if a.field == field || s.kind == "rename" && a.value.text == field {
					return s.kind == "assign" && (a.value.kind == "number" || a.value.kind == "string" || a.value.kind == "bool")
				}
			}
		case "project":
			if !slices.Contains(s.fields, field) {
				return false
			}
		case "drop":
			if slices.Contains(s.fields, field) {
				return false
			}
		case "aggregate":
			for _, a := range s.aggregates {
				if a.column == field {
					return a.function == "count" || a.empty == "zero"
				}
			}
			return s.groupNullPolicy == "drop" && slices.Contains(s.fields, field)
		case "union", "append", "join":
			return false
		}
	}
	return false
}

func sortNullMode(stage queryStage) string {
	first, last := false, false
	for _, key := range stage.sorting {
		first = first || key.nullOrder == "first"
		last = last || key.nullOrder == "last" || key.nullOrder == ""
	}
	if first && last {
		return "mixed"
	}
	if first {
		return "first"
	}
	return "last"
}

func emitSortStage(prior []queryStage, stage queryStage, language string) string {
	stage = normalizedSortStage(prior, stage)
	parts := []string{}
	mode := sortNullMode(stage)
	var out strings.Builder
	helpers := []string{}
	assignments := []string{}
	used, _ := closedPlanFields(parsedSource{stages: prior})
	candidate := 1
	for _, key := range stage.sorting {
		if language == "spl" && mode == "mixed" && key.nullOrder == "first" {
			var helper string
			for {
				helper = fmt.Sprintf("__qc_sort_null_%d", candidate)
				candidate++
				if !slices.Contains(used, helper) {
					break
				}
			}
			used, helpers = append(used, helper), append(helpers, helper)
			assignments = append(assignments, helper+"=if(isnull("+quotedField(key.field, language)+"), 1, 0)")
			parts = append(parts, "-"+helper)
		}
		field := quotedField(key.field, language)
		desc := key.descending
		if language == "spl" && mode == "first" {
			desc = !desc
		}
		switch language {
		case "spl", "eql":
			if desc {
				field = "-" + field
			} else if language == "spl" {
				field = "+" + field
			}
		case "kql":
			if desc {
				field += " desc"
			} else {
				field += " asc"
			}
			if desc && key.nullOrder == "first" || !desc && key.nullOrder == "last" {
				field += " nulls " + key.nullOrder
			}
		}
		parts = append(parts, field)
	}
	switch language {
	case "spl":
		if len(assignments) > 0 {
			out.WriteString(" | eval " + strings.Join(assignments, ", "))
		}
		out.WriteString(" | sort 0 " + strings.Join(parts, ", "))
		if mode == "first" {
			out.WriteString(" | reverse")
		}
		if len(helpers) > 0 {
			out.WriteString(" | fields - " + strings.Join(helpers, " "))
		}
	case "kql":
		out.WriteString(" | sort by " + strings.Join(parts, ", "))
	case "eql":
		out.WriteString(" | sort " + strings.Join(parts, ", "))
	}
	return out.String()
}

// Only a complete, owned eval→unbounded sort→exact helper drop can establish
// an encoded sort policy. A closed input schema proves that eval/drop cannot
// destroy pre-existing event columns. Native bindings own the parsed scalars.
func splSortNullEnvelope(prior parsedSource, q *spl.SemanticQuery, start int) (queryStage, bool) {
	failure := func() (queryStage, bool) { return queryStage{}, false }
	knownFields, known := closedPlanFields(prior)
	if !known || q.Dataflow == nil || start+2 >= len(q.Dataflow.Stages) {
		return failure()
	}
	encode, sortStage, drop := q.Dataflow.Stages[start], q.Dataflow.Stages[start+1], q.Dataflow.Stages[start+2]
	if encode.Command != "eval" || sortStage.Command != "sort" || drop.Command != "fields" || encode.Pipeline != sortStage.Pipeline || encode.Pipeline != drop.Pipeline {
		return failure()
	}
	bindings := []spl.FieldBinding{}
	for _, b := range q.Dataflow.Bindings {
		if b.StageID == encode.ID {
			bindings = append(bindings, b)
		}
	}
	if len(bindings) == 0 || len(bindings) != len(encode.BindingIDs) {
		return failure()
	}
	helpers, fields := []string{}, map[string]string{}
	for i, b := range bindings {
		x, ok := parseGroupingScalar(b.Expression)
		if b.ID != encode.BindingIDs[i] || b.Kind != "assignment" || slices.Contains(knownFields, b.Field) || !fieldName.MatchString(b.Field) || !ok || !scalarCall(x, "if", 3) || !scalarCall(x.args[0], "isnull", 1) || !groupingField(x.args[0].args[0]) || !groupingNumber(x.args[1], "1") || !groupingNumber(x.args[2], "0") || !slices.Contains(knownFields, x.args[0].args[0].text) {
			return failure()
		}
		if _, duplicate := fields[b.Field]; duplicate {
			return failure()
		}
		fields[b.Field] = x.args[0].args[0].text
		helpers = append(helpers, b.Field)
	}
	sortText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sortStage.Source), "sort"))
	words := strings.Fields(sortText)
	if len(words) < 2 || words[0] != "0" {
		return failure()
	}
	keys, ok := parseSPLSort(strings.TrimSpace(strings.TrimPrefix(sortText, "0")))
	if !ok {
		return failure()
	}
	logical := []sortField{}
	seen := []string{}
	for i := 0; i < len(keys); i++ {
		key := keys[i]
		if field, rank := fields[key.field]; rank {
			if !key.descending || i+1 >= len(keys) || keys[i+1].field != field || slices.Contains(seen, key.field) {
				return failure()
			}
			seen = append(seen, key.field)
			i++
			key = keys[i]
			key.nullOrder = "first"
		}
		if _, rank := fields[key.field]; rank {
			return failure()
		}
		logical = append(logical, key)
	}
	if !slices.Equal(seen, helpers) {
		return failure()
	}
	dropText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(drop.Source), "fields"))
	if !strings.HasPrefix(dropText, "- ") {
		return failure()
	}
	dropped, ok := simpleFields(strings.TrimSpace(dropText[1:]), " ")
	if !ok || !slices.Equal(dropped, helpers) {
		return failure()
	}
	return queryStage{kind: "sort", sorting: logical}, true
}
