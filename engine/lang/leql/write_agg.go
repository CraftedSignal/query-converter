package leql

import (
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// maxGroupKeys is the number of keys Rapid7 documents for groupby().
const maxGroupKeys = 5

// Calculations over a key, by canonical aggregate.
var aggNames = map[string]string{
	plan.AggCount: fnCount, plan.AggSum: "sum", plan.AggAvg: "average", plan.AggDCount: "unique",
	plan.AggMin: "min", plan.AggMax: "max", plan.AggPercentile: fnPercentile,
}

// timeKey returns the time bin among the keys, or nil.
func timeKey(a *plan.Aggregate) *plan.Call {
	for _, k := range a.Keys {
		if call := eventBin(k.Value); call != nil {
			return call
		}
	}
	return nil
}

func eventBin(e plan.Expr) *plan.Call {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != plan.FnBin || len(call.Args) != 2 {
		return nil
	}
	if _, ok := call.Args[0].(*plan.EventTime); !ok {
		return nil
	}
	return call
}

// sliceSize spells a duration as timeslice takes it: whole s, m, h or d.
func sliceSize(e plan.Expr) (string, bool) {
	lit, ok := e.(*plan.Lit)
	if !ok || lit.Kind != plan.Duration {
		return "", false
	}
	digits := strings.TrimRight(lit.Text, "smhdw")
	unit := lit.Text[len(digits):]
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return "", false
	}
	switch unit {
	case "s", "m", "h", "d":
		return digits + unit, true
	case "w":
		return strconv.Itoa(7*n) + "d", true
	case "ms":
		if n%1000 == 0 {
			return strconv.Itoa(n/1000) + "s", true
		}
	}
	return "", false
}

// calculation spells one aggregate.
func (out *writer) calculation(a plan.Agg) (string, *emit.Cannot) {
	if a.Cond != nil {
		return "", refuse("conditional-aggregate")
	}
	if a.Max != "" {
		return "", refuse("value-limit")
	}
	name := aggNames[a.Fn]
	own := a.Fn == "" && out.q.Lang == plan.LEQL
	switch {
	case own:
		name = a.Native
	case a.Fn == plan.AggStdev:
		// LEQL does not say whether its standard deviation is the sample one.
		return "", emit.No(plan.NotMapped, "fn:"+a.Fn)
	case name == "":
		what := a.Fn
		if what == "" {
			what = a.Native
		}
		return "", refuse("fn:" + what)
	}
	args := a.Args
	if len(args) == 1 {
		if _, star := args[0].(*plan.Star); star && a.Fn == plan.AggCount {
			args = nil
		}
	}
	// A percentile's number follows its key in the argument list.
	if strings.EqualFold(name, fnPercentile) || strings.EqualFold(name, "pctl") {
		if len(args) == 0 {
			return "", emit.No(plan.NotMapped, "fn:"+fnPercentile)
		}
		p, ok := args[len(args)-1].(*plan.Lit)
		if !ok || !numberRe.MatchString(p.Text) || len(args) == 1 && !own {
			return "", emit.No(plan.NotMapped, "fn:"+fnPercentile)
		}
		name += "(" + p.Text + ")"
		args = args[:len(args)-1]
	}
	switch {
	case len(args) == 0 && (a.Fn == plan.AggCount || own):
		return name, nil
	case len(args) != 1:
		return "", emit.No(plan.NotMapped, "fn:"+a.Fn)
	}
	f, ok := args[0].(*plan.Field)
	if !ok {
		return "", noValue(args[0])
	}
	text, no := key(f.Name)
	return name + ":" + text, no
}

// aggregate writes groupby, calculate and timeslice.
func (out *writer) aggregate(a *plan.Aggregate, c *clauses) *emit.Cannot {
	switch a.Scope {
	case plan.PerRow:
		return refuse("eventstats")
	case plan.Running:
		return refuse("streamstats")
	}
	switch {
	case len(a.Aggs) == 0:
		return refuse("distinct")
	case len(a.Aggs) > 1:
		return refuse("multiple-aggregates")
	}
	at := out.stage(a)
	var keys []string
	slice := ""
	for _, k := range a.Keys {
		if call := eventBin(k.Value); call != nil {
			size, ok := sliceSize(call.Args[1])
			if !ok || slice != "" {
				return emit.No(plan.NotMapped, clTimeslice)
			}
			slice = size
			continue
		}
		name := k.Name
		if k.Value != nil {
			f, ok := k.Value.(*plan.Field)
			if !ok {
				return refuse("computed-key")
			}
			if f.Name != k.Name {
				return refuse(whatRename)
			}
		}
		text, no := key(name)
		if no != nil {
			return no
		}
		keys = append(keys, text)
		if !a.KeepMissing && !plan.Present(out.q.Root.Stages, at, name) {
			out.w.Note(a.Span, "missing-values", "LEQL keeps a group for entries without the key.")
		}
	}
	if len(keys) > maxGroupKeys {
		return refuse("groupby-limit")
	}
	calc, no := out.calculation(a.Aggs[0])
	if no != nil {
		return no
	}
	out.agg = a
	if len(keys) > 0 {
		c.group = append(c.group, "groupby("+strings.Join(keys, ", ")+")")
	}
	c.calculate = append(c.calculate, "calculate("+calc+")")
	if slice != "" {
		c.timeslice = append(c.timeslice, "timeslice("+slice+")")
	}
	return nil
}

// having writes a test of the calculated value: one comparison with a number.
func (out *writer) having(f *plan.Filter) (string, *emit.Cannot) {
	test, negated := plan.Simplify(f.Cond), false
	if not, ok := test.(*plan.Not); ok {
		test, negated = not.X, true
	}
	cmp, ok := test.(*plan.Cmp)
	if !ok || negated && cmp.Op != plan.Eq || cmp.CI {
		return "", refuse(whatAfterAgg)
	}
	name, isField := cmp.L.(*plan.Field)
	lit, isLit := cmp.R.(*plan.Lit)
	agg := out.agg.Aggs[0]
	if !isField || !isLit || name.Name != agg.Name || lit.Kind != plan.Int && lit.Kind != plan.Float || !numberRe.MatchString(lit.Text) {
		return "", refuse(whatAfterAgg)
	}
	calc, no := out.calculation(agg)
	// Rapid7 documents having() on a percentile only with a key.
	if no != nil || strings.HasPrefix(calc, fnPercentile) && !strings.Contains(calc, ":") {
		return "", refuse(whatAfterAgg)
	}
	op := symbols[cmp.Op]
	if negated {
		op = "!="
	}
	return calc + " " + op + " " + lit.Text, nil
}

// sorting writes sort(): by the calculated value, or with #key by the one
// grouping key. LEQL sorts each grouping level and each slice by itself.
func (out *writer) sorting(span plan.Span, keys []plan.SortKey) (string, *emit.Cannot) {
	a := out.agg
	if a == nil || len(keys) != 1 || timeKey(a) != nil || len(a.Keys) > 1 {
		return "", refuse("sort")
	}
	f, ok := keys[0].Value.(*plan.Field)
	if !ok {
		return "", refuse("sort")
	}
	dir := "asc"
	if keys[0].Desc {
		dir = "desc"
	}
	switch {
	case f.Name == a.Aggs[0].Name:
	case len(a.Keys) == 1 && f.Name == a.Keys[0].Name:
		dir += "#key"
		if keys[0].Nulls != plan.NullsDefault && a.KeepMissing && !plan.Present(out.q.Root.Stages, out.stage(a), f.Name) {
			out.w.Note(span, "missing-values", "LEQL does not say where the group of entries without the key sorts.")
		}
	default:
		return "", refuse("sort")
	}
	return "sort(" + dir + ")", nil
}

// limit writes limit(n): of entries, or of the groups of one key.
func (out *writer) limit(n string, tail bool) (string, *emit.Cannot) {
	switch {
	case tail:
		return "", refuse("tail")
	case out.agg != nil && (timeKey(out.agg) != nil || len(out.agg.Keys) > 1):
		return "", refuse("limit")
	case !integerRe.MatchString(n) || n[0] == '-' || n[0] == '+':
		return "", emit.No(plan.NotMapped, "limit")
	}
	return "limit(" + n + ")", nil
}
