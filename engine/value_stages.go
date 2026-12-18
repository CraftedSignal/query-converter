package converter

import (
	"fmt"
	"slices"
	"strings"

	kql "github.com/craftedsignal/kql-parser"
	spl "github.com/craftedsignal/spl-parser"
)

type valueBinding struct {
	id, field, kind, expression string
	ordinal                     int
	inputScope                  string
}

type scalarScope struct {
	mode, parent string
	bindings     []string
	removed      []string
}

// Binding IDs and InputScopeID preserve authored evaluation order. In
// particular, SPL eval can read the previous comma assignment whereas KQL
// extend expressions all read the same input scope.
type bindingScalarTypes struct {
	language string
	scopes   map[string]scalarScope
	bindings map[string]valueBinding
	memo     map[string]scalarType
	visiting map[string]bool
}

func newBindingScalarTypes(language string) *bindingScalarTypes {
	return &bindingScalarTypes{language: language, scopes: map[string]scalarScope{}, bindings: map[string]valueBinding{}, memo: map[string]scalarType{}, visiting: map[string]bool{}}
}

// Re-infer a detached SPL expression after source metadata has been made an
// explicit value. Unchanged fields retain the native binding's proven type;
// explicit writes/removals in known override it, including an unknown write.
// spend reserves nodes, child edges and text before copying an argument array.
// No parser-owned node is changed.
func reinferSPLSourceScalar(x *scalarExpr, known map[string]scalarType, closed bool, spend func(int, int)) *scalarExpr {
	active := map[*scalarExpr]bool{}
	fallback := map[string]scalarType{}
	var clone func(*scalarExpr, int) *scalarExpr
	clone = func(x *scalarExpr, depth int) *scalarExpr {
		if !scalarOwnedArity(x) {
			panic(&conversionResourceError{"SPL metadata scalar proof encountered incomplete scalar ownership."})
		}
		spend(1+len(x.args), len(x.text))
		if depth > 128 || active[x] {
			panic(&conversionResourceError{"SPL metadata scalar proof encountered recursive or excessively deep ownership."})
		}
		active[x] = true
		defer delete(active, x)
		copy := *x
		copy.args = make([]*scalarExpr, len(x.args))
		for i, arg := range x.args {
			copy.args[i] = clone(arg, depth+1)
		}
		if x.kind == "field" {
			fallback[x.text] = x.valueType
		}
		return &copy
	}
	copy := clone(x, 0)
	inferScalar(copy, "spl", func(field string) scalarType {
		if fact, ok := known[field]; ok {
			return fact
		}
		if closed {
			return scalarType{nullable: true}
		}
		return fallback[field]
	})
	return normalizeScalar(copy)
}

func scalarOwnedArity(x *scalarExpr) bool {
	if x == nil {
		return false
	}
	switch x.kind {
	case "field", "string", "number", "bool":
		return len(x.args) == 0
	case "unary":
		return len(x.args) == 1
	case "binary":
		return len(x.args) == 2
	case "call":
		return len(x.args) > 0
	}
	return false
}
func kqlScalarTypes(q *kql.SemanticQuery) *bindingScalarTypes {
	r := newBindingScalarTypes("kql")
	for _, s := range q.Dataflow.Scopes {
		r.scopes[s.ID] = scalarScope{s.Mode, s.ParentID, s.BindingIDs, s.RemovedFields}
	}
	for _, b := range q.Dataflow.Bindings {
		r.bindings[b.ID] = valueBinding{b.ID, b.Field, b.Kind, b.Expression, b.Ordinal, b.InputScopeID}
	}
	return r
}
func splScalarTypes(q *spl.SemanticQuery) *bindingScalarTypes {
	r := newBindingScalarTypes("spl")
	for _, s := range q.Dataflow.Scopes {
		r.scopes[s.ID] = scalarScope{s.Mode, s.ParentID, s.BindingIDs, s.RemovedFields}
	}
	for _, b := range q.Dataflow.Bindings {
		r.bindings[b.ID] = valueBinding{b.ID, b.Field, b.Kind, b.Expression, b.Ordinal, b.InputScopeID}
	}
	return r
}
func (r *bindingScalarTypes) lookup(scopeID, field string) scalarType {
	unknown := scalarType{nullable: true}
	for hops := 0; scopeID != "" && hops <= len(r.scopes); hops++ {
		s, ok := r.scopes[scopeID]
		if !ok {
			return unknown
		}
		for i := len(s.bindings) - 1; i >= 0; i-- {
			b, ok := r.bindings[s.bindings[i]]
			if !ok || b.field != field {
				continue
			}
			if t, ok := r.memo[b.id]; ok {
				return t
			}
			if r.visiting[b.id] {
				return unknown
			}
			r.visiting[b.id] = true
			t := unknown
			switch b.kind {
			case "assignment", "alias", "passthrough", "group":
				if x, ok := parseTypedScalar(b.expression, r.language, func(name string) scalarType { return r.lookup(b.inputScope, name) }); ok {
					t = x.valueType
				}
			}
			delete(r.visiting, b.id)
			r.memo[b.id] = t
			return t
		}
		if slices.Contains(s.removed, field) || s.mode != "inherit" {
			return unknown
		}
		scopeID = s.parent
	}
	return unknown
}

func kqlValueStages(q *kql.SemanticQuery, stage kql.DataflowStage) ([]queryStage, error) {
	bindings := []valueBinding{}
	for _, id := range stage.BindingIDs {
		found := false
		for _, binding := range q.Dataflow.Bindings {
			if binding.ID == id && binding.StageID == stage.ID {
				bindings = append(bindings, valueBinding{id, binding.Field, binding.Kind, binding.Expression, binding.Ordinal, binding.InputScopeID})
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("A KQL stage binding is missing from the authoritative dataflow.")
		}
	}
	if len(bindings) == 0 && stage.Command == "project" {
		fields, ok := simpleFields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(stage.Source), "project")), ",")
		if ok {
			return []queryStage{{kind: "project", fields: fields}}, nil
		}
	}
	if stage.Command == "summarize" {
		terms := []aggregateTerm{}
		for _, binding := range bindings {
			if binding.kind != "aggregate" {
				continue
			}
			found := false
			for _, aggregate := range q.Aggregations {
				if aggregate.StageID == stage.ID && aggregate.BindingID == binding.id && aggregate.Column == binding.field {
					a, err := parseAggregate(aggregate.Function, aggregate.Field, aggregate.Column, binding.expression, "kql")
					if err != nil {
						return nil, err
					}
					terms = append(terms, a)
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("A KQL aggregation lacks matching typed parser metadata.")
			}
		}
		return aggregateStage(bindings, terms, "retain")
	}
	return bindingStages(bindings, stage.Command, "kql", kqlScalarTypes(q))
}
func splValueStages(q *spl.SemanticQuery, stage spl.DataflowStage) ([]queryStage, error) {
	bindings := []valueBinding{}
	for _, id := range stage.BindingIDs {
		found := false
		for _, binding := range q.Dataflow.Bindings {
			if binding.ID == id && binding.StageID == stage.ID {
				bindings = append(bindings, valueBinding{id, binding.Field, binding.Kind, binding.Expression, binding.Ordinal, binding.InputScopeID})
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("An SPL stage binding is missing from the authoritative dataflow.")
		}
	}
	if stage.Command == "stats" {
		terms := []aggregateTerm{}
		for _, binding := range bindings {
			if binding.kind != "aggregate" {
				continue
			}
			found := false
			for _, aggregate := range q.Aggregations {
				if aggregate.StageID == stage.ID && aggregate.BindingID == binding.id && aggregate.Column == binding.field && aggregate.Command == "stats" {
					a, err := parseAggregate(aggregate.Function, aggregate.Field, aggregate.Column, binding.expression, "spl")
					if err != nil {
						return nil, err
					}
					terms = append(terms, a)
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("An SPL aggregation lacks matching typed parser metadata.")
			}
		}
		return aggregateStage(bindings, terms, "drop")
	}
	return bindingStages(bindings, stage.Command, "spl", splScalarTypes(q))
}
func bindingStages(bindings []valueBinding, command, language string, types *bindingScalarTypes) ([]queryStage, error) {
	if len(bindings) == 0 {
		return nil, fmt.Errorf("This computed stage has no authoritative output bindings.")
	}
	slices.SortStableFunc(bindings, func(a, b valueBinding) int { return a.ordinal - b.ordinal })
	if language == "spl" && command == "eval" {
		if stage, ok := groupingBindingStage(bindings); ok {
			return []queryStage{stage}, nil
		}
	}
	assignments := []fieldAssignment{}
	fields := []string{}
	for _, binding := range bindings {
		if !fieldName.MatchString(binding.field) {
			return nil, fmt.Errorf("The stage output field cannot be mapped faithfully.")
		}
		fields = append(fields, binding.field)
		if command == "project" && binding.kind == "passthrough" {
			if field, ok := simpleFieldToken(binding.expression, language); ok && field == binding.field {
				continue
			}
			return nil, fmt.Errorf("A projected passthrough must retain its authoritative field identity.")
		}
		x, ok := parseTypedScalar(binding.expression, language, func(name string) scalarType { return types.lookup(binding.inputScope, name) })
		if !ok {
			return nil, fmt.Errorf("This computed expression needs an explicit typed operator/function mapping.")
		}
		if command == "project-rename" || command == "rename" {
			if binding.kind != "alias" || x.kind != "field" {
				return nil, fmt.Errorf("A rename must map one explicit field to another.")
			}
		} else if binding.kind != "assignment" {
			return nil, fmt.Errorf("This binding is not a typed scalar assignment.")
		}
		assignments = append(assignments, fieldAssignment{binding.field, x})
	}
	if command == "project-rename" || command == "rename" {
		return []queryStage{{kind: "rename", assignments: assignments}}, nil
	}
	stages, err := assignmentStages(assignments, language == "kql")
	if err != nil {
		return nil, err
	}
	if command == "project" {
		stages = append(stages, queryStage{kind: "project", fields: fields})
	}
	return stages, nil
}
func aggregateStage(bindings []valueBinding, terms []aggregateTerm, nullPolicy string) ([]queryStage, error) {
	groups := []valueBinding{}
	count := 0
	seen := map[string]bool{}
	for _, binding := range bindings {
		if seen[binding.field] {
			return nil, fmt.Errorf("Aggregate/group output names must be distinct.")
		}
		seen[binding.field] = true
		switch binding.kind {
		case "group":
			language := "spl"
			if nullPolicy == "retain" {
				language = "kql"
			}
			field, ok := simpleFieldToken(binding.expression, language)
			if !ok || field != binding.field || !fieldName.MatchString(binding.field) {
				return nil, fmt.Errorf("Computed grouping needs a typed preaggregation expression.")
			}
			groups = append(groups, binding)
		case "aggregate":
			count++
		default:
			return nil, fmt.Errorf("This aggregate stage contains an unrepresented output binding.")
		}
	}
	if count != len(terms) || count == 0 {
		return nil, fmt.Errorf("The full aggregate stage could not be reconstructed.")
	}
	slices.SortStableFunc(groups, func(a, b valueBinding) int { return a.ordinal - b.ordinal })
	fields := []string{}
	for _, group := range groups {
		fields = append(fields, group.field)
	}
	if len(fields) == 0 {
		nullPolicy = ""
	}
	return []queryStage{{kind: "aggregate", fields: fields, aggregates: terms, groupNullPolicy: nullPolicy}}, nil
}

func foldSPLSumDefaults(p *parsedSource, q *spl.SemanticQuery, stage spl.DataflowStage) bool {
	if len(p.stages) == 0 || p.stages[len(p.stages)-1].kind != "aggregate" || len(stage.BindingIDs) == 0 {
		return false
	}
	aggregates := slices.Clone(p.stages[len(p.stages)-1].aggregates)
	for _, id := range stage.BindingIDs {
		var binding *spl.FieldBinding
		for i := range q.Dataflow.Bindings {
			if q.Dataflow.Bindings[i].ID == id && q.Dataflow.Bindings[i].StageID == stage.ID {
				binding = &q.Dataflow.Bindings[i]
				break
			}
		}
		if binding == nil || binding.Kind != "assignment" {
			return false
		}
		value, ok := parseScalar(binding.Expression, "spl")
		if !ok || !scalarCall(value, "coalesce", 2) || value.args[0].kind != "field" || value.args[0].text != binding.Field || value.args[1].kind != "number" || value.args[1].text != "0" {
			return false
		}
		found := false
		for i := range aggregates {
			if aggregates[i].function == "sum" && aggregates[i].column == binding.Field {
				aggregates[i].empty = "zero"
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	p.stages[len(p.stages)-1].aggregates = aggregates
	return true
}

func normalizeAggregateDefaults(stages []queryStage) []queryStage {
	stages = normalizeGroupingPolicies(stages)
	for i := range stages {
		if stages[i].kind != "aggregate" || len(stages[i].fields) == 0 {
			continue
		}
		stages[i].aggregates = slices.Clone(stages[i].aggregates)
		for j, a := range stages[i].aggregates {
			if a.function == "avg" && (priorNonNull(stages[:i], a.field) || stages[i].groupNullPolicy == "drop" && slices.Contains(stages[i].fields, a.field)) {
				stages[i].aggregates[j].empty = "nonempty"
			}
		}
	}
	return stages
}
func priorNonNull(stages []queryStage, field string) bool {
	for i := len(stages) - 1; i >= 0; i-- {
		s := stages[i]
		switch s.kind {
		case "filter":
			if filterProvesNonNull(s.expression, field) {
				return true
			}
		case "assign", "rename":
			for _, a := range s.assignments {
				if a.field == field || s.kind == "rename" && a.value.text == field {
					return false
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
		case "aggregate", "union", "append", "join":
			return false
		}
	}
	return false
}
func filterProvesNonNull(f *filter, field string) bool {
	if f == nil {
		return false
	}
	switch f.op {
	case "eq", "gt", "ge", "lt", "le", "glob":
		return f.field == field && (f.kind == "number" || f.kind == "string" || f.kind == "bool" || f.kind == "field")
	case "and":
		for _, child := range f.children {
			if filterProvesNonNull(child, field) {
				return true
			}
		}
	case "or":
		if len(f.children) == 0 {
			return false
		}
		for _, child := range f.children {
			if !filterProvesNonNull(child, field) {
				return false
			}
		}
		return true
	case "not":
		return len(f.children) == 1 && f.children[0].op == "isnull" && f.children[0].field == field
	}
	return false
}
