package leql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The clauses of LEQL, by their canonical names.
const (
	clFrom      = "from"
	clSelect    = "select"
	clWhere     = "where"
	clGroupby   = "groupby"
	clCalculate = "calculate"
	clHaving    = "having"
	clSort      = "sort"
	clLimit     = "limit"
	clTimeslice = "timeslice"

	fnCount      = "count"
	fnBytes      = "bytes"
	fnPercentile = "percentile"
)

var clauseNames = map[string]string{
	clFrom: clFrom, clSelect: clSelect, clWhere: clWhere, clGroupby: clGroupby, "group_by": clGroupby,
	clCalculate: clCalculate, clHaving: clHaving, clSort: clSort, clLimit: clLimit, clTimeslice: clTimeslice,
}

// Function spellings that mean another one.
var calcAlias = map[string]string{"pctl": fnPercentile, "sd": "standarddeviation"}

// Calculations over a key that have a canonical aggregate. The standard
// deviation has none: LEQL does not say whether it is the sample one.
var calcAggs = map[string]string{
	fnCount: plan.AggCount, "sum": plan.AggSum, "average": plan.AggAvg, "unique": plan.AggDCount,
	"min": plan.AggMin, "max": plan.AggMax, fnPercentile: plan.AggPercentile,
}

var keyedCalcs = map[string]bool{"standarddeviation": true, fnBytes: true}

// names reads a comma-separated list of keys. glob reports a wildcard key.
func (p *parser) names() (out []token, glob bool, err error) {
	for {
		t := p.next()
		if t.kind != tWord && t.kind != tString {
			return nil, false, errSyntax
		}
		glob = glob || t.kind == tWord && strings.Contains(t.text, "*")
		out = append(out, t)
		if p.pos == len(p.toks) {
			return out, glob, nil
		}
		if err := p.expect(","); err != nil {
			return nil, false, err
		}
	}
}

// calculation reads count, fn:key, percentile(n):key and returns the aggregate
// with the name LEQL shows for it.
func (p *parser) calculation() (plan.Agg, error) {
	t := p.next()
	if t.kind != tWord {
		return plan.Agg{}, errSyntax
	}
	written := strings.ToLower(t.text)
	fn := written
	if alias, ok := calcAlias[fn]; ok {
		fn = alias
	}
	if calcAggs[fn] == "" && !keyedCalcs[fn] {
		return plan.Agg{}, errSyntax
	}
	agg := plan.Agg{Name: fn, Fn: calcAggs[fn], Native: t.text}
	var percent *plan.Lit
	if fn == fnPercentile {
		if err := p.expect("("); err != nil {
			return agg, err
		}
		n := p.next()
		if n.kind != tWord || !numberRe.MatchString(n.text) {
			return agg, errSyntax
		}
		percent = literal(value{token: n, span: plan.Span{Start: n.start, End: n.end}})
		if err := p.expect(")"); err != nil {
			return agg, err
		}
		agg.Name += "(" + n.text + ")"
	}
	if p.peek(0).is(":") {
		p.pos++
		key := p.next()
		if key.kind != tWord && key.kind != tString || key.kind == tWord && strings.Contains(key.text, "*") {
			return agg, errSyntax
		}
		agg.Args = []plan.Expr{&plan.Field{Span: plan.Span{Start: key.start, End: key.end}, Name: key.text}}
		agg.Name += ":" + key.text
		if fn == fnBytes {
			agg.Fn = ""
		}
	} else {
		switch fn {
		case fnCount, fnBytes:
		case fnPercentile:
			agg.Fn = "" // percentile of no key
		default:
			return agg, errSyntax
		}
	}
	if percent != nil {
		agg.Args = append(agg.Args, percent)
	}
	agg.Span = p.spanFrom(t.start)
	return agg, nil
}

func (p *parser) done() error {
	if p.pos != len(p.toks) {
		return errSyntax
	}
	return nil
}

// having reads "calculation operator value" as a filter over the result.
func (p *parser) having(aggs []plan.Agg) (plan.Expr, error) {
	start := p.peek(0).start
	agg, err := p.calculation()
	if err != nil {
		return nil, err
	}
	name := &plan.Field{Span: agg.Span, Name: agg.Name}
	op, negated, err := p.operator()
	if err != nil || op.list != "" {
		return nil, errSyntax
	}
	val, err := p.value(false)
	if err != nil || val.isList || p.done() != nil {
		return nil, errSyntax
	}
	known := false
	for _, a := range aggs {
		known = known || a.Name == agg.Name
	}
	truth, _, what := p.predicate(name, op, val, p.spanFrom(start))
	if !known || what != "" {
		return nil, errUnmapped
	}
	if negated {
		truth = plan.TNot(truth)
	}
	return plan.Simplify(truth.T), nil
}

var sortDirections = map[string]bool{"asc": false, "ascending": false, "desc": true, "descending": true}

// sorting reads one sort specification: a direction, with #key to order by
// the grouping key instead of the calculated value. A second specification
// orders a second grouping level, which a flat sort does not say.
func (p *parser) sorting(agg *plan.Aggregate) (*plan.Sort, error) {
	dir := p.next()
	desc, ok := sortDirections[strings.ToLower(dir.text)]
	if dir.kind != tWord || !ok {
		return nil, errSyntax
	}
	byKey := false
	if n := p.peek(0); n.kind == tWord {
		if n.text != "#key" {
			return nil, errUnmapped
		}
		byKey = true
		p.pos++
	}
	if p.peek(0).is(",") {
		return nil, errUnmapped
	}
	if err := p.done(); err != nil {
		return nil, err
	}
	// Without a grouping the entries have no named sort value, and with two
	// keys the order is nested.
	if agg == nil || len(agg.Keys) > 1 || byKey && len(agg.Keys) == 0 || !byKey && len(agg.Aggs) == 0 {
		return nil, errUnmapped
	}
	name := ""
	if byKey {
		name = agg.Keys[0].Name
	} else {
		name = agg.Aggs[0].Name
	}
	return &plan.Sort{Keys: []plan.SortKey{{Value: &plan.Field{Span: plan.Span{Start: dir.start, End: p.lastEnd()}, Name: name}, Desc: desc}}}, nil
}

// limit reads a row limit. With several numbers, or over two grouping keys,
// it limits grouping levels and not rows.
func (p *parser) limit(agg *plan.Aggregate) (*plan.Limit, error) {
	n := p.next()
	if n.kind != tWord {
		return nil, errSyntax
	}
	if p.peek(0).is(",") || !integerRe.MatchString(n.text) || n.text[0] == '-' || n.text[0] == '+' || agg != nil && len(agg.Keys) > 1 {
		return nil, errUnmapped
	}
	return &plan.Limit{N: n.text}, p.done()
}
