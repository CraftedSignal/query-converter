package kql

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// lookedBack reads the block that lookBack writes, at the start of parts, and
// returns its stages and the number of parts it took, or 0. before are the
// stages read so far.
func (p *parser) lookedBack(parts [][2]int, before []plan.Stage) ([]plan.Stage, int) {
	first := p.toks[parts[0][0]].text
	has := func(prefix string) bool {
		return slices.ContainsFunc(p.toks[parts[0][0]:parts[0][1]], func(t token) bool { return strings.HasPrefix(t.text, prefix) })
	}
	read := p.readLookBack
	// The sum and the count by key number the rows and set them in the order of
	// the keys, as a value looked up does; what they set next are columns of
	// the query, not numbers of the block.
	cumulated := len(parts) > 2 && parts[2][1]-parts[2][0] > 1 && p.toks[parts[2][0]].text == "extend" && !strings.HasPrefix(p.toks[parts[2][0]+1].text, lookSeq)
	switch {
	case first != "extend":
		return nil, 0
	case has(lookRow):
		read = p.readFirstOfEach
	case !has(lookSeq):
		return nil, 0
	case cumulated:
		read = p.readRunningByKey
	}
	notes := len(p.r.q.Notes)
	var out []plan.Stage
	n := 0
	if try(func() { out, n = read(parts, before) }) != "" {
		p.r.q.Notes = p.r.q.Notes[:notes]
		return nil, 0
	}
	return out, n
}

func (p *parser) readLookBack(parts [][2]int, before []plan.Stage) ([]plan.Stage, int) {
	at := 0
	seg := func() *parser {
		if at >= len(parts) {
			p.fail()
		}
		at++
		return p.sub(parts[at-1][0], parts[at-1][1])
	}
	// The rows are numbered and set in the order of the keys: the comparison
	// with what the writer writes checks both steps.
	seg().expect("extend")
	s := seg()
	if s.accept("sort") {
		s = seg()
	}

	agg := &plan.Aggregate{Scope: plan.Running, SkipCurrent: true}
	all := false
	s.expect("extend")
	for i, item := range s.items() {
		name, named := item.alias()
		if !named || !strings.HasPrefix(name, lookSeq) {
			item.fail()
		}
		switch {
		case item.peek().text == "row_cumsum":
			all = true
		case item.peek().text == "row_number" && i == 0:
			item.pos++
			group := item.group()
			agg.Window, agg.AcrossKeys = rowBefore, group.done()
			item.end1()
		default:
			item.fail()
		}
	}
	s = seg()
	s.expect("as")
	s = seg()
	var values []plan.Expr
	for s.accept("lookup") {
		s.words("kind = leftouter")
		right := s.group()
		s.expect("on")
		var keys []string
		for _, item := range s.items() {
			if name := item.name(); !strings.HasPrefix(name, lookSeq) {
				keys = append(keys, name)
			}
		}
		halves := right.split(right.pos, right.end, "|")
		if len(halves) != 3 || len(keys) == 0 {
			right.fail()
		}
		if agg.Keys == nil {
			for _, key := range keys {
				agg.Keys = append(agg.Keys, plan.Key{Span: p.span(parts[at-1][0], parts[at-1][1]), Name: key})
			}
		}
		project := right.sub(halves[2][0], halves[2][1])
		project.expect("project")
		for i, item := range project.items() {
			if i <= len(keys) {
				continue // the keys and the number
			}
			if _, named := item.alias(); !named {
				item.fail()
			}
			values = append(values, item.expr().value())
		}
		s = seg()
	}
	// "extend p = _look1_1" names what was looked up.
	s.expect("extend")
	for i, item := range s.items() {
		from := item.pos
		name, named := item.alias()
		if !named || i >= len(values) {
			item.fail()
		}
		agg.Aggs = append(agg.Aggs, plan.Agg{Span: p.span(from, item.end), Name: name, Fn: plan.AggLast, Native: "prev", Args: []plan.Expr{values[i]}})
	}
	if len(agg.Aggs) == 0 || len(agg.Aggs) != len(values) || all == (agg.Window == rowBefore) {
		s.fail()
	}
	seg().words("sort by")
	s = seg()
	if s.word() != "project-away" {
		s.fail()
	}
	agg.Span = p.span(parts[0][0], parts[at-1][1])
	if !p.isWritten(agg, before, parts[:at]) {
		s.fail()
	}
	return []plan.Stage{agg}, at
}

// readFirstOfEach reads the block that firstOfEach writes after a sort: the
// rows numbered, the partition that takes by that number, and the order
// restored from it.
func (p *parser) readFirstOfEach(parts [][2]int, before []plan.Stage) ([]plan.Stage, int) {
	at := 0
	seg := func() *parser {
		if at >= len(parts) {
			p.fail()
		}
		at++
		return p.sub(parts[at-1][0], parts[at-1][1])
	}
	seg().expect("extend")
	stages := seg().step()
	var packed []plan.Stage
	if _, ok := stages[0].(*plan.Extend); ok {
		packed, stages = stages, seg().step()
	}
	dedup, ok := stages[0].(*plan.Dedup)
	if !ok || dedup.N == "" {
		p.fail()
	}
	if packed != nil {
		if dedup.Keys, ok = packedKeys(packed, dedup); !ok {
			p.fail()
		}
	}
	seg().words("sort by")
	if s := seg(); s.word() != "project-away" {
		s.fail()
	}
	dedup.Span = p.span(parts[0][0], parts[at-1][1])
	// The writer is asked for the block after a sort and after filters that
	// give the keys a value, so that it needs no guard of its own. Whether the
	// steps read do both is known only when the pipeline is whole
	// (partitioned).
	ordered := []plan.Stage{&plan.Sort{Keys: []plan.SortKey{{Value: plan.F(dedupKey)}}}}
	for _, key := range dedup.Keys {
		ordered = append(ordered, &plan.Filter{Cond: &plan.Not{X: &plan.IsEmpty{X: key}}})
	}
	if !p.isWritten(dedup, ordered, parts[:at]) {
		p.fail()
	}
	p.r.placed[dedup] = true
	return []plan.Stage{dedup}, at
}
