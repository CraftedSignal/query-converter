package spl

import (
	"reflect"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// globalExtremals recognizes the complete row-selection/default-row spelling.
// A bare sort/head remains a limit: it has no row for empty input. The branch
// must be the current pipeline followed by an unqualified global count, a zero
// guard and cleanup, and a closed projection must be repeated after it.
func globalExtremals(text string, source *plan.Source, stages []plan.Stage) []plan.Stage {
	for at := 0; at < len(stages); at++ {
		u, ok := stages[at].(*plan.Union)
		if !ok || len(u.Branches) != 1 || u.SourceColumn != "" || u.AllTables || u.Start < 0 || u.End > len(text) || !strings.HasPrefix(strings.TrimSpace(text[u.Start:u.End]), "appendpipe ") {
			continue
		}
		branch := u.Branches[0]
		if !reflect.DeepEqual(branch.Source, source) || len(branch.Stages) != at+3 || !reflect.DeepEqual(branch.Stages[:at], stages[:at]) {
			continue
		}
		helper, ok := emptyCount(branch.Stages[at:])
		if !ok || namesHelper(source, stages[:at], helper) {
			continue
		}
		start, aggregate, outputs, ok := selectedGlobal(stages[:at])
		if !ok {
			continue
		}
		end := at + 1
		if outputs != nil {
			if end >= len(stages) || !sameOutputTable(stages[end], outputs) {
				continue
			}
			end++
		}
		aggregate.Span = plan.Span{Start: stages[start].Pos().Start, End: stages[end-1].Pos().End}
		stages = append(append(append([]plan.Stage(nil), stages[:start]...), aggregate), stages[end:]...)
		at = start
	}
	return stages
}

func emptyCount(stages []plan.Stage) (string, bool) {
	if len(stages) != 3 {
		return "", false
	}
	a, ok := stages[0].(*plan.Aggregate)
	if !ok || a.Scope != plan.PerGroup || len(a.Keys) != 0 || len(a.Aggs) != 1 {
		return "", false
	}
	c := a.Aggs[0]
	if c.Fn != plan.AggCount || len(c.Args) != 0 || c.Cond != nil || c.Name == "" {
		return "", false
	}
	f, ok := stages[1].(*plan.Filter)
	if !ok {
		return "", false
	}
	cmp, ok := f.Cond.(*plan.Cmp)
	if !ok || cmp.Op != plan.Eq || cmp.CI {
		return "", false
	}
	name, field := cmp.L.(*plan.Field)
	zero, literal := cmp.R.(*plan.Lit)
	if !field || name.Name != c.Name || !literal || zero.Kind != plan.Int || zero.Text != "0" {
		return "", false
	}
	drop, ok := stages[2].(*plan.Project)
	if !ok || drop.Mode != plan.Drop || len(drop.Cols) != 1 || drop.Cols[0].Name != c.Name || drop.Cols[0].Glob || drop.Cols[0].From != nil {
		return "", false
	}
	return c.Name, true
}

func namesHelper(source *plan.Source, stages []plan.Stage, helper string) bool {
	if source != nil && source.Kind == plan.SourceRows {
		for _, name := range source.Names {
			if name == helper {
				return true
			}
		}
	}
	for _, st := range stages {
		names, _ := plan.Defines(st)
		names = append(names, plan.StageReads(st)...)
		for _, name := range names {
			if name == helper {
				return true
			}
		}
	}
	return false
}

func selectedGlobal(stages []plan.Stage) (int, *plan.Aggregate, []plan.Col, bool) {
	for head := len(stages) - 1; head >= 0; head-- {
		var key plan.SortKey
		start := head
		switch x := stages[head].(type) {
		case *plan.Limit:
			if x.N != "1" || x.Tail || head == 0 {
				continue
			}
			sort, ok := stages[head-1].(*plan.Sort)
			if !ok || len(sort.Keys) != 1 {
				continue
			}
			key, start = sort.Keys[0], head-1
		case *plan.Top:
			if x.N != "1" || len(x.Keys) != 1 {
				continue
			}
			key = x.Keys[0]
		default:
			continue
		}
		if key.Nulls != plan.NullsLast {
			continue
		}
		fn, native := plan.AggArgMin, "arg_min"
		if key.Desc {
			fn, native = plan.AggArgMax, "arg_max"
		}
		agg := plan.Agg{Fn: fn, Native: native}
		var outputs []plan.Col
		if head == len(stages)-1 {
			name, ok := fieldName(key.Value)
			if !ok {
				continue
			}
			agg.Name, agg.Args = name, []plan.Expr{key.Value, &plan.Star{}}
		} else {
			projection, ok := plan.ComposeProjection(stages[head+1:])
			if !ok || len(projection.Cols) < 2 {
				continue
			}
			for _, col := range projection.Cols {
				value := col.From
				if value == nil {
					value = &plan.Field{Name: col.Name}
				}
				agg.Names = append(agg.Names, col.Name)
				agg.Args = append(agg.Args, value)
				outputs = append(outputs, plan.Col{Name: col.Name})
			}
			if plan.DumpExpr(agg.Args[0]) != plan.DumpExpr(key.Value) {
				continue
			}
			agg.Name = agg.Names[0]
			if _, ok := plan.RowProjection(agg, nil); !ok {
				continue
			}
		}
		return start, &plan.Aggregate{Aggs: []plan.Agg{agg}}, outputs, true
	}
	return 0, nil, nil, false
}

func sameOutputTable(st plan.Stage, outputs []plan.Col) bool {
	p, ok := st.(*plan.Project)
	if !ok || p.Mode != plan.Keep || len(p.Cols) != len(outputs) {
		return false
	}
	for i, col := range p.Cols {
		if col.Name != outputs[i].Name || col.From != nil || col.Glob {
			return false
		}
	}
	return true
}
