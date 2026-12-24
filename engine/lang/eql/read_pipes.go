package eql

import (
	"strings"

	eqlparser "github.com/craftedsignal/eql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// countName is the column that count and unique_count add.
const countName = "count"

// countColumns are the other columns those pipes add, which the plan does not
// hold. A pipe whose extra columns a later step reads stays text.
var countColumns = map[string][]string{
	"count":        {"percent", "total_hosts", "hosts"},
	"unique_count": {"percent"},
}

// inTimeOrder reports whether the query so far lists events oldest first.
func (r *reader) inTimeOrder() bool {
	stages := r.q.Root.Stages
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Aggregate:
			// unique_count adds its count to the events and keeps them.
			if x.Scope != plan.PerRow {
				return false
			}
		case *plan.Filter, *plan.Dedup, *plan.Sort, *plan.Top:
		default:
			return false
		}
	}
	return orderAfter(plan.EQL, stages) == ascending
}

// oldestFirst is the sort by the time of the event, oldest first. Events
// without a sort key come last, as after every EQL sort.
func oldestFirst(at plan.Span) *plan.Sort {
	return &plan.Sort{Span: at, Keys: []plan.SortKey{{Value: &plan.EventTime{Span: at}, Nulls: plan.NullsLast}}}
}

// sortedByTime reports whether the last step so far is a sort by the time of
// the event, oldest first.
func (r *reader) sortedByTime() bool {
	stages := r.q.Root.Stages
	if len(stages) == 0 {
		return false
	}
	s, ok := stages[len(stages)-1].(*plan.Sort)
	return ok && byTime(s.Keys) == ascending
}

// pipe reads one pipe; later are the segments after it.
func (r *reader) pipe(toks []token, later [][]token) {
	if len(toks) == 0 {
		return
	}
	at := span(toks)
	name := strings.ToLower(toks[0].text)
	if toks[0].kind != tWord {
		r.add(r.opaque(at, plan.Unreadable, ""))
		return
	}
	args := toks[1:]
	switch name {
	case "head", "tail":
		if len(args) == 1 && args[0].kind == tNumber && strings.Trim(args[0].text, "0123456789") == "" {
			// An event query lists its events oldest first. "head" returns
			// them "starting with the earliest matches" and "tail" "starting
			// with the most recent matches" (the EQL pipe reference). That a
			// pipe works on what the one before kept, still oldest first, is
			// inferred from the pipes being applied in order; the page does
			// not say it.
			if r.inTimeOrder() {
				newest := name == "tail"
				r.add(&plan.Top{Span: at, N: args[0].text, Keys: []plan.SortKey{{Value: &plan.EventTime{Span: at}, Desc: newest, Nulls: plan.NullsLast}}})
				if newest {
					r.add(oldestFirst(at))
				}
				return
			}
			if limitsSequences(r.q.Root.Stages) {
				r.say(at, plan.NoteSequenceMatching, sequenceLimitNote)
			}
			r.add(&plan.Limit{Span: at, N: args[0].text, Tail: name == "tail"})
			return
		}
	case "filter":
		if len(args) > 0 {
			r.add(&plan.Filter{Span: at, Cond: plan.Simplify(r.condition(args, 0).T)})
			return
		}
	case "count", "unique", "unique_count", "sort":
		nodes, ok := r.arguments(args)
		if !ok || (len(nodes) == 0 && name != "count") {
			break
		}
		if stages, ok := r.fieldPipe(at, name, nodes, later); ok {
			r.add(stages...)
		} else {
			r.add(r.opaque(at, plan.NotMapped, name))
		}
		return
	default:
		r.add(r.opaque(at, plan.NotMapped, name))
		return
	}
	r.add(r.opaque(at, plan.Unreadable, name))
}

// arguments reads a list of expressions, separated by commas or, in the legacy
// form, by space.
func (r *reader) arguments(toks []token) ([]*node, bool) {
	if len(toks) == 0 {
		return nil, true
	}
	name := func(t token) bool { return t.kind == tWord || t.kind == tBacktick }
	var parts [][]token
	depth, start := 0, 0
	for i, t := range toks {
		switch {
		case opens(t):
			depth++
		case closes(t):
			depth--
		case depth == 0 && t.text == ",":
			parts = append(parts, toks[start:i])
			start = i + 1
		case depth == 0 && i > start && (name(t) || t.text == "?") && (name(toks[i-1]) || closes(toks[i-1])):
			parts = append(parts, toks[start:i])
			start = i
		}
	}
	parts = append(parts, toks[start:])
	out := make([]*node, len(parts))
	for i, part := range parts {
		n, ok := r.attach(part)
		if !ok {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// readsAny reports whether one of the segments names one of the columns.
func readsAny(segments [][]token, columns []string) bool {
	wanted := set(columns...)
	for _, segment := range segments {
		for _, t := range segment {
			if t.kind == tWord && wanted[t.text] {
				return true
			}
		}
	}
	return false
}

// fieldPipe reads count, unique, unique_count and sort. ok is false when the
// plan cannot say what the pipe does here.
func (r *reader) fieldPipe(at plan.Span, name string, nodes []*node, later [][]token) ([]plan.Stage, bool) {
	if name == "sort" {
		sort := &plan.Sort{Span: at}
		for _, n := range nodes {
			// Events without the sort key come last.
			key := plan.SortKey{Nulls: plan.NullsLast}
			if u, ok := n.expr.(*eqlparser.Unary); ok && u.Op == "-" {
				key.Desc, n = true, n.kids[0]
			}
			key.Value = r.value(n)
			sort.Keys = append(sort.Keys, key)
		}
		return []plan.Stage{sort}, true
	}
	values := r.values(nodes)
	if name == "unique" {
		dedup := &plan.Dedup{Span: at, Keys: values, KeepMissing: true}
		return r.firstPerKey(at, dedup), true
	}
	columns := countColumns[name]
	// count names its group column "key", not after the field.
	if name == "count" && len(values) > 0 {
		columns = append([]string{"key"}, columns...)
	}
	if readsAny(later, columns) {
		return nil, false
	}
	agg := &plan.Aggregate{Span: at, KeepMissing: len(values) > 0,
		Aggs: []plan.Agg{{Span: at, Name: countName, Fn: plan.AggCount, Native: name}}}
	for _, v := range values {
		switch x := v.(type) {
		case *plan.Field:
			agg.Keys = append(agg.Keys, plan.Key{Span: x.Span, Name: x.Name})
		case *plan.Index:
			name, ok := indexName(x)
			if !ok {
				return nil, false
			}
			agg.Keys = append(agg.Keys, plan.Key{Span: x.Span, Name: name})
		default:
			return nil, false
		}
	}
	r.q.Notes = append(r.q.Notes, plan.Notef(at, "assumed-definition",
		"EQL %s also adds percentage and host columns; only %s is translated.", name, countName))
	if name == "count" {
		return []plan.Stage{agg}, true
	}
	agg.Scope = plan.PerRow
	// "The unique_count pipe combines the filtering of unique with the stats
	// from count" (the EQL pipe reference): it keeps the event "unique" keeps.
	return r.firstPerKey(at, agg, &plan.Dedup{Span: at, Keys: values, KeepMissing: true}), true
}

// firstPerKey puts the order a pipe that keeps one event of each value works
// in before its stages. "unique" returns "the first matching result", and
// "Unless a sort pipe exists before it, events will be ordered
// chronologically" (the EQL pipe reference). Other languages have other orders
// of their own, so the order is said.
func (r *reader) firstPerKey(at plan.Span, stages ...plan.Stage) []plan.Stage {
	if r.inTimeOrder() && !r.sortedByTime() {
		return append([]plan.Stage{oldestFirst(at)}, stages...)
	}
	return stages
}

// indexName is the name a column of an indexed field has.
func indexName(x *plan.Index) (string, bool) {
	f, isField := x.X.(*plan.Field)
	key, isLit := x.Key.(*plan.Lit)
	if !isField || !isLit || key.Kind != plan.Int || strings.HasPrefix(key.Text, "-") {
		return "", false
	}
	return f.Name + "[" + key.Text + "]", true
}
