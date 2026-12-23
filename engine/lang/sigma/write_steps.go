package sigma

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// aggregation is "function(field) by fields" and the length of the time
// buckets.
type aggregation struct {
	head, by, window string
}

// aggregationText writes what an aggregation of a rule can say.
func aggregationText(x *plan.Aggregate, w *emit.Writer) (aggregation, *emit.Cannot) {
	var out aggregation
	fail := func(c *emit.Cannot) (aggregation, *emit.Cannot) { return aggregation{}, c }
	if x.Scope != plan.PerGroup || len(x.Aggs) != 1 {
		return fail(no(whatAggregate))
	}
	agg := x.Aggs[0]
	if agg.Cond != nil || agg.Max != "" {
		return fail(no(whatAggregate))
	}
	name := func(e plan.Expr) (string, *emit.Cannot) {
		field, ok := e.(*plan.Field)
		if !ok || !aggregationName.MatchString(field.Name) || aggregationWords.FindString(field.Name) != field.Name {
			return "", no("aggregate-field")
		}
		return field.Name, nil
	}
	fn := agg.Fn
	switch {
	case agg.Fn == plan.AggCount && len(agg.Args) == 0:
		out.head = "count()"
	case (agg.Fn == plan.AggDCount || agg.Fn == plan.AggSum || agg.Fn == plan.AggAvg || agg.Fn == plan.AggMin || agg.Fn == plan.AggMax) && len(agg.Args) == 1:
		field, c := name(agg.Args[0])
		if c != nil {
			return fail(c)
		}
		if fn == plan.AggDCount {
			fn = plan.AggCount
			if w != nil && w.Query().Lang == plan.KQL {
				w.Note(x.Span, noteDistinct, "The distinct count of the source is an estimate; Sigma counts exactly.")
			}
		}
		out.head = fn + "(" + field + ")"
	default:
		return fail(no("agg:" + agg.Native))
	}
	var keys []string
	for _, key := range x.Keys {
		if key.Value == nil {
			field, c := name(&plan.Field{Name: key.Name})
			if c != nil {
				return fail(c)
			}
			keys = append(keys, field)
			continue
		}
		size, ok := bucketSize(key.Value)
		if !ok || out.window != "" {
			return fail(no("computed-key"))
		}
		out.window = size
	}
	if len(keys) > 0 {
		out.by = " by " + strings.Join(keys, ", ")
	}
	return out, nil
}

// bucketSize returns the length of a time bucket over the event time.
func bucketSize(e plan.Expr) (string, bool) {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != plan.FnBin || len(call.Args) != 2 {
		return "", false
	}
	if _, ok := call.Args[0].(*plan.EventTime); !ok {
		return "", false
	}
	size, ok := call.Args[1].(*plan.Lit)
	if !ok || size.Kind != plan.Duration || !timespan.MatchString(size.Text) {
		return "", false
	}
	return size.Text, true
}

var compareSigns = map[plan.CmpOp]string{plan.Eq: "=", plan.Lt: "<", plan.Le: "<=", plan.Gt: ">", plan.Ge: ">="}

// thresholdText writes the comparison of the aggregate with a number.
func thresholdText(agg *plan.Aggregate, f *plan.Filter) (string, bool) {
	cmp, ok := f.Cond.(*plan.Cmp)
	if !ok || agg == nil || len(agg.Aggs) != 1 {
		return "", false
	}
	field, isField := cmp.L.(*plan.Field)
	number, isNumber := cmp.R.(*plan.Lit)
	if !isField || !isNumber || field.Name != agg.Aggs[0].Name || compareSigns[cmp.Op] == "" {
		return "", false
	}
	if number.Kind != plan.Int && number.Kind != plan.Float || !decimalInt.MatchString(number.Text) && !decimalFloat.MatchString(number.Text) {
		return "", false
	}
	return " " + compareSigns[cmp.Op] + " " + number.Text, true
}

// checkSequence says whether a temporal correlation says the same.
func checkSequence(x *plan.Sequence) *emit.Cannot {
	if x.Until != nil || x.MaxSpan == nil || !timespan.MatchString(x.MaxSpan.Text) || len(x.Steps) < 2 || slices.Contains(x.By, "") {
		return no(whatSequence)
	}
	for _, step := range x.Steps {
		if len(step.By) > 0 || step.Missing || step.Runs != "" {
			return no(whatSequence)
		}
		if _, c := buildCondition(step.Cond, step.Span, nil); c != nil {
			return c
		}
	}
	return nil
}
