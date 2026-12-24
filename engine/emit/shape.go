package emit

import (
	"slices"
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Shape is what a language with a fixed query shape gives WriteShape.
type Shape struct {
	Lang string
	// Accept says whether the language can take a source step, given the
	// steps taken so far (in order). It returns nil to take it. It looks at
	// the kind and position of the step; Render reports a step whose
	// expressions turn out not to be writable. An Opaque step reaches Accept
	// only when its text is in this language and was readable.
	Accept func(group []plan.Stage, taken [][]plan.Stage) *Cannot
	// Render writes the query for the taken steps, without comments.
	//
	// carried lists the parts that are not native. Only a language that keeps
	// carried parts inside its own syntax (Sigma) uses it: it writes every
	// entry whose reason is not Comment under carry.SigmaKey, in this order.
	// The others ignore it, because WriteShape adds their comment carriers.
	//
	// When a taken step cannot be written after all, Render returns its index
	// in taken and the reason; WriteShape carries that step and calls Render
	// again. With nothing to write it returns "".
	Render func(q *plan.Query, taken [][]plan.Stage, carried []plan.Carried, w *Writer) (text string, failed int, no *Cannot)
	// Declare: see Dialect.Declare. May be nil.
	Declare func(lang, what string) plan.Reason
}

// AfterCarried is the kind (Carried.What) of a carried step that the language
// could write, were the carried step before it there.
const AfterCarried = "after-carried-step"

// sameStep reports whether two carried parts are the same step: the same
// place in the text and the same text. A reader may state a stage of a step
// apart from it, with the place of the step in the text; the stage and the
// step carry the same text.
func sameStep(a, b plan.Carried) bool {
	return !a.Span.Empty() && a.Span == b.Span && a.Text == b.Text
}

// fit splits the steps of the root pipeline into taken and refused.
//
// blocked says that the rows the steps see are not the ones the output reads
// (the data source itself is a carried part with steps of its own): then no
// step can be taken.
//
// part holds, for a filter that failed as a whole, the tests of it that can
// be written. They are taken in its place while the step itself is carried:
// the rows are narrowed as far as the language can say.
func fit(s Shape, q *plan.Query, kept map[string]bool, failed map[int]*Cannot, part map[int]*plan.Filter, blocked bool) (taken [][]plan.Stage, takenAt []int, refused []plan.Carried) {
	groups := plan.Groups(q.Root.Stages)
	var skipped []plan.Stage
	if blocked {
		skipped = append(skipped, &plan.Opaque{Reason: plan.NotMapped})
	}
	onlyFilters := true
	for i, group := range groups {
		refuse := func(reason plan.Reason, what string) {
			if o, ok := group[0].(*plan.Opaque); ok && len(group) == 1 {
				c := plan.CarriedOf(o)
				c.Reason = declare(s.Declare, o.Lang, o.Reason, o.What)
				if at := slices.IndexFunc(refused, func(r plan.Carried) bool { return sameStep(r, c) }); at >= 0 {
					refused[at] = c
				} else {
					refused = append(refused, c)
				}
				// A step that does not change the rows (presentation, an
				// empty tuning macro) does not stand in the way of the
				// steps after it.
				if o.Reason.Lossy() {
					skipped = append(skipped, group...)
				}
				return
			}
			skipped = append(skipped, group...)
			c := carriedStep(q, group, declare(s.Declare, q.Lang, lost(reason), what), what)
			// A reader may state a stage of a step apart from it (the order
			// that a limit reads, in front of an expansion), with the place
			// of the step in the text: the step is one part, and the reason
			// is its own, which is looked at last.
			if at := slices.IndexFunc(refused, func(r plan.Carried) bool { return sameStep(r, c) }); at >= 0 {
				refused[at] = c
				return
			}
			refused = append(refused, c)
		}
		if no := failed[i]; no != nil {
			if f := part[i]; f != nil && (len(skipped) == 0 || onlyFilters && plan.Commutes(f, skipped)) && s.Accept([]plan.Stage{f}, taken) == nil {
				taken = append(taken, []plan.Stage{f})
				takenAt = append(takenAt, i)
			}
			refuse(no.Reason, no.What)
			continue
		}
		uses := false
		for _, st := range group {
			uses = uses || plan.UsesLet(st, kept)
		}
		if uses {
			refuse(plan.NotMapped, "let")
			continue
		}
		// A step kept as text in another language, or one nobody could read,
		// is never the shape's to take, also when only a part of it is text.
		if o := foreign(group, s.Lang); o != nil {
			refuse(o.Reason, o.What)
			continue
		}
		filter, isFilter := group[0].(*plan.Filter)
		isFilter = isFilter && len(group) == 1
		if len(skipped) > 0 {
			// After a carried step only an independent filter is still taken.
			if !isFilter || !onlyFilters || !plan.Commutes(filter, skipped) {
				reason, what := plan.NoEquivalent, AfterCarried
				if o, ok := group[0].(*plan.Opaque); ok {
					what = o.What
				} else if no := s.Accept(group, taken); no != nil {
					// The language has no words for this step either: that
					// is its reason, not the step before it.
					reason, what = no.Reason, no.What
				}
				refuse(reason, what)
				continue
			}
		}
		if no := s.Accept(group, taken); no != nil {
			refuse(no.Reason, no.What)
			continue
		}
		taken = append(taken, group)
		takenAt = append(takenAt, i)
		onlyFilters = onlyFilters && isFilter
	}
	return taken, takenAt, refused
}

// withRanges adds the time ranges to the refused steps, each before the first
// step that starts after it. A range inside a step that is carried whole for
// a lossy reason is left out: that part has its text.
func withRanges(lost, ranges []plan.Carried) []plan.Carried {
	if len(ranges) == 0 {
		return lost
	}
	var free []plan.Carried
	for _, r := range ranges {
		held := false
		for _, c := range lost {
			held = held || (c.Reason.Lossy() && c.Holds(r.Span))
		}
		if !held {
			free = append(free, r)
		}
	}
	var out []plan.Carried
	for _, c := range lost {
		for len(free) > 0 && free[0].Span.Start < c.Span.Start {
			out, free = append(out, free[0]), free[1:]
		}
		out = append(out, c)
	}
	return append(out, free...)
}

// conditions counts the tests a condition joins by "and".
func conditions(e plan.Expr) int {
	if and, ok := e.(*plan.And); ok {
		return len(and.Items)
	}
	return 1
}

// writable returns the tests of the filter at taken[bad] that the language
// can write, for a filter that Render refused as a whole. It returns nil when
// the step is not one filter of tests joined by "and", when none of them can
// be written, or when each can: then it is their combination that fails.
func writable(s Shape, q *plan.Query, taken [][]plan.Stage, bad int, carried []plan.Carried, w *Writer) *plan.Filter {
	if len(taken[bad]) != 1 {
		return nil
	}
	f, ok := taken[bad][0].(*plan.Filter)
	if !ok {
		return nil
	}
	and, ok := f.Cond.(*plan.And)
	if !ok || len(and.Items) < 2 {
		return nil
	}
	notes := w.notes
	trial := append([][]plan.Stage(nil), taken...)
	var good []plan.Expr
	for _, item := range and.Items {
		trial[bad] = []plan.Stage{&plan.Filter{Span: f.Span, Cond: item}}
		if _, at, no := s.Render(q, trial, carried, w); no == nil || at != bad {
			good = append(good, item)
		}
	}
	w.notes = notes
	if len(good) == 0 || len(good) == len(and.Items) {
		return nil
	}
	return &plan.Filter{Span: f.Span, Cond: plan.AndOf(good...)}
}

// WriteShape writes q in a language with a fixed shape.
func WriteShape(s Shape, q *plan.Query) plan.Result {
	work, carried, kept := prepare(whole(q), false)
	if !plan.ConvertsToText(s.Lang) {
		work = plan.WithoutTextConversion(work)
	}
	w := &Writer{q: work, lang: s.Lang, slots: map[string]int{}}

	own := func(o *plan.Opaque) bool { return o.Lang == s.Lang && o.Reason != plan.Unreadable }
	for _, block := range work.Blocks {
		if !own(block) || block.Reason == plan.Comment {
			c := plan.CarriedOf(block)
			c.Reason = declare(s.Declare, block.Lang, block.Reason, block.What)
			carried = append(carried, c)
		}
	}
	// The data source. A fixed shape reads one stream of events: several
	// data sets are named beside the query like one, and a union whose
	// branches have steps of their own is carried as one part.
	blocked := false
	source := func(o *plan.Opaque) {
		if o != nil && !own(o) {
			c := plan.CarriedOf(o)
			c.Reason = declare(s.Declare, o.Lang, o.Reason, o.What)
			carried = append(carried, c)
		}
	}
	if src := work.Root.Source; src.Kind == plan.SourceUnion {
		plain := true
		for _, sub := range src.Sub {
			plain = plain && sub != nil && sub.Source != nil && len(sub.Stages) == 0 && sub.Source.Kind != plan.SourceUnion && len(sub.Source.Args) == 0
		}
		if plain {
			for _, sub := range src.Sub {
				source(sub.Source.Origin)
			}
		} else {
			blocked = true
			text := w.Text(src.Span)
			if text == "" {
				text = plan.DumpPipeline(&plan.Pipeline{Source: src})
			}
			carried = append(carried, plan.Carried{Lang: work.Lang, Text: text, Reason: declare(s.Declare, work.Lang, plan.NotMapped, "union"), What: "union", Span: src.Span})
		}
	} else if src.Kind == plan.SourceLet && len(src.Names) > 0 && kept[src.Names[0]] {
		// The rows come from a binding that stays text.
		blocked = true
	} else if src.Kind == plan.SourceRows {
		// A fixed shape reads events: it has no words for rows that are
		// written in the query.
		blocked = true
		text := w.Text(src.Span)
		if text == "" {
			text = plan.DumpPipeline(&plan.Pipeline{Source: src})
		}
		carried = append(carried, plan.Carried{Lang: work.Lang, Text: text, Reason: declare(s.Declare, work.Lang, plan.NotMapped, rowsInQuery), What: rowsInQuery, Span: src.Span})
	} else {
		source(src.Origin)
	}

	// The searched time range is set beside a query in this language. Only a
	// translation takes it out: a query in the language itself is written
	// back as it was read.
	var ranges []plan.Carried
	if plan.TimeBeside(s.Lang) && work.Lang != s.Lang && !blocked {
		work, ranges = timeRange(work, kept)
		w.q = work
	}

	failed := map[int]*Cannot{}
	part := map[int]*plan.Filter{}
	var text string
	var refused []plan.Carried
	for {
		taken, takenAt, lost := fit(s, work, kept, failed, part, blocked)
		lost = withRanges(lost, ranges)
		all := append(append([]plan.Carried(nil), carried...), lost...)
		sort.SliceStable(all, func(i, j int) bool { return all[i].Span.Start < all[j].Span.Start })
		w.notes = nil
		out, bad, no := s.Render(work, taken, all, w)
		if no != nil && bad >= 0 && bad < len(taken) {
			at := takenAt[bad]
			if failed[at] == nil {
				// The first failure of this step: keep the tests of a filter
				// that can be written.
				if f := writable(s, work, taken, bad, all, w); f != nil {
					part[at] = f
				}
				failed[at] = no
			} else {
				delete(part, at) // the tests that could be written alone fail together
			}
			continue
		}
		if no != nil {
			// Render cannot say which step failed: carry every step.
			part = map[int]*plan.Filter{}
			for _, at := range takenAt {
				failed[at] = no
			}
			if len(takenAt) > 0 {
				continue
			}
			out = ""
		}
		text, refused = out, lost
		if out != "" {
			for _, at := range takenAt {
				if f := part[at]; f != nil {
					all, _ := plan.Groups(work.Root.Stages)[at][0].(*plan.Filter).Cond.(*plan.And)
					w.Note(f.Span, plan.NoteMissingCondition, "%d of %d conditions of this filter are translated; the step is kept whole beside the result.", conditions(f.Cond), len(all.Items))
				}
			}
		}
		break
	}
	// A carried part may still name a binding that was put in place.
	carried = append(carried, context(q, append(append([]plan.Carried(nil), carried...), refused...))...)

	// A comment between the tokens of a carried step is already in the
	// carried text.
	outside := carried[:0:0]
	for _, c := range carried {
		if c.Reason != plan.Comment || !heldBy(refused, c.Span, c.Text) {
			outside = append(outside, c)
		}
	}
	carried = outside
	var before, after []string
	if carry.InText(s.Lang) {
		for _, c := range carried {
			if s.Lang == plan.Sigma && c.Reason != plan.Comment {
				continue // Render put it under the Sigma key
			}
			if line := carry.Encode(s.Lang, c); line != "" {
				before = append(before, line)
			}
		}
		if s.Lang != plan.Sigma {
			// A carried text is the source's own: the parts come in the
			// order of the source, also a test that was put before the step
			// whose columns its text names (plan.PutInPlace).
			inOrder := append([]plan.Carried(nil), refused...)
			sort.SliceStable(inOrder, func(i, j int) bool { return inOrder[i].Span.Start < inOrder[j].Span.Start })
			for _, c := range inOrder {
				if line := carry.Encode(s.Lang, c); line != "" {
					after = append(after, line)
				}
			}
		}
	}
	carried = append(carried, refused...)
	sort.SliceStable(carried, func(i, j int) bool { return carried[i].Span.Start < carried[j].Span.Start })
	result := plan.Result{Carried: carried, Notes: w.notes}
	if text == "" {
		// Nothing can be said natively: comments alone are not a query.
		result.Notes = nil
		return result
	}
	lines := append(append(before, text), after...)
	result.Text = strings.Join(lines, "\n")
	return result
}
