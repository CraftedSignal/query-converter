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
	if first != "sort" && first != "extend" {
		return nil, 0
	}
	numbered := false
	for _, part := range parts[:min(2, len(parts))] {
		for i := part[0]; i < part[1]; i++ {
			numbered = numbered || strings.HasPrefix(p.toks[i].text, lookSeq)
		}
	}
	if !numbered {
		return nil, 0
	}
	notes := len(p.r.q.Notes)
	var out []plan.Stage
	n := 0
	if try(func() { out, n = p.readLookBack(parts, before) }) != "" {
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
	var out []plan.Stage
	var lead []plan.SortKey
	s := seg()
	if s.accept("sort") {
		s.expect("by")
		lead = s.sortKeys()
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
	s = seg()
	if s.word() != "project-away" {
		s.fail()
	}
	s = seg()
	s.words("sort by")
	after := s.sortKeys()

	// A sort before the block that is not the order after it is the block's
	// own; one that is the same was a step of the source.
	start := 0
	if lead != nil && plan.DumpStage(&plan.Sort{Keys: lead}) == plan.DumpStage(&plan.Sort{Keys: after}) {
		out = append(out, &plan.Sort{Span: p.span(parts[0][0], parts[0][1]), Keys: lead})
		before = append(slices.Clone(before), out...)
		start = 1
	}
	agg.Span = p.span(parts[start][0], parts[at-1][1])
	sorted := sortBefore(append(slices.Clone(before), agg), agg)
	if sorted == nil || plan.DumpStage(&plan.Sort{Keys: sorted}) != plan.DumpStage(&plan.Sort{Keys: after}) || !p.isWritten(agg, before, parts[start:at]) {
		s.fail()
	}
	return append(out, agg), at
}
