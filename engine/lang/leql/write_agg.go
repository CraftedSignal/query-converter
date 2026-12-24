package leql

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// allGroupsClause asks for the most groups Rapid7 documents limit() to list for
// a key (components page); without a limit() it lists 40.
var allGroupsClause = clLimit + "(" + strconv.Itoa(plan.MostGroups) + ")"

// grouped reports an aggregation that lists groups: it has a key that is not
// the time slice.
func grouped(a *plan.Aggregate) bool {
	return a != nil && slices.ContainsFunc(a.Keys, func(k plan.Key) bool { return eventBin(k.Value) == nil })
}

// approximateGroups is what Rapid7 says beyond the number of groups listed
// (components page).
const approximateGroups = "Above 10,000 groups LEQL returns a statistical approximation instead of literal counts, and possibly no groups."

// keptRows is the number of rows a step after the first aggregation keeps, or
// "". What follows a second aggregation is about its groups.
func keptRows(stages []plan.Stage) string {
	at := slices.IndexFunc(stages, func(st plan.Stage) bool { _, ok := st.(*plan.Aggregate); return ok })
	for _, st := range stages[at+1:] {
		switch x := st.(type) {
		case *plan.Limit:
			return x.N
		case *plan.Top:
			return x.N
		case *plan.Aggregate:
			return ""
		}
	}
	return ""
}

// allGroups is the limit() to write after a grouping that no limit is written
// for. LEQL's own text says so itself, by the reader's note.
func (out *writer) allGroups() string {
	if !grouped(out.agg) {
		return ""
	}
	if out.q.Lang == plan.LEQL {
		// The note of a written limit(10000) has that clause's text; the note
		// of the 40 default has the grouping's, and then no limit() is written.
		if !slices.ContainsFunc(out.q.Notes, func(n plan.Note) bool { return n.Code == plan.NoteGroupLimit && n.Span != out.agg.Span }) {
			return ""
		}
		return allGroupsClause
	}
	listed := "them all"
	if n := keptRows(out.q.Root.Stages); n != "" {
		listed = n + " of them"
	}
	verb := "lists"
	if listed != "them all" {
		verb = "keeps"
	}
	out.w.Note(out.agg.Span, plan.NoteGroupLimit, "limit(10000) is written, the most groups LEQL lists for a key (it lists 40 without one); the source %s %s. "+approximateGroups, verb, listed)
	return allGroupsClause
}

// maxGroupKeys is the number of keys Rapid7 documents for groupby().
const maxGroupKeys = 5

// Calculations over a key, by canonical aggregate.
var aggNames = map[string]string{
	plan.AggCount: fnCount, plan.AggSum: "sum", plan.AggAvg: "average", plan.AggDCount: "unique",
	plan.AggMin: "min", plan.AggMax: "max", plan.AggPercentile: fnPercentile,
	plan.AggStdev: "standarddeviation",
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
	if a.Fn == plan.AggSum && len(a.Args) == 1 && eventSize(a.Args[0]) {
		if out.q.Lang != plan.LEQL {
			out.w.Note(a.Span, plan.NoteEventText, "calculate(bytes) counts the bytes of the entry; the source counts its characters.")
		}
		return fnBytes, nil
	}
	switch {
	case own:
		name = a.Native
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
	field, ok := fieldName(args[0])
	if !ok {
		return "", noValue(args[0])
	}
	text, no := out.key(field)
	return name + ":" + text, no
}

// aggregate writes groupby, calculate and timeslice.
func (out *writer) aggregate(st *plan.Aggregate, c *clauses) *emit.Cannot {
	a := st
	switch a.Scope {
	case plan.PerRow:
		return refuse("eventstats")
	case plan.Running:
		return refuse("streamstats")
	}
	// A grouping without a calculation asks for one row per combination: LEQL
	// gives it by counting each.
	if len(a.Aggs) == 0 {
		if len(a.Keys) == 0 {
			return refuse("distinct")
		}
		counted := *a
		counted.Aggs = []plan.Agg{{Span: a.Span, Name: fnCount, Fn: plan.AggCount, Native: fnCount}}
		a = &counted
		out.w.Note(a.Span, plan.NoteGroupCount, "LEQL lists each combination together with the number of its entries.")
		return out.grouping(a, out.stage(st), c)
	}
	return out.grouping(a, out.stage(a), c)
}

// grouping writes an aggregation that has its calculation; at is the index of
// its step.
func (out *writer) grouping(a *plan.Aggregate, at int, c *clauses) *emit.Cannot {
	switch {
	case len(a.Aggs) > 1:
		return refuse("multiple-aggregates")
	}
	var keys []string
	slice := ""
	for _, k := range a.Keys {
		if call := eventBin(k.Value); call != nil {
			size, ok := sliceSize(call.Args[1])
			if !ok || slice != "" {
				return refuse(clTimeslice)
			}
			slice = size
			if k.Name != plan.TimeName {
				out.w.Note(a.Span, plan.NoteColumnName, "LEQL cannot name the time slices.")
			}
			continue
		}
		name := k.Name
		if k.Value != nil {
			field, ok := fieldName(k.Value)
			if !ok {
				return refuse("computed-key")
			}
			if field != k.Name {
				return refuse(whatRename)
			}
		}
		text, no := out.key(name)
		if no != nil {
			return no
		}
		keys = append(keys, text)
		if !a.KeepMissing && !plan.KeysPresent(out.q.Root.Stages, at) {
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
	// LEQL calls the result by its calculation and cannot rename it.
	if named, err := out.parser(calc).calculation(); err != nil || named.Name != a.Aggs[0].Name {
		out.w.Note(a.Span, plan.NoteColumnName, "LEQL names the result after its calculation: %s.", calc)
	}
	out.agg = a
	if len(keys) > 0 {
		c.group = append(c.group, "groupby("+strings.Join(keys, ", ")+")")
	}
	c.calculate = append(c.calculate, "calculate("+calc+")")
	if slice != "" {
		c.timeslice = append(c.timeslice, "timeslice("+slice+")")
		// The reader of LEQL text has noted this already.
		if out.q.Lang != plan.LEQL {
			out.w.Note(a.Span, "assumed-definition", "timeslice(d) cuts its slices from the start of the searched range, not at clock boundaries.")
		}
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
// grouping key. LEQL sorts each grouping level and each slice by itself, so
// only its own text keeps an order over two keys or two specifications.
func (out *writer) sorting(span plan.Span, keys []plan.SortKey) (string, *emit.Cannot) {
	a, own := out.agg, out.q.Lang == plan.LEQL
	// Without a grouping sort() orders the entries by their time.
	if a == nil && byTime(keys) {
		if keys[0].Desc {
			return "sort(desc)", nil
		}
		return "sort(asc)", nil
	}
	if a == nil || timeKey(a) != nil || len(keys) == 0 || len(keys) > 2 ||
		len(keys) == 2 && (!own || len(a.Keys) != 1) || len(a.Keys) > 1 && !own {
		return "", refuse("sort")
	}
	// A sort() of LEQL's own text is written back as it is.
	if out.q.Lang != plan.LEQL && ownOrder(a, keys) {
		return "", nil
	}
	specs := make([]string, len(keys))
	for i, k := range keys {
		field, ok := fieldName(k.Value)
		if !ok {
			return "", refuse("sort")
		}
		specs[i] = "asc"
		if k.Desc {
			specs[i] = "desc"
		}
		switch {
		case field == a.Aggs[0].Name && i == 0:
		case len(a.Keys) == 1 && field == a.Keys[0].Name && i == len(keys)-1:
			specs[i] += "#key"
			if k.Nulls != plan.NullsDefault && a.KeepMissing && !plan.Present(out.q.Root.Stages, out.stage(a), field) {
				out.w.Note(span, "missing-values", "LEQL does not say where the group of entries without the key sorts.")
			}
		default:
			return "", refuse("sort")
		}
		// A group may have no value of a sum or the like; a count always has one.
		if fn := a.Aggs[0].Fn; field == a.Aggs[0].Name && k.Nulls != plan.NullsDefault && !own && fn != plan.AggCount && fn != plan.AggDCount {
			out.w.Note(span, plan.NoteRowOrder, "LEQL does not say where a group without a value sorts.")
		}
	}
	return "sort(" + strings.Join(specs, ", ") + ")", nil
}

// tail says the time order in which the last entries come first. SPL lists
// entries newest first, so its last ones are the oldest.
func (out *writer) tail() (string, *emit.Cannot) {
	if out.q.Lang != plan.SPL || out.agg != nil {
		return "", refuse("tail")
	}
	return "sort(asc)", nil
}

// smaller is n, or the number of the limit written already when that is less.
func smaller(n string, written []string) string {
	if len(written) == 0 {
		return n
	}
	first := strings.TrimSuffix(strings.TrimPrefix(written[0], clLimit+"("), ")")
	a, errA := strconv.Atoi(n)
	b, errB := strconv.Atoi(first)
	if errA == nil && errB == nil && b < a {
		return first
	}
	return n
}

// limit writes limit(n): of entries, or of the groups of one key.
func (out *writer) limit(n string) (string, *emit.Cannot) {
	switch {
	case out.agg != nil && (timeKey(out.agg) != nil || len(out.agg.Keys) > 1):
		return "", refuse("limit")
	case !integerRe.MatchString(n) || n[0] == '-' || n[0] == '+':
		return "", emit.No(plan.NotMapped, "limit")
	}
	if count, err := strconv.Atoi(n); grouped(out.agg) && out.q.Lang != plan.LEQL && (err != nil || count > plan.MostGroups) {
		out.w.Note(out.agg.Span, plan.NoteGroupLimit, "LEQL lists at most 10,000 groups for a key; the source asks for %s. "+approximateGroups, n)
		return allGroupsClause, nil
	}
	return "limit(" + n + ")", nil
}

// parser reads written text back.
func (out *writer) parser(text string) *parser { return &parser{text: text, toks: lex(text)} }

// byTime reports an order by the time of the entry alone.
func byTime(keys []plan.SortKey) bool {
	if len(keys) != 1 {
		return false
	}
	_, ok := keys[0].Value.(*plan.EventTime)
	return ok
}

// eventSize reports the length of the event text, which calculate(bytes) adds up.
func eventSize(e plan.Expr) bool {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != plan.FnLen || len(call.Args) != 1 {
		return false
	}
	f, ok := call.Args[0].(*plan.Field)
	return ok && f.Name == plan.RawName
}

// ownOrder reports the order LEQL lists the groups of one key in without a
// sort(): from the most common down (components page, said of
// calculate(count)).
func ownOrder(a *plan.Aggregate, keys []plan.SortKey) bool {
	if len(a.Keys) != 1 || !grouped(a) || len(keys) != 1 || !keys[0].Desc {
		return false
	}
	calc := a.Aggs[0]
	field, ok := fieldName(keys[0].Value)
	return ok && field == calc.Name && calc.Fn == plan.AggCount && len(calc.Args) == 0
}
