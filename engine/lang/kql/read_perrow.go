package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// KQL has no step that adds a group's aggregates to each of its rows. The way
// to write one names the input with "as" and looks its summary up again:
//
//	| as N | lookup kind=leftouter (N | summarize ... by k) on k
//
// and, without keys, with a constant column to look up:
//
//	| as N | extend _key = 1
//	| lookup kind=leftouter (N | summarize ... | extend _key = 1) on _key
//	| project-away _key

// perRowKey is the constant column that carries an aggregation without keys.
const perRowKey = "_key"

// perRow reads these steps back as one aggregation per row.
func perRow(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	for i := 0; i < len(stages); i++ {
		if dedup, used := readKeepMissing(stages[i:]); dedup != nil {
			out = append(out, dedup)
			i += used - 1
			continue
		}
		if agg, used := readPerRow(stages[i:]); agg != nil {
			out = append(out, agg)
			i += used - 1
			continue
		}
		out = append(out, stages[i])
	}
	return out
}

func readPerRow(stages []plan.Stage) (*plan.Aggregate, int) {
	name, ok := asName(stages[0])
	if !ok || len(stages) < 2 {
		return nil, 0
	}
	at, keyed := 1, true
	if constantKey(stages[at]) {
		at, keyed = 2, false
	}
	if at >= len(stages) {
		return nil, 0
	}
	look, ok := stages[at].(*plan.Lookup)
	if !ok || look.Right == nil || look.Out != nil {
		return nil, 0
	}
	source := look.Right.Source
	if source.Kind != plan.SourceNamed && source.Kind != plan.SourceLet || len(source.Names) != 1 || source.Names[0] != name {
		return nil, 0
	}
	inner := look.Right.Stages
	if !keyed {
		if len(inner) == 0 || !constantKey(inner[len(inner)-1]) || at+1 >= len(stages) || !dropsKey(stages[at+1]) ||
			len(look.Keys) != 1 || look.Keys[0] != (plan.JoinKey{Left: perRowKey, Right: perRowKey}) {
			return nil, 0
		}
		inner = inner[:len(inner)-1]
	}
	var guards []plan.Expr
	for len(inner) > 1 {
		filter, ok := inner[0].(*plan.Filter)
		if !ok {
			return nil, 0
		}
		guards = append(guards, operands(filter.Cond)...)
		inner = inner[1:]
	}
	if len(inner) != 1 {
		return nil, 0
	}
	agg, ok := inner[0].(*plan.Aggregate)
	if !ok || agg.Scope != plan.PerGroup || len(agg.Aggs) == 0 || keyed != (len(agg.Keys) > 0) {
		return nil, 0
	}
	guarded := map[string]bool{}
	for _, guard := range guards {
		not, ok := guard.(*plan.Not)
		if !ok {
			return nil, 0
		}
		field, ok := emptyField(not.X)
		if !ok {
			return nil, 0
		}
		guarded[field] = true
	}
	if keyed {
		if len(look.Keys) != len(agg.Keys) || len(guards) > 0 && len(guarded) != len(agg.Keys) {
			return nil, 0
		}
		for i, key := range agg.Keys {
			if key.Value != nil || look.Keys[i] != (plan.JoinKey{Left: key.Name, Right: key.Name}) || len(guards) > 0 && !guarded[key.Name] {
				return nil, 0
			}
		}
	} else if len(guards) > 0 {
		return nil, 0
	}
	used := at + 1
	if !keyed {
		used++
	}
	whole := *agg
	whole.Scope = plan.PerRow
	whole.Span = plan.Span{Start: stages[0].Pos().Start, End: stages[used-1].Pos().End}
	whole.KeepMissing = len(guards) == 0
	return &whole, used
}

// asName returns the name an "as" step gives to its input.
func asName(st plan.Stage) (string, bool) {
	o, ok := st.(*plan.Opaque)
	if !ok || o.What != "as" || o.Lang != plan.KQL {
		return "", false
	}
	// The name is the last word, after any hints.
	words := strings.Fields(o.Text)
	if len(words) < 2 || words[0] != "as" {
		return "", false
	}
	return words[len(words)-1], true
}

func constantKey(st plan.Stage) bool {
	x, ok := st.(*plan.Extend)
	if !ok || len(x.Sets) != 1 || x.Sets[0].Name != perRowKey {
		return false
	}
	lit, ok := x.Sets[0].Value.(*plan.Lit)
	return ok && lit.Text == "1"
}

func dropsKey(st plan.Stage) bool {
	x, ok := st.(*plan.Project)
	return ok && x.Mode == plan.Drop && len(x.Cols) == 1 && x.Cols[0].Name == perRowKey
}

// EQL "unique" keeps the first row of each key and every row without one, which
// KQL writes as
//
//	| as N | where isnotempty(k) | summarize take_any(*) by k
//	| union (N | where isempty(k))

// takeAny is the aggregate that keeps one row of each group.
const takeAny = "take_any"

// readKeepMissing reads these steps back as one dedup.
func readKeepMissing(stages []plan.Stage) (*plan.Dedup, int) {
	name, ok := asName(stages[0])
	if !ok {
		return nil, 0
	}
	at := 1
	present := map[string]bool{}
	for ; at < len(stages); at++ {
		filter, ok := stages[at].(*plan.Filter)
		if !ok {
			break
		}
		for _, item := range operands(filter.Cond) {
			not, ok := item.(*plan.Not)
			if !ok {
				return nil, 0
			}
			field, ok := emptyField(not.X)
			if !ok {
				return nil, 0
			}
			present[field] = true
		}
	}
	if at+1 >= len(stages) {
		return nil, 0
	}
	agg, ok := stages[at].(*plan.Aggregate)
	if !ok || len(agg.Aggs) != 1 || agg.Aggs[0].Native != takeAny || len(agg.Aggs[0].Args) != 1 || len(agg.Keys) != len(present) {
		return nil, 0
	}
	if _, star := agg.Aggs[0].Args[0].(*plan.Star); !star {
		return nil, 0
	}
	union, ok := stages[at+1].(*plan.Union)
	if !ok || len(union.Branches) != 1 {
		return nil, 0
	}
	branch := union.Branches[0]
	source := branch.Source
	if source.Kind != plan.SourceNamed && source.Kind != plan.SourceLet || len(source.Names) != 1 || source.Names[0] != name || len(branch.Stages) != 1 {
		return nil, 0
	}
	filter, ok := branch.Stages[0].(*plan.Filter)
	if !ok {
		return nil, 0
	}
	missing := []plan.Expr{filter.Cond}
	if or, ok := filter.Cond.(*plan.Or); ok {
		missing = or.Items
	}
	if len(missing) != len(agg.Keys) {
		return nil, 0
	}
	out := &plan.Dedup{Span: plan.Span{Start: stages[0].Pos().Start, End: union.End}, KeepMissing: true}
	for i, key := range agg.Keys {
		field, ok := emptyField(missing[i])
		if !ok || key.Value != nil || field != key.Name || !present[field] {
			return nil, 0
		}
		out.Keys = append(out.Keys, plan.F(key.Name))
	}
	return out, at + 2
}

func operands(e plan.Expr) []plan.Expr {
	if and, ok := e.(*plan.And); ok {
		return and.Items
	}
	return []plan.Expr{e}
}

// emptyField returns the field of an isempty test.
func emptyField(e plan.Expr) (string, bool) {
	empty, ok := e.(*plan.IsEmpty)
	if !ok {
		return "", false
	}
	field, ok := empty.X.(*plan.Field)
	if !ok {
		return "", false
	}
	return field.Name, true
}
