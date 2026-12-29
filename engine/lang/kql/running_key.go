package kql

// The sum and the count of the rows so far, for each key apart: the rows of a
// key are put together in the order they had, row_cumsum and row_number
// restart at a new key, and the order is set back by the number of the row
// (learn.microsoft.com/kusto/query/row-cumsum-function, row-number-function).

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// runningByKey writes "streamstats sum(x), count by k".
func (c *speller) runningByKey(x *plan.Aggregate) ([]string, *emit.Cannot) {
	refuse := func() ([]string, *emit.Cannot) { return nil, emit.No(plan.NotMapped, whatStreamKeys) }
	if len(c.orderBefore(x)) == 0 || c.takesLookName() || len(x.Aggs) == 0 || x.KeepMissing {
		// Which rows are before is not said.
		return refuse()
	}
	keys := make([]string, len(x.Keys))
	restart := make([]string, len(x.Keys))
	filled := make([]string, len(x.Keys))
	for i, key := range x.Keys {
		if key.Value != nil {
			return refuse()
		}
		keys[i] = c.column(key.Name, x.Span)
		restart[i] = keys[i] + " != prev(" + keys[i] + ")"
		filled[i] = "isnotempty(" + keys[i] + ")"
	}
	there := existing(c.w.Query().Root, x)
	items := make([]string, len(x.Aggs))
	sums := false
	for i, a := range x.Aggs {
		// What a column that is there holds in a row without the key is not
		// said, nor whether one calculation reads what another writes.
		if a.Cond != nil || there[a.Name] || slices.ContainsFunc(x.Keys, func(k plan.Key) bool { return k.Name == a.Name }) ||
			slices.ContainsFunc(x.Aggs, func(other plan.Agg) bool {
				return len(a.Args) == 1 && slices.Contains(plan.Reads(a.Args[0]), other.Name)
			}) {
			return refuse()
		}
		var value, missing string
		switch {
		case a.Fn == plan.AggCount && len(a.Args) == 0:
			value, missing = "row_number(1, "+strings.Join(restart, " or ")+")", "long(null)"
		case a.Fn == plan.AggSum && len(a.Args) == 1:
			value, missing = "row_cumsum(coalesce(toreal("+c.value(a.Args[0])+"), 0.0), "+strings.Join(restart, " or ")+")", "real(null)"
			sums = true
		default:
			return refuse()
		}
		items[i] = c.column(a.Name, x.Span) + " = iff(" + strings.Join(filled, " and ") + ", " + value + ", " + missing + ")"
	}
	if sums {
		c.w.Note(x.Span, "missing-values", "Before the first row with a value the sum is 0; the source gives none.")
	}
	c.keylessNote(x)
	position := lookSeq + c.lookNumber(x) + "_0"
	return []string{
		"extend " + position + " = row_number()",
		"sort by " + strings.Join(keys, " asc, ") + " asc, " + position + " asc",
		"extend " + strings.Join(items, ", "),
		"sort by " + position + " asc",
		"project-away " + position,
	}, nil
}

// keylessNote says what a running value by key holds in a row without the key:
// the source's page does not.
func (c *speller) keylessNote(x *plan.Aggregate) {
	if !c.own && slices.ContainsFunc(x.Keys, func(k plan.Key) bool { return !c.presentAt(x, k.Name) }) {
		c.w.Note(x.Span, "missing-values", "A row without a value in a \"by\" field gets no running value.")
	}
}

// readRunningByKey reads that block, at the start of parts: the parts it is
// made of are taken out of it, and it is that block only where the writer
// writes it back token by token.
func (p *parser) readRunningByKey(parts [][2]int, before []plan.Stage) ([]plan.Stage, int) {
	const size = 5
	if len(parts) < size {
		p.fail()
	}
	seg := func(i int) *parser { return p.sub(parts[i][0], parts[i][1]) }
	agg := &plan.Aggregate{Span: p.span(parts[0][0], parts[size-1][1]), Scope: plan.Running}
	sorted := seg(1)
	sorted.words("sort by")
	keys := sorted.sortKeys()
	for _, key := range keys[:len(keys)-1] {
		f, ok := key.Value.(*plan.Field)
		if !ok {
			p.fail()
		}
		agg.Keys = append(agg.Keys, plan.Key{Span: agg.Span, Name: f.Name})
	}
	sets := seg(2)
	sets.expect("extend")
	for _, item := range sets.items() {
		name, named := item.alias()
		if !named {
			item.fail()
		}
		out := plan.Agg{Span: agg.Span, Name: name, Fn: plan.AggCount, Native: "count"}
		for i := item.pos; i+1 < item.end; i++ {
			if item.toks[i].text == "toreal" && item.toks[i+1].text == "(" {
				out.Fn, out.Native = plan.AggSum, "sum"
				out.Args = []plan.Expr{item.sub(i+2, item.match[i+1]).expr().value()}
				break
			}
		}
		agg.Aggs = append(agg.Aggs, out)
	}
	// The order before is what the writer needs: a sort stands for it here,
	// and partitioned looks at the steps read once the pipeline is whole.
	ordered := []plan.Stage{&plan.Sort{Keys: []plan.SortKey{{Value: plan.F(dedupKey)}}}}
	if !p.isWritten(agg, ordered, parts[:size]) {
		p.fail()
	}
	p.r.placed[agg] = true
	return []plan.Stage{agg}, size
}
