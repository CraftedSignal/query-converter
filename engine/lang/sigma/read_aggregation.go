package sigma

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	whatAggregation = "aggregation"
	whatNear        = "near"
	distinctWord    = "distinct"
	groupByWord     = "group_by"
	whereWord       = "where"
	overWord        = "over"
)

var aggregationWords = regexp.MustCompile(`>=|<=|==|!=|[(),<>=]|[^\s(),<>=!]+|\S`)

var aggregationOps = map[string]plan.CmpOp{">": plan.Gt, ">=": plan.Ge, "<": plan.Lt, "<=": plan.Le, "=": plan.Eq}

var aggregationName = regexp.MustCompile(`^[\pL_@][\pL\pN_.\-@]*$`)

// aggregate reads "function(field) [by fields] operator number", the
// aggregation of the first Sigma condition syntax. A count of a field counts
// its distinct values. What it cannot read it keeps, and returns as unread too.
func (d *detector) aggregate(span plan.Span, text string, framed bool) (steps []plan.Stage, unread *plan.Opaque) {
	words := aggregationWords.FindAllString(text, -1)
	if len(words) > 0 && strings.EqualFold(words[0], whatNear) {
		unread = d.opaque(span, plan.NotMapped, whatNear)
		return []plan.Stage{unread}, unread
	}
	fail := func() ([]plan.Stage, *plan.Opaque) {
		o := d.opaque(span, plan.Unreadable, whatAggregation)
		return []plan.Stage{o}, o
	}
	at := 0
	next := func() string {
		if at >= len(words) {
			return ""
		}
		at++
		return words[at-1]
	}
	peek := func() string {
		if at >= len(words) {
			return ""
		}
		return words[at]
	}
	// name reads a field name. The name of a selection is not one.
	name := func() (string, bool) {
		word := next()
		return word, aggregationName.MatchString(word) && d.byName[word] == nil
	}
	fn := strings.ToLower(next())
	if fn == groupByWord {
		if steps, ok := d.groupWhere(span, words); ok {
			return steps, nil
		}
		return fail()
	}
	switch fn {
	case plan.AggCount, plan.AggMin, plan.AggMax, plan.AggAvg, plan.AggSum:
	default:
		return fail()
	}
	agg := plan.Agg{Span: span, Name: fn, Fn: fn, Native: fn}
	if next() != "(" {
		return fail()
	}
	if peek() != ")" {
		// "count(distinct x)" and "count(distinct(x))" say what "count(x)"
		// says.
		wrapped := false
		if fn == plan.AggCount && strings.EqualFold(peek(), distinctWord) && at+1 < len(words) && words[at+1] != ")" {
			next()
			if wrapped = peek() == "("; wrapped {
				next()
			}
		}
		field, ok := name()
		if wrapped && next() != ")" {
			return fail()
		}
		if !ok {
			return fail()
		}
		agg.Args = []plan.Expr{&plan.Field{Name: field}}
		if fn == plan.AggCount {
			agg.Fn = plan.AggDCount
		}
	} else if fn != plan.AggCount {
		return fail()
	}
	if next() != ")" {
		return fail()
	}
	var keys []plan.Key
	by := func() bool {
		if !strings.EqualFold(peek(), "by") {
			return true
		}
		next()
		for {
			field, ok := name()
			if !ok {
				return false
			}
			keys = append(keys, plan.Key{Name: field})
			if peek() != "," {
				return true
			}
			next()
		}
	}
	if !by() {
		return fail()
	}
	op, ok := aggregationOps[next()]
	if !ok {
		return fail()
	}
	number := next()
	value := &plan.Lit{Kind: plan.Int, Text: number}
	switch {
	case decimalInt.MatchString(number):
	case decimalFloat.MatchString(number):
		value.Kind = plan.Float
	default:
		return fail()
	}
	// Some rules put the groups after the threshold.
	if len(keys) == 0 && !by() {
		return fail()
	}
	// Some write the time frame there: "over 1h".
	if !framed && strings.EqualFold(peek(), overWord) && at+2 == len(words) && timespan.MatchString(words[at+1]) {
		keys = append(keys, d.bucket(span, words[at+1]))
		at += 2
	}
	if at != len(words) {
		return fail()
	}
	return []plan.Stage{
		&plan.Aggregate{Span: span, Keys: keys, Aggs: []plan.Agg{agg}},
		&plan.Filter{Span: span, Cond: &plan.Cmp{Op: op, L: &plan.Field{Name: agg.Name}, R: value}},
	}, nil
}

// groupWhere reads "group_by(fields) | where count(...) op number".
// This is not Sigma syntax; rules that use it say what it says.
func (d *detector) groupWhere(span plan.Span, words []string) ([]plan.Stage, bool) {
	at := 1
	take := func(want string) bool {
		if at < len(words) && strings.EqualFold(words[at], want) {
			at++
			return true
		}
		return false
	}
	name := func() (string, bool) {
		if at >= len(words) || !aggregationName.MatchString(words[at]) || d.byName[words[at]] != nil {
			return "", false
		}
		at++
		return words[at-1], true
	}
	if !take("(") {
		return nil, false
	}
	var keys []plan.Key
	for {
		field, ok := name()
		if !ok {
			return nil, false
		}
		keys = append(keys, plan.Key{Name: field})
		if !take(",") {
			break
		}
	}
	if !take(")") || !take("|") || !take(whereWord) {
		return nil, false
	}
	// A Sigma rule has one aggregation, so one count is all that is read.
	if !take(plan.AggCount) || !take("(") {
		return nil, false
	}
	agg := plan.Agg{Span: span, Name: plan.AggCount, Fn: plan.AggCount, Native: plan.AggCount}
	if take(distinctWord) {
		wrapped := take("(")
		field, ok := name()
		if !ok || wrapped && !take(")") {
			return nil, false
		}
		agg.Fn, agg.Args = plan.AggDCount, []plan.Expr{&plan.Field{Name: field}}
	}
	if !take(")") || at+2 != len(words) {
		return nil, false
	}
	op, ok := aggregationOps[words[at]]
	if !ok || !decimalInt.MatchString(words[at+1]) {
		return nil, false
	}
	d.assume(span, "`group_by` and `where` are not Sigma syntax; they are read as: group the events by those fields and keep the groups that pass.")
	return []plan.Stage{
		&plan.Aggregate{Span: span, Keys: keys, Aggs: []plan.Agg{agg}},
		&plan.Filter{Span: span, Cond: &plan.Cmp{Op: op, L: &plan.Field{Name: agg.Name}, R: &plan.Lit{Kind: plan.Int, Text: words[at+1]}}},
	}, true
}
