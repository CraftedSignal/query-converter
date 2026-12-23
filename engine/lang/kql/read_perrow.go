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
		if and, ok := filter.Cond.(*plan.And); ok {
			guards = append(guards, and.Items...)
		} else {
			guards = append(guards, filter.Cond)
		}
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
		empty, ok := not.X.(*plan.IsEmpty)
		if !ok {
			return nil, 0
		}
		field, ok := empty.X.(*plan.Field)
		if !ok {
			return nil, 0
		}
		guarded[field.Name] = true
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
	words := strings.Fields(o.Text)
	if len(words) != 2 || words[0] != "as" {
		return "", false
	}
	return words[1], true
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
