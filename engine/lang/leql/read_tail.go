package leql

import (
	"strconv"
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

// Calculations over a key that have a canonical aggregate.
var calcAggs = map[string]string{
	fnCount: plan.AggCount, "sum": plan.AggSum, "average": plan.AggAvg, "unique": plan.AggDCount,
	"min": plan.AggMin, "max": plan.AggMax, fnPercentile: plan.AggPercentile,
	"standarddeviation": plan.AggStdev,
}

var keyedCalcs = map[string]bool{fnBytes: true}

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
		case fnCount:
		case fnBytes:
			// The size of the log entries: the total length of their texts.
			// calculate(bytes:key) has no documented meaning and keeps no Fn.
			at := p.spanFrom(t.start)
			agg.Fn = plan.AggSum
			agg.Args = []plan.Expr{&plan.Call{Span: at, Fn: plan.FnLen, Native: t.text, Lang: plan.LEQL,
				Args: []plan.Expr{&plan.Field{Span: at, Name: plan.RawName}}}}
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

// dsc is the spelling of Rapid7's "tips and tricks" page.
var sortDirections = map[string]bool{"asc": false, "ascending": false, "desc": true, "descending": true, "dsc": true}

// sorting reads sort(): a direction orders by the calculated value, with #key
// by the grouping key. Of two specifications over one key, the value orders
// first and the key second.
func (p *parser) sorting(agg *plan.Aggregate) (*plan.Sort, error) {
	type spec struct {
		desc, byKey bool
		span        plan.Span
	}
	var specs []spec
	for {
		dir := p.next()
		desc, ok := sortDirections[strings.ToLower(dir.text)]
		if dir.kind != tWord || !ok {
			return nil, errSyntax
		}
		s := spec{desc: desc}
		if n := p.peek(0); n.kind == tWord {
			if n.text != "#key" {
				return nil, errUnmapped
			}
			s.byKey = true
			p.pos++
		}
		s.span = plan.Span{Start: dir.start, End: p.lastEnd()}
		specs = append(specs, s)
		if !p.peek(0).is(",") {
			break
		}
		p.pos++
	}
	if err := p.done(); err != nil {
		return nil, err
	}
	// Without a grouping Log Search orders the entries by their time.
	if agg == nil {
		if len(specs) != 1 || specs[0].byKey {
			return nil, errUnmapped
		}
		return &plan.Sort{Keys: []plan.SortKey{{Value: &plan.EventTime{Span: specs[0].span}, Desc: specs[0].desc}}}, nil
	}
	// With two keys only an order by the calculated value is read.
	if len(specs) > 2 || len(specs) == 2 && (len(agg.Keys) != 1 || specs[0].byKey || !specs[1].byKey) {
		return nil, errUnmapped
	}
	out := &plan.Sort{}
	for _, s := range specs {
		name := ""
		switch {
		case s.byKey && len(agg.Keys) == 1:
			name = agg.Keys[0].Name
		case !s.byKey && len(agg.Aggs) > 0:
			name = agg.Aggs[0].Name
		default:
			return nil, errUnmapped
		}
		out.Keys = append(out.Keys, plan.SortKey{Value: &plan.Field{Span: s.span, Name: name}, Desc: s.desc})
	}
	return out, nil
}

// allGroups reports a limit() of the most groups over a grouping: every group
// LEQL can list, which is no step of its own.
func allGroups(s segment) bool {
	if s.broken || !s.closed || len(s.inner)%2 != 1 {
		return false
	}
	for i, t := range s.inner {
		if i%2 == 0 && (t.kind != tWord || t.text != strconv.Itoa(maxGroups)) || i%2 == 1 && !t.is(",") {
			return false
		}
	}
	return true
}

// limit reads a row limit. Over two grouping keys it limits grouping levels and
// not rows. Each number applies to the key in the same position, so over one key
// only the first counts.
func (p *parser) limit(agg *plan.Aggregate) (*plan.Limit, error) {
	n := p.next()
	if n.kind != tWord {
		return nil, errSyntax
	}
	if !integerRe.MatchString(n.text) || n.text[0] == '-' || n.text[0] == '+' || agg != nil && len(agg.Keys) > 1 {
		return nil, errUnmapped
	}
	for p.peek(0).is(",") {
		// Without a grouping there is no key for a second number.
		if agg == nil || len(agg.Keys) != 1 {
			return nil, errUnmapped
		}
		p.pos++
		if extra := p.next(); extra.kind != tWord || !integerRe.MatchString(extra.text) {
			return nil, errSyntax
		}
	}
	return &plan.Limit{N: n.text}, p.done()
}
