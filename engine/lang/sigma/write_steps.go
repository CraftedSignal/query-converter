package sigma

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// aggregation is "function(field) by fields" and the length of the time
// buckets.
type aggregation struct {
	head, by, window string
}

// aggregationText writes what an aggregation of a rule can say.
func aggregationText(x *plan.Aggregate, t timeField, w *emit.Writer) (aggregation, *emit.Cannot) {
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
		var written string
		switch x := e.(type) {
		case *plan.Field:
			written = x.Name
		case *plan.EventTime:
			written = plan.TimeName
		default:
			return "", no("aggregate-field")
		}
		written, c := t.spell(written)
		if c != nil {
			return "", c
		}
		if !aggregationName.MatchString(written) || aggregationWords.FindString(written) != written {
			return "", no("aggregate-field")
		}
		return written, nil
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

// bound is one comparison of the aggregate with a number.
type bound struct {
	op     plan.CmpOp
	number string
	neq    bool
}

// thresholdsOf retains the legacy/count comparison and literal profile.
func thresholdsOf(agg *plan.Aggregate, f *plan.Filter) ([]bound, bool) {
	return aggregateThresholds(agg, f, false, 0)
}

// sumThresholds uses the same comparison owner with metric-specific forms.
func sumThresholds(agg *plan.Aggregate, f *plan.Filter, inputBytes int) ([]bound, bool) {
	if agg == nil || len(agg.Aggs) != 1 || agg.Aggs[0].Fn != plan.AggSum {
		return nil, false
	}
	return aggregateThresholds(agg, f, true, inputBytes)
}

// aggregateThresholds owns aggregate-result binding, comparison shape and
// duplicate keys; metric extends only the literal and negation profile.
func aggregateThresholds(agg *plan.Aggregate, f *plan.Filter, metric bool, inputBytes int) ([]bound, bool) {
	if agg == nil || len(agg.Aggs) != 1 {
		return nil, false
	}
	items := []plan.Expr{f.Cond}
	if and, ok := f.Cond.(*plan.And); ok {
		items = and.Items
	}
	if len(items) == 0 || metric && len(items) > 2 {
		return nil, false
	}
	seen := map[string]bool{}
	var out []bound
	for _, item := range items {
		negated := false
		if n, ok := item.(*plan.Not); ok {
			if !metric {
				return nil, false
			}
			negated = true
			item = n.X
		}
		cmp, ok := item.(*plan.Cmp)
		if !ok || compareSigns[cmp.Op] == "" || negated && cmp.Op != plan.Eq {
			return nil, false
		}
		field, ok := cmp.L.(*plan.Field)
		if !ok || field.Name != agg.Aggs[0].Name {
			return nil, false
		}
		value := cmp.R
		negative := false
		if n, ok := value.(*plan.Neg); ok {
			if !metric {
				return nil, false
			}
			negative = true
			value = n.X
		}
		number, ok := value.(*plan.Lit)
		if !ok || number.Kind != plan.Int && number.Kind != plan.Float {
			return nil, false
		}
		text := number.Text
		if negative {
			text = "-" + text
		}
		if !decimalInt.MatchString(text) && !decimalFloat.MatchString(text) {
			return nil, false
		}
		if metric {
			if number.Kind == plan.Int && !decimalInt.MatchString(text) {
				return nil, false
			}
			if number.Kind == plan.Float {
				// Use the reader's exact bounded decimal expansion, so written exponents
				// reach the same fixed point without changing value or Float kind.
				node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: text}
				normalized, ok := metricNumberLit(node, inputBytes)
				if !ok {
					return nil, false
				}
				text = normalized.Text
			}
		}
		key := boundKeys[cmp.Op]
		if negated {
			key = "neq"
		}
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		out = append(out, bound{op: cmp.Op, number: text, neq: negated})
	}
	return out, true
}

// sumInWindows admits only a positive representable window and distinct named groups.
func sumInWindows(agg *plan.Aggregate, bounds []bound, t timeField) bool {
	if agg == nil || len(agg.Aggs) != 1 || agg.Aggs[0].Fn != plan.AggSum || len(bounds) < 1 || len(bounds) > 2 {
		return false
	}
	head, c := aggregationText(agg, t, nil)
	if c != nil || len(head.window) < 2 {
		return false
	}
	// The compiled Sigma target rejects week units even though the reader
	// recognizes them; use the target-supported correlation units only.
	unit := head.window[len(head.window)-1:]
	if !strings.Contains("smhd", unit) || strings.Trim(head.window[:len(head.window)-1], "0") == "" {
		return false
	}
	groups := map[string]bool{}
	for _, key := range agg.Keys {
		if key.Value == nil {
			if key.Name == "" || groups[key.Name] {
				return false
			}
			groups[key.Name] = true
		}
	}
	return len(groups) > 0
}

func sumResultName(agg *plan.Aggregate) string {
	used := map[string]bool{}
	for _, key := range agg.Keys {
		if key.Value == nil {
			used[key.Name] = true
		}
	}
	return metricResultName(used)
}

// countsInWindows says whether a correlation can hold the count: it counts
// events or distinct values in time windows, against whole numbers.
func countsInWindows(agg *plan.Aggregate, bounds []bound, t timeField) bool {
	head, c := aggregationText(agg, t, nil)
	if c != nil || head.window == "" {
		return false
	}
	if fn := agg.Aggs[0].Fn; fn != plan.AggCount && fn != plan.AggDCount {
		return false
	}
	for _, b := range bounds {
		if !decimalInt.MatchString(b.number) {
			return false
		}
	}
	return true
}

// checkSequence says whether a temporal correlation says the same: a time
// span, and steps that each match once. Join fields that differ between the
// steps are field aliases, so every step needs the same number of them.
func checkSequence(x *plan.Sequence, t timeField) *emit.Cannot {
	if x.Until != nil || x.MaxSpan == nil || !timespan.MatchString(x.MaxSpan.Text) || len(x.Steps) < 2 {
		return no(whatSequence)
	}
	names := slices.Clone(x.By)
	for _, step := range x.Steps {
		if len(step.By) != len(x.Steps[0].By) || step.Missing || step.Runs != "" {
			return no(whatSequence)
		}
		names = append(names, step.By...)
		if _, c := buildCondition(step.Cond, step.Span, t, nil); c != nil {
			return c
		}
	}
	for _, name := range names {
		if _, c := t.spell(name); c != nil {
			return c
		}
	}
	return nil
}

// resultName is what a rule calls the result of an aggregation function.
func resultName(fn string) string {
	if fn == plan.AggDCount {
		return plan.AggCount
	}
	return fn
}
