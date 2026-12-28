package kql

import (
	"strconv"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// evaluate reads the evaluate plugin steps: ipv4_lookup, pivot and bag_unpack.
func (p *parser) evaluate(span plan.Span) []plan.Stage {
	plugin := p.next()
	if plugin.kind != tIdent {
		p.notMapped()
	}
	args := p.group()
	if !p.done() {
		p.fail()
	}
	switch plugin.text {
	case "ipv4_lookup":
		return []plan.Stage{p.ipv4Lookup(span, args)}
	case "pivot":
		return []plan.Stage{p.pivot(span, args)}
	case "bag_unpack":
		return []plan.Stage{p.bagUnpack(span, args)}
	}
	p.notMapped()
	return nil
}

// ipv4Lookup reads evaluate ipv4_lookup(LookupTable, SourceIPv4Key,
// IPv4LookupKey [, return_unmatched=true]) as a CIDR lookup.
func (p *parser) ipv4Lookup(span plan.Span, args *parser) plan.Stage {
	items := args.items()
	if len(items) < 3 {
		p.notMapped()
	}
	table := items[0]
	if table.peek().kind != tIdent || table.pos+1 != table.end {
		p.notMapped()
	}
	leftNode := items[1].expr()
	if !items[1].done() {
		items[1].fail()
	}
	rightNode := items[2].expr()
	if !items[2].done() {
		items[2].fail()
	}
	lf, ok1 := leftNode.value().(*plan.Field)
	rf, ok2 := rightNode.value().(*plan.Field)
	if !ok1 || !ok2 {
		p.notMapped()
	}
	out := &plan.Lookup{Span: span, Table: table.peek().text, Keys: []plan.JoinKey{{Left: lf.Name, Right: rf.Name}}, Cidr: true}
	unmatched := false
	for _, item := range items[3:] {
		if item.peek().text != "return_unmatched" || item.peekAt(1).text != "=" || item.pos+3 != item.end {
			p.notMapped()
		}
		switch item.peekAt(2).text {
		case "true":
			unmatched = true
		case "false":
			unmatched = false
		default:
			p.notMapped()
		}
	}
	if !unmatched {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "missing-values", "ipv4_lookup drops rows without a match unless return_unmatched=true; the lookup keeps them."))
	}
	return out
}

// pivot reads evaluate pivot(Column, Aggregation [, GroupByColumns]).
func (p *parser) pivot(span plan.Span, args *parser) plan.Stage {
	items := args.items()
	if len(items) < 2 {
		p.notMapped()
	}
	splitNode := items[0].expr()
	if !items[0].done() {
		items[0].fail()
	}
	sf, ok := splitNode.value().(*plan.Field)
	if !ok {
		p.notMapped()
	}
	out := &plan.Pivot{Span: span, Split: []plan.Key{{Span: span, Name: sf.Name}}}
	aggs := items[1].aggregate()
	if len(aggs) != 1 {
		p.notMapped()
	}
	out.Aggs = aggs
	unnamed := 0
	for _, item := range items[2:] {
		out.Keys = append(out.Keys, item.groupKey(&unnamed))
	}
	return out
}

// bagUnpack reads evaluate bag_unpack(Column [, Prefix] [, ...]).
func (p *parser) bagUnpack(span plan.Span, args *parser) plan.Stage {
	items := args.items()
	if len(items) < 1 || len(items) > 3 {
		p.notMapped()
	}
	n := items[0].expr()
	if !items[0].done() {
		items[0].fail()
	}
	f, ok := n.value().(*plan.Field)
	if !ok {
		p.notMapped()
	}
	out := &plan.BagUnpack{Span: span, Column: f.Name}
	if len(items) >= 2 {
		n := items[1].expr()
		if !items[1].done() {
			items[1].fail()
		}
		lit, ok := n.value().(*plan.Lit)
		if !ok || lit.Kind != plan.String {
			p.notMapped()
		}
		out.Prefix = lit.Text
	}
	if len(items) == 3 {
		n := items[2].expr()
		if !items[2].done() {
			items[2].fail()
		}
		lit, ok := n.value().(*plan.Lit)
		if !ok || lit.Kind != plan.String {
			p.notMapped()
		}
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "bag_unpack's conflict handling %q is not part of the plan; the source column is kept as the plugin default.", lit.Text))
	}
	return out
}

// exprRange reads the expression in [i, j).
func (p *parser) exprRange(i, j int) plan.Expr {
	item := p.sub(i, j)
	if item.done() {
		p.fail()
	}
	n := item.expr()
	if !item.done() {
		item.fail()
	}
	return n.value()
}

// aggregation reads the aggregation of make-series: a named or unnamed
// aggregate, or an expression over aggregates.
func (p *parser) aggregation(agg *parser, name string, named bool) []plan.Agg {
	if agg.done() {
		p.fail()
	}
	head := agg.peek()
	if head.kind == tIdent && agg.peekAt(1).text == "(" && agg.match[agg.pos+1] == agg.end-1 {
		if _, known := aggregateNames[head.text]; known {
			return agg.aggregateCall(agg.pos, name, named)
		}
	}
	start := agg.pos
	n := agg.expr()
	if !agg.done() {
		agg.fail()
	}
	call, ok := n.value().(*plan.Call)
	if !ok {
		p.notMapped()
	}
	aggName := ""
	if named {
		aggName = name
	}
	return []plan.Agg{{Span: agg.span(start, agg.end), Name: aggName, Native: call.Native, Args: call.Args}}
}

// stepLit resolves a step expression to a duration literal, through a let.
func (p *parser) stepLit(e plan.Expr) *plan.Lit {
	if lit, ok := e.(*plan.Lit); ok && lit.Kind == plan.Duration {
		return lit
	}
	if f, ok := e.(*plan.Field); ok {
		if let := p.r.lets[f.Name]; let != nil && let.Value != nil && let.Params == nil {
			if lit, ok := let.Value.(*plan.Lit); ok && lit.Kind == plan.Duration {
				return lit
			}
		}
	}
	return nil
}

// makeSeries reads make-series Aggregation [default=Default] on TimeColumn
// [from From] [to To] [step Step] [by Keys] or in range(From, To, Step).
func (p *parser) makeSeries(span plan.Span) plan.Stage {
	on := p.find(p.pos, p.end, "on")
	if on >= p.end {
		p.fail()
	}
	def := p.find(p.pos, on, "default")
	aggEnd := on
	var defaultPart *parser
	if def < on {
		aggEnd = def
		defaultPart = p.sub(def, on)
	}
	agg := p.sub(p.pos, aggEnd)
	if agg.done() {
		p.fail()
	}
	name, named := agg.alias()
	aggs := p.aggregation(agg, name, named)
	if len(aggs) != 1 {
		p.notMapped()
	}
	out := &plan.MakeSeries{Span: span, Aggs: aggs}
	if defaultPart != nil {
		defaultPart.expect("default")
		defaultPart.expect("=")
		n := defaultPart.expr()
		if !defaultPart.done() {
			defaultPart.fail()
		}
		out.Default = n.value()
	}
	p.pos = on + 1
	out.TimeColumn = p.name()
	if p.is("in") {
		p.expect("in")
		p.expect("range")
		items := p.group().items()
		if len(items) != 3 {
			p.notMapped()
		}
		from := items[0].expr().value()
		if !items[0].done() {
			items[0].fail()
		}
		to := items[1].expr().value()
		if !items[1].done() {
			items[1].fail()
		}
		stepNode := items[2].expr()
		if !items[2].done() {
			items[2].fail()
		}
		step := p.stepLit(stepNode.value())
		if step == nil {
			p.notMapped()
		}
		out.From, out.To, out.Step = from, to, step
		if p.accept("by") {
			unnamed := 0
			for _, part := range p.split(p.pos, p.end, ",") {
				item := p.sub(part[0], part[1])
				out.Keys = append(out.Keys, item.groupKey(&unnamed))
			}
			p.pos = p.end
		}
	} else {
		for !p.done() {
			switch {
			case p.accept("from"):
				end := p.find(p.pos, p.end, "to", "step", "by")
				out.From = p.exprRange(p.pos, end)
				p.pos = end
			case p.accept("to"):
				end := p.find(p.pos, p.end, "step", "by")
				out.To = p.exprRange(p.pos, end)
				p.pos = end
			case p.accept("step"):
				end := p.find(p.pos, p.end, "by")
				step := p.stepLit(p.exprRange(p.pos, end))
				if step == nil {
					p.notMapped()
				}
				out.Step = step
				p.pos = end
			case p.accept("by"):
				unnamed := 0
				for _, part := range p.split(p.pos, p.end, ",") {
					item := p.sub(part[0], part[1])
					out.Keys = append(out.Keys, item.groupKey(&unnamed))
				}
				p.pos = p.end
			default:
				p.fail()
			}
		}
	}
	return out
}

// mvApply reads mv-apply [ItemExpr] [to typeof(type)] on (SubQuery) as an
// MvApply stage.
func (p *parser) mvApply(span plan.Span) []plan.Stage {
	on := p.find(p.pos, p.end, "on")
	if on >= p.end || on == p.pos {
		p.notMapped()
	}
	itemPart := p.sub(p.pos, on)
	if itemPart.peek().text == "with_itemindex" && itemPart.peekAt(1).text == "=" {
		itemPart.pos += 3
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "mv-apply's with_itemindex is not part of the plan."))
	}
	items := itemPart.items()
	if len(items) == 0 {
		p.notMapped()
	}
	if len(items) > 1 {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "mv-apply's other item expressions are not part of the plan."))
	}
	item := items[0]
	to := item.find(item.pos, item.end, "to")
	exprPart := item.sub(item.pos, to)
	if exprPart.done() {
		p.notMapped()
	}
	name, named := exprPart.alias()
	n := exprPart.expr()
	if !exprPart.done() {
		exprPart.fail()
	}
	value := n.value()
	if to < item.end {
		rest := item.sub(to, item.end)
		rest.expect("to")
		rest.expect("typeof")
		inner := rest.group()
		fn, ok := conversions[inner.next().text]
		if !ok || !inner.done() || !rest.done() {
			p.notMapped()
		}
		if fn != "" {
			value = &plan.Call{Fn: fn, Native: "typeof", Lang: plan.KQL, Args: []plan.Expr{value}}
		}
	}
	outName := ""
	if named {
		outName = name
		p.r.define([]plan.Stage{&plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: value}}}})
	}
	p.pos = on + 1
	inner := p.group()
	if inner.done() || !p.done() {
		p.notMapped()
	}
	sub := &plan.Pipeline{Span: inner.span(inner.pos, inner.end), Source: &plan.Source{Kind: plan.SourceNone}}
	for _, part := range inner.split(inner.pos, inner.end, "|") {
		seg := inner.sub(part[0], part[1])
		if seg.done() {
			p.notMapped()
		}
		stages := seg.step()
		p.r.define(stages)
		sub.Stages = append(sub.Stages, stages...)
	}
	return []plan.Stage{&plan.MvApply{Span: span, Name: outName, Value: value, Sub: sub}}
}

// topNested reads top-nested levels separated by commas.
func (p *parser) topNested(span plan.Span) plan.Stage {
	out := &plan.TopNested{Span: span}
	start := p.pos
	for start < p.end {
		end := p.end
		for k := start; k < p.end; k++ {
			if p.toks[k].text == "," && k+3 < p.end && p.toks[k+1].text == "top" && p.toks[k+2].text == "-" && p.toks[k+3].text == "nested" {
				end = k
				break
			}
			if p.match[k] > k {
				k = p.match[k]
			}
		}
		level := p.sub(start, end)
		if level.done() {
			p.fail()
		}
		if start > p.pos {
			if level.word() != "top-nested" {
				level.fail()
			}
		}
		levelOut := plan.TopLevel{Span: span}
		if !level.is("of") {
			levelOut.N = level.count()
		}
		level.expect("of")
		by := level.find(level.pos, level.end, "by", "with")
		ofPart := level.sub(level.pos, by)
		if ofPart.done() {
			p.fail()
		}
		for _, part := range ofPart.split(ofPart.pos, ofPart.end, ",") {
			item := ofPart.sub(part[0], part[1])
			name := item.name()
			if !item.done() {
				item.fail()
			}
			levelOut.Of = append(levelOut.Of, name)
		}
		level.pos = by
		if level.accept("by") {
			with := level.find(level.pos, level.end, "with")
			byPart := level.sub(level.pos, with)
			if byPart.done() {
				p.fail()
			}
			for _, part := range byPart.split(byPart.pos, byPart.end, ",") {
				item := byPart.sub(part[0], part[1])
				levelOut.By = append(levelOut.By, item.aggregate()...)
			}
			level.pos = with
		}
		if level.accept("with") {
			level.expect("others")
			levelOut.WithOthers = true
		}
		if !level.done() {
			level.fail()
		}
		out.Levels = append(out.Levels, levelOut)
		start = end + 1
	}
	p.pos = p.end
	return out
}

// tupleAggregate reads "(name, ...) = agg(...)" as an aggregate with Names.
func (p *parser) tupleAggregate(item *parser) []plan.Agg {
	close := item.match[item.pos]
	names := tupleNames(item.toks, close)
	if len(names) == 0 {
		item.notMapped()
	}
	val := item.sub(close+2, item.end)
	if val.done() {
		item.notMapped()
	}
	aggs := val.aggregateCall(val.pos, "", false)
	if len(aggs) == len(names) && aggs[0].Fn == plan.AggPercentile {
		for i := range aggs {
			aggs[i].Name = names[i]
		}
		return aggs
	}
	if len(aggs) != 1 {
		item.notMapped()
	}
	aggs[0].Names = names
	aggs[0].Name = names[0]
	return aggs
}

// tupleExtend reads "(name, ...) = call(...)" as assignments of the tuple's
// items by position.
func (p *parser) tupleExtend(item *parser, span plan.Span) []plan.Assign {
	close := item.match[item.pos]
	names := tupleNames(item.toks, close)
	if len(names) == 0 {
		item.notMapped()
	}
	val := item.sub(close+2, item.end)
	if val.done() {
		item.notMapped()
	}
	var value plan.Expr
	reason := try(func() {
		n := val.expr()
		if !val.done() {
			val.fail()
		}
		value = n.value()
	})
	if reason != "" {
		item.notMapped()
	}
	call, ok := value.(*plan.Call)
	if !ok {
		item.notMapped()
	}
	out := make([]plan.Assign, len(names))
	for i, name := range names {
		idx := &plan.Index{Span: span, X: call, Key: &plan.Lit{Span: span, Kind: plan.Int, Text: strconv.Itoa(i)}}
		out[i] = plan.Assign{Span: span, Name: name, Value: idx}
	}
	return out
}

// tupleNamesIn reads the names of a tuple at the start of a parser.
func tupleNamesIn(item *parser) []string {
	if !item.is("(") {
		return nil
	}
	return tupleNames(item.toks, item.match[item.pos])
}
