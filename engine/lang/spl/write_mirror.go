package spl

// SPL joins from the left only. A join that keeps the rows of its right side is
// the join from the left with the two sides changed.

import (
	"slices"
	"strconv"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var fromTheLeft = map[plan.JoinKind]plan.JoinKind{
	plan.JoinRightOuter: plan.JoinLeftOuter,
	plan.JoinRightSemi:  plan.JoinLeftSemi,
	plan.JoinRightAnti:  plan.JoinLeftAnti,
}

// bothSides are the joins whose rows have the columns of both sides, with the
// note on a column both have, in the words of the query: SPL join gives such a
// column the subsearch's value in a matched row.
var bothSides = map[plan.JoinKind]string{
	plan.JoinInner:       rightWins,
	plan.JoinInnerUnique: uniqueRow,
	plan.JoinLeftOuter:   "For a column both sides have, the row holds the right side's value in a matched row and the left side's in one without a match; the query keeps both.",
	plan.JoinRightOuter:  "For a column both sides have, the row holds the left side's value in a matched row and the right side's in one without a match; the query keeps both.",
}

const rightWins = "For a column both sides have, the row holds the right side's value; the query keeps both."

// uniqueRow adds what innerunique does to the left side: Kusto "randomly
// selected the first key that appears in t1" and "may yield two possible
// outputs and both are correct"; dedup keeps "only the first occurring event"
// in search order.
const uniqueRow = rightWins + " The left side keeps one row per key: Kusto randomly selects one of the rows of a key, while dedup keeps the first row in search order."

func rewritten(st plan.Stage) bool {
	j, ok := st.(*plan.Join)
	return ok && j.Right != nil && (fromTheLeft[j.Kind] != "" || bothSides[j.Kind] != "")
}

// turned is q with every join from the right turned around, and with the
// columns both sides of a join name told apart. notes holds, per join of q that
// is changed, what is still to be said of its columns. q itself is not changed.
func turned(q *plan.Query) (*plan.Query, map[plan.Span]string) {
	found := false
	for _, p := range plan.Pipelines(q) {
		found = found || slices.ContainsFunc(p.Stages, rewritten)
	}
	if !found {
		return q, nil
	}
	notes := map[plan.Span]string{}
	out := plan.Copy(q)
	changed := false
	matched := unused(q, marker)
	for _, p := range plan.Pipelines(out) {
		for i := 0; i < len(p.Stages); i++ {
			if !rewritten(p.Stages[i]) {
				continue
			}
			join := *p.Stages[i].(*plan.Join)
			rows := &plan.Pipeline{Span: p.Span, Source: p.Source, Stages: slices.Clip(p.Stages[:i])}
			right := *join.Right
			kind := join.Kind
			note := bothSides[kind]
			var after []plan.Stage
			left, lok := columnsOf(rows)
			other, rok := columnsOf(&right)
			// Kusto names the right side's column name1; another language
			// has its own rule.
			if note != "" && q.Lang == plan.KQL && lok && rok {
				if renames, keys, ok := apart(join, left, other); ok && len(renames)+len(keys) > 0 {
					right.Stages = named(join, right.Stages, renames, keys)
					note, changed = "", true
					// The key of the left side has no value in a row of
					// the right side without a match.
					if kind == plan.JoinRightOuter {
						var sets []plan.Assign
						for _, k := range keys {
							sets = append(sets, plan.Assign{Span: join.Span, Name: k.key, Value: &plan.Call{Span: join.Span, Fn: plan.FnIf, Args: []plan.Expr{
								&plan.IsNull{Span: join.Span, X: &plan.Field{Span: join.Span, Name: matched}},
								&plan.Lit{Span: join.Span, Kind: plan.Null}, &plan.Field{Span: join.Span, Name: k.key}}}})
						}
						if sets != nil {
							rows.Stages = append(slices.Clip(rows.Stages), &plan.Extend{Span: join.Span, Sets: []plan.Assign{{Span: join.Span, Name: matched, Value: &plan.Lit{Span: join.Span, Kind: plan.Int, Text: "1"}}}})
							after = []plan.Stage{&plan.Extend{Span: join.Span, Sets: sets},
								&plan.Project{Span: join.Span, Mode: plan.Drop, Cols: []plan.Col{{Span: join.Span, Name: matched}}}}
						}
					}
				}
			}
			notes[join.Span] = note
			if fromTheLeft[kind] == "" {
				join.Right = &right
				p.Stages[i] = &join
				continue
			}
			changed = true
			join.Kind, join.Right = fromTheLeft[kind], rows
			join.Keys = slices.Clone(join.Keys)
			for k := range join.Keys {
				join.Keys[k].Left, join.Keys[k].Right = join.Keys[k].Right, join.Keys[k].Left
			}
			stages := append(slices.Clip(right.Stages), &join)
			stages = append(stages, after...)
			at := len(stages)
			p.Source, p.Stages, i = right.Source, append(stages, p.Stages[i+1:]...), at-1
		}
	}
	if !changed {
		return q, notes
	}
	return out, notes
}

// pair is a column both sides have and the name the right side's takes.
type pair struct{ key, to string }

// apart gives the new names of the right side's columns that the left side has
// too: a key is copied, since the join is made on it, and another column is
// renamed. ok is false for keys this cannot be done for.
func apart(join plan.Join, left, right []string) (renames, keys []pair, ok bool) {
	taken := map[string]bool{}
	for _, name := range append(slices.Clone(left), right...) {
		taken[name] = true
	}
	for _, name := range right {
		if !slices.Contains(left, name) {
			continue
		}
		to := name + "1"
		for n := 2; taken[to]; n++ {
			to = name + strconv.Itoa(n)
		}
		taken[to] = true
		at := slices.IndexFunc(join.Keys, func(k plan.JoinKey) bool { return k.Right == name })
		switch {
		case at < 0:
			renames = append(renames, pair{name, to})
		case join.Keys[at].Left == name:
			keys = append(keys, pair{name, to})
		default:
			return nil, nil, false
		}
	}
	return renames, keys, true
}

// named are the steps of the right side with those that name its columns: the
// renames stand in front of the last steps that only copy keys, as in front of
// the copies made here.
func named(join plan.Join, right []plan.Stage, renames, keys []pair) []plan.Stage {
	keys = uncopied(join, right, keys)
	at := len(right)
	for at > 0 && onlyCopies(join, right[at-1], renames) {
		at--
	}
	out := append(slices.Clone(right[:at]), told(join.Span, renames, nil)...)
	return append(append(out, right[at:]...), told(join.Span, nil, keys)...)
}

// onlyCopies reports a step that copies keys of the join and nothing else, to
// columns that are not renamed.
func onlyCopies(join plan.Join, st plan.Stage, renames []pair) bool {
	x, ok := st.(*plan.Extend)
	return ok && !slices.ContainsFunc(x.Sets, func(set plan.Assign) bool {
		return !slices.ContainsFunc(join.Keys, func(k plan.JoinKey) bool { return sameField(set.Value, k.Right) }) ||
			slices.ContainsFunc(renames, func(r pair) bool { return r.key == set.Name })
	})
}

// uncopied are the keys the right side does not copy itself: a reader of Kusto
// states the copies the query reads as the last steps of the side, one per key.
func uncopied(join plan.Join, right []plan.Stage, keys []pair) []pair {
	keys = slices.Clone(keys)
	for _, st := range slices.Backward(right) {
		x, ok := st.(*plan.Extend)
		if !ok {
			break
		}
		keys = slices.DeleteFunc(keys, func(k pair) bool {
			return slices.ContainsFunc(x.Sets, func(set plan.Assign) bool { return set.Name == k.key+"1" && sameField(set.Value, k.key) })
		})
		if !onlyCopies(join, st, nil) {
			break
		}
	}
	return keys
}

// told are the steps that give the columns their names.
func told(at plan.Span, renames, keys []pair) []plan.Stage {
	var out []plan.Stage
	if len(renames) > 0 {
		rename := &plan.Project{Span: at, Mode: plan.Rename}
		for _, r := range renames {
			rename.Cols = append(rename.Cols, plan.Col{Span: at, Name: r.to, From: &plan.Field{Span: at, Name: r.key}})
		}
		out = append(out, rename)
	}
	if len(keys) > 0 {
		extend := &plan.Extend{Span: at}
		for _, k := range keys {
			extend.Sets = append(extend.Sets, plan.Assign{Span: at, Name: k.to, Value: &plan.Field{Span: at, Name: k.key}})
		}
		out = append(out, extend)
	}
	return out
}

// columnsOf names the columns of a pipeline's rows, where its steps do.
func columnsOf(p *plan.Pipeline) ([]string, bool) {
	var names []string
	known := false
	add := func(name string) {
		if known && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, st := range p.Stages {
		switch x := st.(type) {
		case *plan.Filter, *plan.Sort, *plan.Top, *plan.Limit, *plan.Dedup:
		case *plan.Project:
			if slices.ContainsFunc(x.Cols, func(c plan.Col) bool { return c.Glob }) {
				return nil, false
			}
			switch {
			case x.Mode == plan.Keep:
				names, known = nil, true
				for _, c := range x.Cols {
					add(c.Name)
				}
			case x.Mode == plan.Drop && known:
				names = slices.DeleteFunc(names, func(n string) bool {
					return slices.ContainsFunc(x.Cols, func(c plan.Col) bool { return c.Name == n })
				})
			case x.Mode == plan.Rename && known:
				for _, c := range x.Cols {
					if f, ok := c.From.(*plan.Field); ok {
						if at := slices.Index(names, f.Name); at >= 0 {
							names[at] = c.Name
						}
					}
				}
			}
		case *plan.Extend:
			for _, set := range x.Sets {
				add(set.Name)
			}
		case *plan.Aggregate:
			// A whole row has the columns of the row, which are not named.
			if slices.ContainsFunc(x.Aggs, func(a plan.Agg) bool {
				return slices.ContainsFunc(a.Args, func(e plan.Expr) bool { _, all := e.(*plan.Star); return all })
			}) {
				return nil, false
			}
			if x.Scope == plan.PerGroup {
				names, known = nil, true
				for _, k := range x.Keys {
					add(k.Name)
				}
			}
			for _, a := range x.Aggs {
				add(a.Name)
			}
		default:
			return nil, false
		}
	}
	return names, known
}

// arranged is q as a reading of the text would have it: without the sorts that
// ask for the order the rows already have in front of a step that reads it, and
// with a limit in front of the steps that changed the columns of that order.
// The rows are the same. q itself is not changed.
func arranged(q *plan.Query) *plan.Query {
	// The sides of the joins that take the first match, whose order is read.
	first := map[*plan.Pipeline]bool{}
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			if j, ok := st.(*plan.Join); ok && j.FirstMatch && j.Right != nil {
				first[j.Right] = true
			}
		}
	}
	found := false
	for _, p := range plan.Pipelines(q) {
		for i := range p.Stages {
			found = found || restated(p.Source, p.Stages, i, first[p]) || early(p.Source, p.Stages, i) >= 0
		}
	}
	if !found {
		return q
	}
	out := plan.Copy(q)
	// The copy holds the same pipelines in the same order.
	was := plan.Pipelines(q)
	for n, p := range plan.Pipelines(out) {
		// Both are decided on the plan as it stands: a limit stays behind a
		// sort that is left out.
		before := was[n].Stages
		moved := map[int]int{}
		for i := range before {
			if to := early(p.Source, before, i); to >= 0 {
				moved[i] = to
			}
		}
		var stages []plan.Stage
		for i, st := range p.Stages {
			for from := range p.Stages {
				if to, ok := moved[from]; ok && to == i {
					stages = append(stages, p.Stages[from])
				}
			}
			if _, ok := moved[i]; !ok && !restated(p.Source, before, i, first[was[n]]) {
				stages = append(stages, st)
			}
		}
		p.Stages = stages
	}
	return out
}
