package emit

import (
	"sort"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// timeRange takes the tests that only limit the time of the event out of the
// filters of q, for a language that takes the searched time range beside the
// query (plan.TimeBeside). It returns the query that is left and one carried
// part per test, in source order. q itself is not changed.
//
// A test is taken out only where the time range of the search means the same:
//
//   - it is a condition of a step that is one filter, joined to the other
//     conditions of that filter by "and";
//   - it keeps the same rows when it runs before every earlier step
//     (plan.Commutes), so not after an aggregation, a row limit or a step
//     that sets the time of the event;
//   - the step names no binding that stays text;
//   - its text has a place of its own in the source: every condition of the
//     filter has a place, and the place of the test holds no other condition.
//
// Steps of join sides, union branches and sub-queries are left alone: the
// time range of the search is not the range of one side.
func timeRange(q *plan.Query, kept map[string]bool) (*plan.Query, []plan.Carried) {
	var parts []plan.Carried
	var stages, earlier []plan.Stage
	for _, group := range plan.Groups(q.Root.Stages) {
		f, ok := group[0].(*plan.Filter)
		if !ok || len(group) != 1 || plan.UsesLet(f, kept) {
			stages = append(stages, group...)
			earlier = append(earlier, group...)
			continue
		}
		rest, spans := splitTime(q, f, earlier)
		earlier = append(earlier, f)
		if len(spans) == 0 {
			stages = append(stages, f)
			continue
		}
		for _, span := range spans {
			parts = append(parts, plan.Carried{Lang: q.Lang, Text: q.Text[span.Start:span.End], Reason: plan.TimeRange, Span: span})
		}
		if len(rest) > 0 {
			left := *f
			left.Cond = plan.AndOf(rest...)
			stages = append(stages, &left)
		}
	}
	if len(parts) == 0 {
		return q, nil
	}
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Span.Start < parts[j].Span.Start })
	work, root := *q, *q.Root
	root.Stages = stages
	work.Root = &root
	return &work, parts
}

// splitTime returns the conditions of f that stay and the places of the time
// tests that can be taken out, one per place (the two ends of a "between" are
// read from one place). It returns no places when nothing can be taken out.
func splitTime(q *plan.Query, f *plan.Filter, earlier []plan.Stage) (rest []plan.Expr, spans []plan.Span) {
	items := []plan.Expr{f.Cond}
	if and, ok := f.Cond.(*plan.And); ok {
		items = and.Items
	}
	bound := make([]bool, len(items))
	any := false
	for i, item := range items {
		if item == nil {
			return nil, nil
		}
		span := item.Pos()
		if span.Empty() || span.Start < 0 || span.End > len(q.Text) {
			// Without a place for every condition nobody can say which text
			// belongs to the time test alone.
			return nil, nil
		}
		bound[i] = plan.TimeBound(item) && plan.Commutes(&plan.Filter{Cond: item}, earlier)
		any = any || bound[i]
	}
	if !any {
		return nil, nil
	}
	seen := map[plan.Span]bool{}
	for i, item := range items {
		span := item.Pos()
		if bound[i] {
			// The place must be the test's own: every condition that shares
			// a part of it is a time test at exactly this place.
			for j, other := range items {
				o := other.Pos()
				if o.Start < span.End && span.Start < o.End && (!bound[j] || o != span) {
					bound[i] = false
					break
				}
			}
		}
		if !bound[i] {
			continue
		}
		if !seen[span] {
			seen[span] = true
			spans = append(spans, span)
		}
	}
	for i, item := range items {
		if !bound[i] {
			rest = append(rest, item)
		}
	}
	return rest, spans
}
