package kql

// The first row of each key. take_any takes any row and summarize does not
// keep the order of the rows, so after a stated order the row is the one that
// comes first in it (learn.microsoft.com/kusto/query/arg-min-aggregation-function,
// arg-max-aggregation-function) and the order is stated again for the steps
// after it (summarize-operator, sort-operator).

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// oneRow is the count of a dedup that keeps the first row, as the reader marks
// the one it has read from the block the writer writes; a dedup read from
// take_any has no count.
const oneRow = "1"

// keepsFirst reports whether a dedup of one row per key is written as the
// first row of an order: KQL's own take_any asks for any row.
func keepsFirst(x *plan.Dedup, own bool) bool { return !own || x.N == oneRow }

// firstRow is the block of the first row of each key: the steps before the
// keys are tested, the summarize, and the steps after the rows without a key
// are back.
type firstRow struct {
	before, pick, after []string
}

// firstRowOf gives the block for x, or nil where no order is stated and any
// row does.
func (c *speller) firstRowOf(x *plan.Dedup, by string) (*firstRow, bool) {
	if !keepsFirst(x, c.own) {
		return nil, true
	}
	sequences := false
	c.walkStages(func(stages []plan.Stage, i int, st plan.Stage) {
		if st == plan.Stage(x) {
			sequences = afterSequence(stages, i, c.own)
		}
	})
	if sequences && !c.lost {
		// The first sequence is the one whose last event came first.
		return &firstRow{
			pick:  []string{sequenceTimes(c.timeName(x.Span)), "summarize arg_min(" + seqTime + ", *) by " + by},
			after: []string{"project-away " + seqTime},
		}, true
	}
	// The time says the order also where the rows lost it.
	if keys := sortBefore(c.w.Query().Root.Stages, x, c.own, c.refused); len(keys) == 1 && c.isTimeKey(keys[0].Value, x.Span) {
		name := c.timeName(x.Span)
		pick, direction := "arg_min", " asc"
		if keys[0].Desc {
			pick, direction = "arg_max", " desc"
		}
		return &firstRow{
			pick:  []string{"summarize " + pick + "(" + name + ", *) by " + by},
			after: []string{"sort by " + name + direction},
		}, true
	}
	switch keys, unsaid := c.order(x); {
	case unsaid:
		return nil, false
	case keys == nil:
		return nil, true
	}
	if c.takesLookName() {
		return nil, false
	}
	row := lookRow + strconv.Itoa(c.dedupNumber(x))
	return &firstRow{
		before: []string{"extend " + row + " = row_number()"},
		pick:   []string{"summarize arg_min(" + row + ", *) by " + by},
		after:  []string{"sort by " + row + " asc", "project-away " + row},
	}, true
}

// isTimeKey reports whether a sort key is the time of the event: the plan's
// own, or the column KQL holds it in while a pipeline is read.
func (c *speller) isTimeKey(e plan.Expr, span plan.Span) bool {
	// timeName declares what it takes the column to be, so it is asked only
	// where the text names the column.
	if f, ok := e.(*plan.Field); ok {
		return slices.Contains(eventTimeNames, f.Name) && f.Name == c.timeName(span)
	}
	return isEventTime(e)
}

// readFirstRow reads that block, at the start of parts, after the stages
// before: it returns the dedup and the number of parts it took, or 0. It is the
// block only where the writer writes it back token by token.
func (p *parser) readFirstRow(parts [][2]int, before []plan.Stage) (plan.Stage, int) {
	// Before the summarize stand the numbering, the name of the input and one
	// test for each key.
	at := -1
	for i, part := range parts {
		s := p.toks[part[0]:part[1]]
		if len(s) > 1 && s[0].text == "summarize" && (s[1].text == "arg_min" || s[1].text == "arg_max") {
			at = i
		}
		if at >= 0 || len(s) == 0 || s[0].text != "extend" && s[0].text != "as" && s[0].text != "where" && s[0].text != "mv" {
			break
		}
	}
	if at < 0 {
		return nil, 0
	}
	first := p.toks[parts[0][0]:parts[0][1]]
	switch {
	case at == 0, first[0].text == "as", first[0].text == "mv":
	case first[0].text == "extend" && len(first) > 1 && strings.HasPrefix(first[1].text, lookRow):
	default:
		return nil, 0
	}
	pick := p.toks[parts[at][0]:parts[at][1]]
	by := slices.IndexFunc(pick, func(t token) bool { return t.text == "by" })
	if by < 0 {
		return nil, 0
	}
	var keys []plan.Expr
	if reason := try(func() {
		s := p.sub(parts[at][0]+by+1, parts[at][1])
		for _, item := range s.items() {
			keys = append(keys, plan.F(item.name()))
			item.end1()
		}
	}); reason != "" {
		return nil, 0
	}
	keepMissing := slices.ContainsFunc(parts[:at], func(part [2]int) bool { return p.toks[part[0]].text == "as" })
	for n := min(len(parts), at+4); n > at; n-- {
		x := &plan.Dedup{Span: p.span(parts[0][0], parts[n-1][1]), N: oneRow, Keys: keys, KeepMissing: keepMissing}
		if p.isWritten(x, before, parts[:n]) {
			if !allPresent(append(slices.Clone(before), x), len(before), keys) && !keepMissing {
				p.r.q.Notes = append(p.r.q.Notes, plan.Notef(x.Span, "missing-values", "summarize keeps one of the rows without a key, as a group of their own; the translated step drops them."))
			}
			p.r.first[x] = true
			return x, n
		}
	}
	return nil, 0
}
