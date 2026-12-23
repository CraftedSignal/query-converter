package sigma

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	whatAggregation = "aggregation"
	whatNear        = "near"
)

var aggregationWords = regexp.MustCompile(`>=|<=|==|!=|[(),<>=]|[^\s(),<>=!]+|\S`)

var aggregationOps = map[string]plan.CmpOp{">": plan.Gt, ">=": plan.Ge, "<": plan.Lt, "<=": plan.Le, "=": plan.Eq}

var aggregationName = regexp.MustCompile(`^[\pL_@][\pL\pN_.\-@]*$`)

// aggregate reads "function(field) [by fields] operator number", the
// aggregation of the first Sigma condition syntax. A count of a field counts
// its distinct values.
func (d *detector) aggregate(span plan.Span, text string) []plan.Stage {
	words := aggregationWords.FindAllString(text, -1)
	if len(words) > 0 && strings.EqualFold(words[0], whatNear) {
		return []plan.Stage{d.opaque(span, plan.NotMapped, whatNear)}
	}
	unread := []plan.Stage{d.opaque(span, plan.Unreadable, whatAggregation)}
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
	switch fn {
	case plan.AggCount, plan.AggMin, plan.AggMax, plan.AggAvg, plan.AggSum:
	default:
		return unread
	}
	agg := plan.Agg{Span: span, Name: fn, Fn: fn, Native: fn}
	if next() != "(" {
		return unread
	}
	if peek() != ")" {
		field, ok := name()
		if !ok {
			return unread
		}
		agg.Args = []plan.Expr{&plan.Field{Name: field}}
		if fn == plan.AggCount {
			agg.Fn = plan.AggDCount
		}
	} else if fn != plan.AggCount {
		return unread
	}
	if next() != ")" {
		return unread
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
		return unread
	}
	op, ok := aggregationOps[next()]
	if !ok {
		return unread
	}
	number := next()
	value := &plan.Lit{Kind: plan.Int, Text: number}
	switch {
	case decimalInt.MatchString(number):
	case decimalFloat.MatchString(number):
		value.Kind = plan.Float
	default:
		return unread
	}
	// Some rules put the groups after the threshold.
	if len(keys) == 0 && !by() || at != len(words) {
		return unread
	}
	return []plan.Stage{
		&plan.Aggregate{Span: span, Keys: keys, Aggs: []plan.Agg{agg}},
		&plan.Filter{Span: span, Cond: &plan.Cmp{Op: op, L: &plan.Field{Name: agg.Name}, R: value}},
	}
}
