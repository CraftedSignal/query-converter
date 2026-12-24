package spl

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var aggregates = map[string]string{
	"count": plan.AggCount, "c": plan.AggCount, "dc": plan.AggDCount, "distinct_count": plan.AggDCount, "estdc": plan.AggDCount,
	"sum": plan.AggSum, "avg": plan.AggAvg, "mean": plan.AggAvg, "min": plan.AggMin, "max": plan.AggMax,
	"values": plan.AggValues, "list": plan.AggList, "first": plan.AggFirst, "last": plan.AggLast,
	"earliest": plan.AggEarliest, "latest": plan.AggLatest, "median": plan.AggMedian, "mode": plan.AggMode,
	"stdev": plan.AggStdev, "var": plan.AggVariance, "range": plan.AggRange,
}

// otherAggregates have no canonical name.
var otherAggregates = map[string]bool{
	"stdevp": true, "varp": true, "sumsq": true, "rate": true, "earliest_time": true, "latest_time": true,
	"sparkline": true, "per_second": true, "per_minute": true, "per_hour": true, "per_day": true,
}

var percentile = regexp.MustCompile(`^(perc|p|exactperc|upperperc)([0-9]+(\.[0-9]+)?)$`)

// aggregate reads one aggregation with its alias from toks[i:] and returns the
// index behind it.
func (r *reader) aggregate(toks []token, i int) (plan.Agg, int, error) {
	var agg plan.Agg
	word := toks[i]
	if word.kind == tMacro {
		return agg, i, errNotMapped
	}
	if word.kind != tWord {
		return agg, i, errSyntax
	}
	name := strings.ToLower(word.text)
	agg.Native, agg.Span = word.text, span(word)
	agg.Fn = aggregates[name]
	pct := percentile.FindStringSubmatch(name)
	if pct != nil && pct[1] != "upperperc" {
		agg.Fn = plan.AggPercentile
	}
	i++
	// An unknown name with parentheses is a function without a canonical name.
	if agg.Fn == "" && pct == nil && !otherAggregates[name] && !(i < len(toks) && toks[i].op("(")) {
		return agg, i, errSyntax
	}
	if i < len(toks) && toks[i].op("(") {
		end := closing(toks, i)
		if end < 0 {
			return agg, i, errSyntax
		}
		agg.End = toks[end].end
		agg.Name = r.text[word.start:agg.End]
		if err := r.aggregateArgument(&agg, toks[i+1:end]); err != nil {
			return agg, i, err
		}
		i = end + 1
	} else {
		switch {
		case agg.Fn == plan.AggCount:
			agg.Name = "count"
		case name == "sparkline":
			agg.Name = name
		default:
			return agg, i, errSyntax
		}
	}
	if agg.Fn == plan.AggPercentile {
		agg.Args = append(agg.Args, &plan.Lit{Span: agg.Span, Kind: literal(pct[2], false, agg.Span).Kind, Text: pct[2]})
	}
	if i < len(toks) && (toks[i].word("as")) {
		if i+1 >= len(toks) || !isName(toks[i+1]) {
			return agg, i, errSyntax
		}
		agg.Name, agg.End = toks[i+1].name(), toks[i+1].end
		if strings.Contains(agg.Name, "*") {
			return agg, i, errNotMapped
		}
		i += 2
	}
	return agg, i, nil
}

func (r *reader) aggregateArgument(agg *plan.Agg, inner []token) error {
	switch {
	case len(inner) == 0:
		return nil
	case len(inner) == 1 && isName(inner[0]):
		if strings.Contains(inner[0].name(), "*") {
			return errNotMapped
		}
		agg.Args = []plan.Expr{field(inner[0])}
		return nil
	case inner[0].word("eval") && len(inner) > 2 && inner[1].op("(") && closing(inner, 1) == len(inner)-1:
		toks, ok := lexEval(r.masked, inner[1].end, inner[len(inner)-1].start)
		if !ok {
			return errSyntax
		}
		n, err := r.parseEval(toks)
		if err != nil {
			return err
		}
		if agg.Fn == plan.AggCount && condition(n) {
			agg.Cond = plan.Simplify(r.truth(n).T)
		} else {
			agg.Args = []plan.Expr{r.value(n)}
		}
		return nil
	}
	return errSyntax
}

// condition reports whether an expression is a test.
func condition(n *node) bool {
	switch n.op {
	case "and", "or", "xor", "not", "cmp", "like", "in":
		return true
	case "call":
		switch strings.ToLower(n.name) {
		case "isnull", "isnotnull", "like", "match", "cidrmatch", "in", "searchmatch":
			return true
		}
	}
	return false
}

// keys reads the fields of a BY clause; _time takes the span written beside it.
func (c *command) keys(toks []token, timeSpan *plan.Lit) ([]plan.Key, error) {
	opts, rest := options(toks, "span")
	if o, ok := opts["span"]; ok {
		size, ok := binSize(o.value, c.span)
		if !ok {
			return nil, errNotMapped
		}
		timeSpan = size
	}
	list, err := names(rest)
	if err != nil {
		return nil, err
	}
	list = namedOnce(list)
	var out []plan.Key
	used := false
	for _, t := range list {
		if strings.Contains(t.name(), "*") {
			return nil, errNotMapped
		}
		key := plan.Key{Span: span(t), Name: t.name()}
		if key.Name == "_time" && timeSpan != nil {
			key.Value = call(plan.FnBin, "span", span(t), field(t), timeSpan)
			used = true
		}
		out = append(out, key)
	}
	// A span without _time among the keys bins nothing the reader knows.
	if _, ok := opts["span"]; ok && !used {
		return nil, errNotMapped
	}
	return out, nil
}

// running says which rows a streamstats reads: the last window of them, without
// the row itself, and whether the window is counted over all rows before the
// ones of the row's keys are taken (global, which is true unless it says not).
func running(opts map[string]option, out *plan.Aggregate) bool {
	if w, ok := opts["window"]; ok && w.value != "0" {
		if n, err := strconv.Atoi(w.value); err != nil || n < 0 {
			return false
		}
		out.Window = w.value
	}
	if current, ok := opts["current"]; ok {
		out.SkipCurrent = !truthy(current.value)
	}
	global, ok := opts["global"]
	out.AcrossKeys = out.Window != "" && len(out.Keys) > 0 && (!ok || truthy(global.value))
	return true
}

// runningOptions are the options of streamstats that the step itself holds or
// that the model cannot say.
var runningOptions = map[string]bool{"current": true, "window": true, "global": true}

var resetOptions = []string{"reset_on_change", "reset_before", "reset_after", "time_window"}

// harmless options of stats, eventstats and streamstats: the value that means
// the default, or "" for any value.
var statsDefaults = map[string]string{"partitions": "", "current": "t", "window": "0", "global": "t", "allnum": "f"}

func (c *command) stats() ([]plan.Stage, error) {
	if c.name == "stats" {
		if stages, ok := c.latestRow(); ok {
			return stages, nil
		}
	}
	opts, toks := options(c.toks, "partitions", "current", "window", "global", "allnum", "delim", "dedup_splitvals",
		"reset_on_change", "reset_before", "reset_after", "time_window")
	if c.name == "streamstats" {
		for _, name := range resetOptions {
			if _, ok := opts[name]; ok {
				c.keep(plan.NotMapped, "streamstats-"+name)
				return nil, nil
			}
		}
	}
	for name, o := range opts {
		if c.name == "streamstats" && runningOptions[name] {
			continue
		}
		def, ok := statsDefaults[name]
		if !ok || def == "t" && !truthy(o.value) || def == "f" && truthy(o.value) || def == "0" && o.value != "0" {
			return nil, errNotMapped
		}
	}
	out := &plan.Aggregate{Span: c.span}
	switch c.name {
	case "eventstats":
		out.Scope = plan.PerRow
	case "streamstats":
		out.Scope = plan.Running
	}
	i := 0
	for i < len(toks) {
		if toks[i].op(",") {
			i++
			continue
		}
		if toks[i].word("by") {
			keys, err := c.keys(toks[i+1:], nil)
			if err != nil {
				return nil, err
			}
			out.Keys = keys
			break
		}
		agg, next, err := c.r.aggregate(toks, i)
		if err != nil {
			return nil, err
		}
		out.Aggs, i = append(out.Aggs, agg), next
	}
	if len(out.Aggs) == 0 {
		return nil, errSyntax
	}
	if out.Scope == plan.Running && !running(opts, out) {
		return nil, errNotMapped
	}
	return []plan.Stage{out}, nil
}

// chart reads chart and timechart without a split field: with one, the values
// of the field become columns, which the model cannot say.
func (c *command) chart() ([]plan.Stage, error) {
	timed := c.name == "timechart"
	opts, toks := options(c.toks, "span", "limit", "useother", "usenull", "otherstr", "cont", "bins", "minspan", "aligntime", "sep", "format", "agg", "fixedrange", "partial")
	for name := range opts {
		switch name {
		case "span", "limit", "useother", "usenull", "otherstr", "cont": // the series options matter only with a split field
		default:
			return nil, errNotMapped
		}
	}
	var size *plan.Lit
	if o, ok := opts["span"]; ok {
		var valid bool
		if size, valid = binSize(o.value, c.span); !valid {
			return nil, errNotMapped
		}
	}
	out := &plan.Aggregate{Span: c.span}
	i := 0
	for i < len(toks) {
		t := toks[i]
		if t.op(",") {
			i++
			continue
		}
		if t.word("by") || t.word("over") {
			rest := toks[i+1:]
			if timed || len(rest) == 0 {
				return nil, errNotMapped
			}
			// x alone, optionally followed by its span.
			if !isName(rest[0]) || len(rest) != 1 && !(len(rest) == 4 && rest[1].word("span")) {
				return nil, errNotMapped
			}
			if len(rest) == 4 && rest[0].name() != "_time" {
				return nil, errNotMapped
			}
			keys, err := c.keys(rest, size)
			if err != nil {
				return nil, err
			}
			out.Keys = keys
			break
		}
		agg, next, err := c.r.aggregate(toks, i)
		if err != nil {
			return nil, err
		}
		out.Aggs, i = append(out.Aggs, agg), next
	}
	if len(out.Aggs) == 0 {
		return nil, errSyntax
	}
	if timed {
		if size == nil {
			return nil, errNotMapped
		}
		at := plan.Span{Start: c.span.Start, End: c.span.End}
		out.Keys = []plan.Key{{Span: at, Name: "_time", Value: call(plan.FnBin, "span", at, &plan.Field{Span: at, Name: "_time"}, size)}}
		if o, ok := opts["cont"]; !ok || truthy(o.value) {
			c.r.q.Notes = append(c.r.q.Notes, plan.Note{Code: "function-nuance", Span: c.span,
				Message: "timechart also returns the empty time buckets; only buckets with events are read."})
		}
	} else if size != nil && len(out.Keys) == 0 {
		return nil, errNotMapped
	}
	return []plan.Stage{out}, nil
}

// totalField holds the event count top divides by.
const totalField = "_total"

// top reads top and rare as the count of every value, ordered by it.
func (c *command) top() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "limit", "showperc", "showcount", "countfield", "percentfield", "useother", "otherstr")
	if truthy(opts["useother"].value) {
		return nil, errNotMapped
	}
	n := "10"
	if o, ok := opts["limit"]; ok {
		n = o.value
	} else if len(toks) > 0 && toks[0].kind == tWord && intText.MatchString(toks[0].text) {
		n, toks = toks[0].text, toks[1:]
	}
	if !intText.MatchString(n) || strings.HasPrefix(n, "-") {
		return nil, errSyntax
	}
	var by []token
	for i, t := range toks {
		if t.word("by") {
			list, err := names(toks[i+1:])
			if err != nil {
				return nil, err
			}
			by, toks = list, toks[:i]
			break
		}
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	countName, percentName := "count", "percent"
	if o, ok := opts["countfield"]; ok {
		countName = o.value
	}
	if o, ok := opts["percentfield"]; ok {
		percentName = o.value
	}
	key := func(t token) plan.Key { return plan.Key{Span: span(t), Name: t.name()} }
	count := &plan.Aggregate{Span: c.span, Aggs: []plan.Agg{{Span: c.span, Name: countName, Fn: plan.AggCount, Native: c.name}}}
	var groups []plan.Key
	var order []plan.SortKey
	var groupFields []plan.Expr
	for _, t := range by {
		count.Keys = append(count.Keys, key(t))
		groups = append(groups, key(t))
		order = append(order, plan.SortKey{Value: field(t), Nulls: plan.NullsLast})
		groupFields = append(groupFields, field(t))
	}
	for _, t := range list {
		count.Keys = append(count.Keys, key(t))
	}
	stages := []plan.Stage{count}
	countField := &plan.Field{Span: c.span, Name: countName}
	if o, ok := opts["showperc"]; !ok || truthy(o.value) {
		total := &plan.Field{Span: c.span, Name: totalField}
		percent := &plan.Arith{Span: c.span, Op: "/", R: total,
			L: &plan.Arith{Span: c.span, Op: "*", L: &plan.Lit{Span: c.span, Kind: plan.Int, Text: "100"}, R: countField}}
		stages = append(stages,
			&plan.Aggregate{Span: c.span, Scope: plan.PerRow, Keys: groups,
				Aggs: []plan.Agg{{Span: c.span, Name: totalField, Fn: plan.AggSum, Native: c.name, Args: []plan.Expr{countField}}}},
			&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: percentName, Value: percent}}},
			&plan.Project{Span: c.span, Mode: plan.Drop, Cols: []plan.Col{{Span: c.span, Name: totalField}}})
	}
	limited := strings.Trim(n, "0") != ""
	byCount := plan.SortKey{Value: countField, Desc: c.name == "top", Nulls: plan.NullsLast}
	switch {
	case by == nil && limited:
		stages = append(stages, &plan.Top{Span: c.span, N: n, Keys: []plan.SortKey{byCount}})
	default:
		stages = append(stages, &plan.Sort{Span: c.span, Keys: append(order, byCount)})
		if limited {
			stages = append(stages, &plan.Dedup{Span: c.span, N: n, Keys: groupFields})
		}
	}
	if o, ok := opts["showcount"]; ok && !truthy(o.value) {
		stages = append(stages, &plan.Project{Span: c.span, Mode: plan.Drop, Cols: []plan.Col{{Span: c.span, Name: countName}}})
	}
	return stages, nil
}
