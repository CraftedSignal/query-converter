package converter

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	kql "github.com/craftedsignal/kql-parser"
)

// KQL reports an unresolved column after a closed projection as a source error;
// SPL instead permits missing-field reads. This check is deliberately attached
// to reconstructed KQL sources, rather than target-independent validation.
type kqlScopeIssue struct{ invalid, mapping string }

func validateKQLClosedScopes(ctx context.Context, native *kql.SemanticQuery, p parsedSource) *kqlScopeIssue {
	if !p.complete || p.invalid != "" || len(native.Errors) != 0 || !kqlScopePlanTyped(p) || !kqlScopePlanReconstructed(ctx, native, p) {
		return nil
	}
	_, issue := kqlClosedScope(ctx, p)
	return issue
}

func kqlScopePlanReconstructed(ctx context.Context, native *kql.SemanticQuery, p parsedSource) bool {
	if p.unsupported == "" {
		return true
	}
	// Unresolved native binding can mark dataflow incomplete even though its
	// source-owned stages have complete typed reconstructions. Prove coverage
	// command by command; neither a diagnostic string nor p.stages alone proves
	// that an opaque stage was not omitted between the schema and the read.
	if native.Dataflow == nil || len(native.DataSources) != 1 || len(native.LetStatements) != 0 || len(native.LetDeclarations) != 0 || native.BindingGraph != nil || len(native.Joins) != 0 || len(native.DataSourcePatterns) != 0 || len(native.Pipelines) != 1 {
		return false
	}
	root := native.Pipelines[0]
	if root.Parent != -1 || root.Source != native.DataSources[0] || !plainTableName.MatchString(root.Source) || root.Operators != len(native.Dataflow.Stages) {
		return false
	}
	covered := 0
	seen := map[string]bool{}
	for i, stage := range native.Dataflow.Stages {
		if ctx.Err() != nil || stage.ID == "" || seen[stage.ID] || stage.Pipeline != 0 || stage.PipeStage != i {
			return false
		}
		seen[stage.ID] = true
		var expected []queryStage
		source := strings.TrimSpace(stage.Source)
		switch stage.Command {
		case "where":
			expression, ok := kqlOwnedFilter(native, stage.ID)
			if !ok || expression == nil {
				return false
			}
			expected = []queryStage{{kind: "filter", expression: expression}}
		case "take", "limit":
			count, ok := countAfterCommand(source, stage.Command)
			if !ok {
				return false
			}
			expected = []queryStage{{kind: "limit", count: count}}
		case "sort", "order":
			keys, ok := parseSort(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(source, stage.Command)), "by")), true)
			if !ok {
				return false
			}
			expected = []queryStage{{kind: "sort", sorting: keys}}
		case "extend", "project", "project-rename", "summarize":
			var err error
			expected, err = kqlValueStages(native, stage)
			if err != nil {
				return false
			}
		case "project-away":
			fields, ok := simpleFields(strings.TrimSpace(strings.TrimPrefix(source, "project-away")), ",")
			if !ok {
				return false
			}
			expected = []queryStage{{kind: "drop", fields: fields}}
		default:
			return false
		}
		accesses, err := kqlStageFieldAccesses(ctx, stage)
		if err != nil || covered+len(expected) > len(p.stages) {
			return false
		}
		for _, reconstructed := range expected {
			reconstructed.fieldAccesses = accesses
			if !reflect.DeepEqual(reconstructed, p.stages[covered]) {
				return false
			}
			covered++
		}
	}
	return covered == len(p.stages)
}

// Refuse to infer invalidity from a partial expression or an access flattened
// by native metadata. Such plans retain their existing unsupported diagnosis.
func kqlScopePlanTyped(p parsedSource) bool {
	var typedFilter func(*filter) bool
	typedFilter = func(f *filter) bool {
		if f == nil {
			return true
		}
		if f.op == "unsupported" {
			return false
		}
		for _, child := range f.children {
			if !typedFilter(child) {
				return false
			}
		}
		return true
	}
	for _, stage := range p.stages {
		if structuredFieldMappingReason(stage.fieldAccesses) != "" {
			return false
		}
		switch stage.kind {
		case "filter":
			if !typedFilter(stage.expression) {
				return false
			}
		case "assign", "rename", "project", "drop", "aggregate", "sort", "limit", "union", "append", "join":
		default:
			return false
		}
		for _, branch := range stage.branches {
			if !branch.complete || branch.unsupported != "" || !kqlScopePlanTyped(branch) {
				return false
			}
		}
	}
	return true
}

// The input starts open, but explicit removals still establish negative facts.
// A closed inventory lists every possible authored output; UNION can additionally
// synthesize type/collision suffixes, whose external type profile is unknown.
type kqlScopeInventory struct {
	closed                     bool
	names, absent, suffixBases map[string]bool
	openSuffixBases            bool
}

func newKQLScopeInventory() kqlScopeInventory {
	return kqlScopeInventory{names: map[string]bool{}, absent: map[string]bool{}, suffixBases: map[string]bool{}}
}
func (s kqlScopeInventory) canDerive(name string) bool {
	// An open UNION input may contain any unmentioned base column. Do not
	// mistake a possible type/collision-derived name for an explicit absence.
	if s.openSuffixBases {
		if underscore := strings.LastIndexByte(name, '_'); underscore > 0 && kqlUnionTypeSuffix(name[underscore:]) {
			return true
		}
	}
	for base := range s.suffixBases {
		if strings.HasPrefix(name, base) && kqlUnionTypeSuffix(name[len(base):]) {
			return true
		}
	}
	return false
}

// Kusto UNION uses canonical scalar type suffixes, followed by optional
// collision numbers. Nested unions can repeat that transformation. An arbitrary
// prefix match would incorrectly admit a_nonsense after projecting only a.
// https://learn.microsoft.com/en-us/kusto/query/union-operator
// https://learn.microsoft.com/en-us/kusto/query/scalar-data-types/
func kqlUnionTypeSuffix(suffix string) bool {
	if suffix == "" {
		return false
	}
	for suffix != "" {
		if suffix[0] != '_' {
			return false
		}
		suffix = suffix[1:]
		i := 0
		for i < len(suffix) && suffix[i] >= 'a' && suffix[i] <= 'z' {
			i++
		}
		switch suffix[:i] {
		case "bool", "datetime", "decimal", "dynamic", "guid", "int", "long", "real", "string", "timespan":
		default:
			return false
		}
		suffix = suffix[i:]
		for len(suffix) > 0 && suffix[0] >= '0' && suffix[0] <= '9' {
			suffix = suffix[1:]
		}
	}
	return true
}
func (s kqlScopeInventory) missing(name string) bool {
	return s.absent[name] || s.closed && !s.names[name] && !s.canDerive(name)
}
func (s kqlScopeInventory) write(name string) {
	delete(s.absent, name)
	s.names[name] = true
}
func (s kqlScopeInventory) remove(name string) {
	delete(s.names, name)
	s.absent[name] = true
}

func unionKQLScopeInventories(inputs []kqlScopeInventory) kqlScopeInventory {
	result := newKQLScopeInventory()
	result.closed = true
	candidates := map[string]bool{}
	occurrences := map[string]int{}
	for _, input := range inputs {
		result.closed = result.closed && input.closed
		result.openSuffixBases = result.openSuffixBases || !input.closed || input.openSuffixBases
		for name := range input.names {
			result.names[name] = true
			occurrences[name]++
		}
		for base := range input.suffixBases {
			result.suffixBases[base] = true
		}
		for name := range input.absent {
			candidates[name] = true
		}
	}
	for name, count := range occurrences {
		if count > 1 {
			result.suffixBases[name] = true
		}
	}
	for name := range candidates {
		absent := true
		for _, input := range inputs {
			absent = absent && input.missing(name)
		}
		// Even when every input removes a_string, UNION can synthesize it
		// from differently typed a columns (and a_long1 on name collision).
		if absent && !result.canDerive(name) {
			result.absent[name] = true
		}
	}
	return result
}

func joinKQLScopeInventories(left, right kqlScopeInventory, stage queryStage) kqlScopeInventory {
	unknown := newKQLScopeInventory()
	if !left.closed || !right.closed || left.openSuffixBases || right.openSuffixBases || len(left.suffixBases) > 0 || len(right.suffixBases) > 0 {
		return unknown
	}
	keys := map[string]bool{}
	for _, key := range stage.fields {
		if !left.names[key] || !right.names[key] || left.names[key+"1"] || right.names[key+"1"] {
			return unknown
		}
		keys[key] = true
	}
	if len(keys) == 0 {
		return unknown
	}
	for name := range right.names {
		if left.names[name] && !keys[name] {
			return unknown
		}
	}
	result := newKQLScopeInventory()
	result.closed = true
	for name := range left.names {
		result.names[name] = true
	}
	for name := range right.names {
		if !keys[name] {
			result.names[name] = true
		} else if stage.keepRightKeys {
			result.names[name+"1"] = true
		}
	}
	return result
}

func kqlClosedScope(ctx context.Context, p parsedSource) (kqlScopeInventory, *kqlScopeIssue) {
	if p.invalid != "" {
		return newKQLScopeInventory(), &kqlScopeIssue{invalid: p.invalid}
	}
	fields := newKQLScopeInventory()
	for _, stage := range p.stages {
		if ctx.Err() != nil {
			return newKQLScopeInventory(), nil
		}
		read := func(field string) *kqlScopeIssue {
			if field != "" && fields.missing(field) {
				return &kqlScopeIssue{invalid: fmt.Sprintf("KQL column %q is not available in this input schema. Expressions must read retained columns; assignments in one EXTEND read the original input snapshot.", field)}
			}
			if field != "" && !fields.names[field] && fields.canDerive(field) {
				return &kqlScopeIssue{mapping: fmt.Sprintf("UNION-derived column %q requires an explicit source type and target schema mapping; a type/collision-generated KQL column cannot be treated as an authored SPL field.", field)}
			}
			return nil
		}
		var scalarRead func(*scalarExpr) *kqlScopeIssue
		scalarRead = func(x *scalarExpr) *kqlScopeIssue {
			if x == nil {
				return nil
			}
			if x.kind == "field" {
				return read(x.text)
			}
			for _, arg := range x.args {
				if invalid := scalarRead(arg); invalid != nil {
					return invalid
				}
			}
			return nil
		}
		var filterRead func(*filter) *kqlScopeIssue
		filterRead = func(f *filter) *kqlScopeIssue {
			if f == nil {
				return nil
			}
			if invalid := read(f.field); invalid != nil {
				return invalid
			}
			if f.kind == "field" {
				if invalid := read(f.value); invalid != nil {
					return invalid
				}
			}
			for _, child := range f.children {
				if invalid := filterRead(child); invalid != nil {
					return invalid
				}
			}
			return nil
		}
		switch stage.kind {
		case "filter":
			if invalid := filterRead(stage.expression); invalid != nil {
				return newKQLScopeInventory(), invalid
			}
		case "sort":
			for _, key := range stage.sorting {
				if invalid := read(key.field); invalid != nil {
					return newKQLScopeInventory(), invalid
				}
			}
		case "assign", "rename":
			// assignmentStages has already lowered KQL snapshot dependencies to
			// a safe sequence. Check all reads before publishing any destination.
			for _, assignment := range stage.assignments {
				if invalid := scalarRead(assignment.value); invalid != nil {
					return newKQLScopeInventory(), invalid
				}
			}
			if stage.kind == "rename" {
				for _, assignment := range stage.assignments {
					fields.remove(assignment.value.text)
				}
			}
			for _, assignment := range stage.assignments {
				fields.write(assignment.field)
			}
		case "project", "aggregate":
			for _, field := range stage.fields {
				if invalid := read(field); invalid != nil {
					return newKQLScopeInventory(), invalid
				}
			}
			for _, aggregate := range stage.aggregates {
				if invalid := read(aggregate.field); invalid != nil {
					return newKQLScopeInventory(), invalid
				}
			}
			fields = newKQLScopeInventory()
			fields.closed = true
			for _, field := range stage.fields {
				fields.write(field)
			}
			for _, aggregate := range stage.aggregates {
				fields.write(aggregate.column)
			}
		case "drop":
			for _, field := range stage.fields {
				fields.remove(field)
			}
		case "union", "append", "join":
			inputs := []kqlScopeInventory{fields}
			for _, branch := range stage.branches {
				inventory, invalid := kqlClosedScope(ctx, branch)
				if invalid != nil {
					return newKQLScopeInventory(), invalid
				}
				inputs = append(inputs, inventory)
			}
			if stage.kind == "join" {
				if len(inputs) == 2 {
					fields = joinKQLScopeInventories(inputs[0], inputs[1], stage)
				} else {
					fields = newKQLScopeInventory()
				}
			} else {
				fields = unionKQLScopeInventories(inputs)
			}
		}
	}
	return fields, nil
}
