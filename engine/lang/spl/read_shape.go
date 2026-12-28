package spl

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func (c *command) table() ([]plan.Stage, error) {
	list, err := names(c.toks)
	if err != nil {
		return nil, err
	}
	return []plan.Stage{&plan.Project{Span: c.span, Mode: plan.Keep, Cols: cols(list)}}, nil
}

func (c *command) fields() ([]plan.Stage, error) {
	toks, mode := c.toks, plan.Keep
	if len(toks) > 0 && toks[0].kind == tWord && (strings.HasPrefix(toks[0].text, "-") || strings.HasPrefix(toks[0].text, "+")) {
		if toks[0].text[0] == '-' {
			mode = plan.Drop
		}
		first := toks[0]
		if len(first.text) == 1 {
			toks = toks[1:]
		} else {
			first.text, first.start = first.text[1:], first.start+1
			toks = append([]token{first}, toks[1:]...)
		}
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	out := &plan.Project{Span: c.span, Mode: mode, Cols: cols(list)}
	// The fields page: internal fields stay unless they are removed by name.
	c.r.internal[out] = mode == plan.Keep
	return []plan.Stage{out}, nil
}

// rename applies its pairs one after the other. Pairs that do not depend on
// each other share a stage.
func (c *command) rename() ([]plan.Stage, error) {
	var toks []token
	for _, t := range c.toks {
		if !t.op(",") {
			toks = append(toks, t)
		}
	}
	if len(toks) == 0 || len(toks)%3 != 0 {
		return nil, errSyntax
	}
	var stages []plan.Stage
	var current *plan.Project
	used := map[string]bool{}
	for i := 0; i < len(toks); i += 3 {
		from, as, to := toks[i], toks[i+1], toks[i+2]
		if !isName(from) || !as.word("as") || !isName(to) {
			return nil, errSyntax
		}
		col := plan.Col{Span: plan.Span{Start: from.start, End: to.end}, Name: to.name(), From: field(from)}
		before, after := strings.Count(from.name(), "*"), strings.Count(to.name(), "*")
		if before != after || before > 1 {
			return nil, errNotMapped
		}
		col.Glob = before == 1
		if current == nil || used[from.name()] || used[to.name()] {
			current = &plan.Project{Span: c.span, Mode: plan.Rename}
			stages = append(stages, current)
			used = map[string]bool{}
		}
		used[from.name()], used[to.name()] = true, true
		current.Cols = append(current.Cols, col)
	}
	return stages, nil
}

// sortLimit is the number of rows sort keeps when no count is written.
const sortLimit = "10000"

func (c *command) sort() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "limit")
	limit := sortLimit
	if o, ok := opts["limit"]; ok {
		limit = o.value
	} else if len(toks) > 0 && toks[0].kind == tWord && intText.MatchString(toks[0].text) && !strings.HasPrefix(toks[0].text, "-") {
		limit, toks = toks[0].text, toks[1:]
	}
	if !intText.MatchString(limit) {
		return nil, errSyntax
	}
	reverse := false
	if n := len(toks); n > 1 && (toks[n-1].word("d") || toks[n-1].word("desc")) && !toks[n-2].op(",") {
		reverse, toks = true, toks[:n-1]
	}
	var keys []plan.SortKey
	desc, signed := false, false
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.op(",") {
			continue
		}
		if t.kind == tWord && (t.text[0] == '-' || t.text[0] == '+') && !signed {
			desc, signed = t.text[0] == '-', true
			if len(t.text) == 1 {
				continue
			}
			t.text, t.start = t.text[1:], t.start+1
		}
		if !isName(t) || t.word("by") {
			return nil, errSyntax
		}
		var value plan.Expr = field(t)
		if i+1 < len(toks) && toks[i+1].op("(") {
			end := closing(toks, i+1)
			if end != i+3 || !isName(toks[i+2]) {
				return nil, errSyntax
			}
			inner := field(toks[i+2])
			switch wrapper := strings.ToLower(t.text); wrapper {
			case "auto":
				value = inner
			case "num", "str", "ip":
				value = call("", t.text, plan.Span{Start: t.start, End: toks[end].end}, inner)
			default:
				// Any other call is the name an aggregation gave its result.
				value = &plan.Field{Span: plan.Span{Start: t.start, End: toks[end].end}, Name: t.text + "(" + inner.Name + ")"}
			}
			i = end
		}
		// SPL puts rows without the key last.
		keys = append(keys, plan.SortKey{Value: value, Desc: desc != reverse, Nulls: plan.NullsLast})
		desc, signed = false, false
	}
	if len(keys) == 0 || signed {
		return nil, errSyntax
	}
	if strings.Trim(limit, "0") != "" {
		return []plan.Stage{&plan.Top{Span: c.span, N: limit, Keys: keys}}, nil
	}
	return []plan.Stage{&plan.Sort{Span: c.span, Keys: keys}}, nil
}

// head reads head and tail.
func (c *command) head() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "limit")
	n := "10"
	switch o, ok := opts["limit"]; {
	case ok && len(toks) == 0:
		n = o.value
	case !ok && len(toks) == 1 && toks[0].kind == tWord:
		n = toks[0].text
	case !ok && len(toks) == 0:
	default:
		return nil, errNotMapped
	}
	if !intText.MatchString(n) || strings.HasPrefix(n, "-") {
		return nil, errNotMapped
	}
	return c.limit(n, c.name == "tail")
}

const (
	unstatedOrder = "The order of the rows before this limit is not stated; the first or last of them are taken as they come."
	reversedOrder = "The carried step reverse reverses the order of the rows before this limit; the first or last of them are taken in that reversed order."
	appendedOrder = "Splunk appends these rows to the results of the search: the rows of the search come first, then the appended ones, each in their own order. The translation does not keep this order, so this step may take other rows."
	unnamedOrder  = "A step before this limit changed the column the rows are ordered by, and rows were left out since; the limit is taken without that order."
	unstatedRead  = "The order of the rows before this step is not stated; it reads them as they come."
	reversedRead  = "The carried step reverse reverses the order of the rows before this step; it reads them in that reversed order."
)

// limit is what head and tail keep, as stages to add. head "returns the first
// N number of specified results in search order", tail the last N "in reverse
// order, starting at the end of the result set".
func (c *command) limit(n string, tail bool) ([]plan.Stage, error) {
	plain := []plan.Stage{&plan.Limit{Span: c.span, N: n, Tail: tail}}
	if strings.Trim(n, "0") == "" {
		return plain, nil
	}
	o := c.order()
	switch {
	case o.state == unstated:
		// Whether a target writes the limit or carries it is not known here:
		// the note is always stated.
		if c.carriedReverse() {
			c.noteOrder(reversedOrder)
		} else {
			c.noteOrder(unstatedOrder)
		}
		return plain, nil
	case o.state == sorted && !tail:
		return plain, nil
	}
	at, o, ok := c.named(o, rowForRow)
	if !ok {
		// A limit without a sort names no column.
		c.r.q.Notes = append(c.r.q.Notes, plan.Note{Code: "assumed-definition", Message: unnamedOrder, Span: c.span})
		return plain, nil
	}
	if tail && o.expanded > 0 {
		// The limit counts from the end of the order as it stands, which the
		// expansion keeps.
		c.p.Stages = slices.Insert(c.p.Stages, at, plan.Stage(plain[0]))
		return nil, nil
	}
	var keys []plan.SortKey
	if o.state == inSearchOrder {
		keys = byTime(c.span, o.time, !tail)
	} else {
		keys = reversed(o.keys)
	}
	c.p.Stages = slices.Insert(c.p.Stages, at, plan.Stage(&plan.Top{Span: c.span, N: n, Keys: keys}))
	return nil, nil
}

// named is the place where a step that reads the order can name it: here, or
// in front of the stages that changed its columns when the step changes places
// with all of them.
func (c *command) named(o rowOrder, passes func([]plan.Stage) bool) (int, rowOrder, bool) {
	if o.lost < 0 {
		return len(c.p.Stages), o, true
	}
	if !passes(c.p.Stages[o.lost:]) {
		return 0, o, false
	}
	return o.lost, orderOf(c.p.Source, c.p.Stages[:o.lost]), true
}

// order is the order of the rows this command reads. A step kept in the text
// of an earlier translation may have changed it in any way. fields keeps the
// time of the events, which the columns kept then name. Search order is stated
// in front of an expansion: behind it the time does not say which item of an
// event comes first.
func (c *command) order() rowOrder {
	from := c.p.Start
	for _, st := range c.p.Stages {
		switch st.(type) {
		case *plan.Sort, *plan.Top:
			from = max(from, st.Pos().End) // the order is set again
		}
	}
	if c.r.carriedWithin(from, c.span.Start) || turnedByTail(c.p.Stages) {
		return rowOrder{state: unstated, lost: -1}
	}
	o := orderOf(c.p.Source, c.p.Stages)
	for o.state == inSearchOrder && o.lost >= 0 {
		x, ok := c.p.Stages[o.lost].(*plan.Project)
		if !ok || x.Mode != plan.Keep || !c.r.internal[x] {
			break
		}
		with := *x
		at := orderOf(c.p.Source, c.p.Stages[:o.lost]).time
		with.Cols = append([]plan.Col{{Span: x.Span, Name: at}}, x.Cols...)
		c.p.Stages[o.lost] = &with
		c.r.internal[&with] = false
		o = orderOf(c.p.Source, c.p.Stages)
	}
	if o.state == inSearchOrder && o.expanded > 0 {
		at := o.expanded - 1
		if o.lost >= 0 {
			at = min(at, o.lost)
		}
		time := orderOf(c.p.Source, c.p.Stages[:at]).time
		c.p.Stages = slices.Insert(c.p.Stages, at, plan.Stage(&plan.Sort{Span: c.span, Keys: byTime(c.span, time, true)}))
		o = orderOf(c.p.Source, c.p.Stages)
	}
	return o
}

// turnedByTail reports a tail that stands as a limit, with no order set since:
// its rows are "returned in reverse order", which no column names.
func turnedByTail(stages []plan.Stage) bool {
	turned := false
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Limit:
			turned = turned || x.Tail
		case *plan.Sort, *plan.Top:
			turned = false
		}
	}
	return turned
}

// carriedReverse reports a step kept as text that reverses the order of the
// rows: the last step that may have changed the order is reverse, which
// "reverses the order of the results".
func (c *command) carriedReverse() bool {
	for i := len(c.p.Stages) - 1; i >= 0; i-- {
		switch st := c.p.Stages[i].(type) {
		case *plan.Sort, *plan.Top:
			return false
		case *plan.Opaque:
			if st.Reason == plan.Comment || st.Reason == plan.DataSource || st.Reason == plan.Metadata {
				continue
			}
			return strings.EqualFold(strings.TrimSpace(st.Text), "reverse")
		}
	}
	return false
}

// stateOrder states, in front of a stage that reads it, the order of the rows:
// that of the search, latest first, where no sort has set one.
func (c *command) stateOrder() bool {
	o := c.order()
	switch o.state {
	case unstated:
		if c.carriedReverse() {
			c.noteOrder(reversedRead)
		} else {
			c.noteOrder(unstatedRead)
		}
	case inSearchOrder:
		at, o, ok := c.named(o, orderKept)
		if !ok {
			return false
		}
		c.p.Stages = slices.Insert(c.p.Stages, at, plan.Stage(&plan.Sort{Span: c.span, Keys: byTime(c.span, o.time, true)}))
	}
	return true
}

// reverse "reverses the order of the results". Behind an expansion that is no
// sort by the reversed keys: it turns the items of one row too.
func (c *command) reverse() ([]plan.Stage, error) {
	if len(c.toks) != 0 || orderOf(c.p.Source, c.p.Stages).expanded > 0 {
		return nil, errNotMapped
	}
	o := c.order()
	if o.state == unstated {
		return nil, errNotMapped
	}
	at, o, ok := c.named(o, rowForRow)
	if !ok {
		return nil, errNotMapped
	}
	var keys []plan.SortKey
	if o.state == inSearchOrder {
		keys = byTime(c.span, o.time, false)
	} else {
		keys = reversed(o.keys)
	}
	c.p.Stages = slices.Insert(c.p.Stages, at, plan.Stage(&plan.Sort{Span: c.span, Keys: keys}))
	return nil, nil
}
func (c *command) dedup() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "keepempty", "keepevents", "consecutive")
	if truthy(opts["keepevents"].value) || truthy(opts["consecutive"].value) {
		return nil, errNotMapped
	}
	out := &plan.Dedup{Span: c.span, KeepMissing: truthy(opts["keepempty"].value)}
	if len(toks) > 0 && toks[0].kind == tWord && intText.MatchString(toks[0].text) {
		out.N, toks = toks[0].text, toks[1:]
	}
	// sortby orders all the rows before the first of each value is taken.
	var order []plan.Stage
	for i, t := range toks {
		if t.word("sortby") {
			by := *c
			by.name, by.toks = "sort", append([]token{{kind: tWord, text: "0", start: t.start, end: t.end}}, toks[i+1:]...)
			sorted, err := by.sort()
			if err != nil {
				return nil, errNotMapped
			}
			order, toks = sorted, toks[:i]
			break
		}
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	for _, t := range namedOnce(list) {
		if strings.Contains(t.name(), "*") {
			return nil, errNotMapped
		}
		out.Keys = append(out.Keys, field(t))
	}
	return append(order, out), nil
}

var namedGroup = regexp.MustCompile(`\(\?P?<([A-Za-z_][A-Za-z0-9_]*)>`)

func (c *command) rex() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "field", "max_match", "mode", "offset_field")
	if m, ok := opts["mode"]; ok {
		if !strings.EqualFold(m.value, "sed") || len(opts) > 2 || len(toks) != 1 || toks[0].kind != tString {
			return nil, errNotMapped
		}
		return c.substitute(opts["field"].value, evalString(toks[0].inner()))
	}
	if _, ok := opts["offset_field"]; ok {
		return nil, errNotMapped
	}
	every := false
	if m, ok := opts["max_match"]; ok && m.value != "1" {
		if m.value != "0" {
			return nil, errNotMapped
		}
		every = true
	}
	if len(toks) != 1 || toks[0].kind != tString {
		return nil, errSyntax
	}
	from := "_raw"
	if f, ok := opts["field"]; ok {
		from = f.value
	}
	out := &plan.Extract{Span: c.span, From: event(from, c.span), Regex: evalString(toks[0].inner())}
	for _, m := range namedGroup.FindAllStringSubmatch(out.Regex, -1) {
		out.Names = append(out.Names, m[1])
	}
	if out.Names == nil {
		return nil, errNotMapped
	}
	if every {
		return c.everyMatch(out)
	}
	return []plan.Stage{out}, nil
}

func (c *command) regex() ([]plan.Stage, error) {
	subject, op, value := "_raw", "=", token{}
	switch {
	case len(c.toks) == 1:
		value = c.toks[0]
	case len(c.toks) == 3 && isName(c.toks[0]) && (c.toks[1].op("=") || c.toks[1].op("!=")):
		subject, op, value = c.toks[0].name(), c.toks[1].text, c.toks[2]
	default:
		return nil, errSyntax
	}
	if value.kind != tString {
		return nil, errSyntax
	}
	var cond plan.Expr = &plan.Match{Span: c.span, Kind: plan.Regex, X: event(subject, c.span),
		Pattern: &plan.Lit{Span: span(value), Kind: plan.String, Text: evalString(value.inner())}, Flavor: plan.SPL}
	if op == "!=" {
		// Events that lack the field do not match and are retained.
		cond = &plan.Not{Span: c.span, X: cond}
	}
	return []plan.Stage{&plan.Filter{Span: c.span, Cond: cond}}, nil
}

func (c *command) bin() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "span", "bins", "minspan", "aligntime", "start", "end")
	o, ok := opts["span"]
	if !ok {
		// bins=<int> "Sets the maximum number of bins to discretize into."
		if b, ok := opts["bins"]; ok && len(opts) == 1 && len(toks) == 1 && isName(toks[0]) && !strings.Contains(toks[0].name(), "*") {
			if !intText.MatchString(b.value) || strings.HasPrefix(b.value, "-") {
				return nil, errSyntax
			}
			return []plan.Stage{&plan.Bucket{Span: c.span, Field: toks[0].name(), Bins: b.value}}, nil
		}
		return nil, errNotMapped
	}
	if len(opts) != 1 {
		return nil, errNotMapped
	}
	size, ok := binSize(o.value, span(c.toks[0]))
	if !ok {
		return nil, errNotMapped
	}
	var subject, name token
	switch {
	case len(toks) == 1 && isName(toks[0]):
		subject, name = toks[0], toks[0]
	case len(toks) == 3 && isName(toks[0]) && toks[1].word("as") && isName(toks[2]):
		subject, name = toks[0], toks[2]
	default:
		return nil, errSyntax
	}
	value := call(plan.FnBin, c.name, c.span, field(subject), size)
	return []plan.Stage{&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: name.name(), Value: value}}}}, nil
}

var spanText = regexp.MustCompile(`^([0-9]+)([a-z]*)$`)

// binSize reads a span: a number, or a number with a time unit.
func binSize(s string, at plan.Span) (*plan.Lit, bool) {
	m := spanText.FindStringSubmatch(s)
	switch {
	case m == nil:
		return nil, false
	case m[2] == "":
		return &plan.Lit{Span: at, Kind: plan.Int, Text: s}, true
	case m[2] == "ms":
		return duration(s, at), true
	case timeUnits[m[2]] != "":
		return duration(m[1]+timeUnits[m[2]], at), true
	}
	return nil, false
}

func (c *command) mvexpand() ([]plan.Stage, error) {
	if len(c.toks) != 1 || !isName(c.toks[0]) {
		return nil, errNotMapped
	}
	return []plan.Stage{&plan.Expand{Span: c.span, Field: c.toks[0].name()}}, nil
}

const (
	nativeFillnull       = "fillnull"
	nativeTstatsFillnull = "fillnull_value"
)

func (c *command) fillnull() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "value")
	fill := &plan.Lit{Span: c.span, Kind: plan.Int, Text: "0"}
	if o, ok := opts["value"]; ok {
		fill = literal(o.value, o.quoted, c.span)
	}
	if len(toks) == 0 {
		// "If you do not specify a field list, the value is applied to all fields."
		return []plan.Stage{&plan.FillNull{Span: c.span, Value: fill}}, nil
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	out := &plan.Extend{Span: c.span}
	for _, t := range namedOnce(list) {
		if strings.Contains(t.name(), "*") {
			return nil, errNotMapped
		}
		out.Sets = append(out.Sets, coalesce(t.name(), fill, nativeFillnull, span(t)))
	}
	return []plan.Stage{out}, nil
}

// coalesce builds a null-fill assignment and retains its source construct.
func coalesce(name string, fill plan.Expr, native string, at plan.Span) plan.Assign {
	return plan.Assign{Span: at, Name: name, Value: call(plan.FnCoalesce, native, at, &plan.Field{Span: at, Name: name}, fill)}
}

// convertTime is the format of convert when none is written.
const convertTime = "%m/%d/%Y %H:%M:%S"

func (c *command) convert() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "timeformat")
	format := convertTime
	if o, ok := opts["timeformat"]; ok {
		format = o.value
	}
	out := &plan.Extend{Span: c.span}
	written := map[string]bool{}
	for i := 0; i < len(toks); i++ {
		if toks[i].op(",") {
			continue
		}
		if toks[i].kind != tWord || i+3 >= len(toks) || !toks[i+1].op("(") || !isName(toks[i+2]) || !toks[i+3].op(")") {
			return nil, errNotMapped
		}
		fn, subject := toks[i].text, toks[i+2]
		at := plan.Span{Start: toks[i].start, End: toks[i+3].end}
		name := subject.name()
		i += 3
		if i+2 < len(toks) && toks[i+1].word("as") && isName(toks[i+2]) {
			name, at.End = toks[i+2].name(), toks[i+2].end
			i += 2
		}
		if strings.Contains(subject.name(), "*") {
			return nil, errNotMapped
		}
		var value plan.Expr
		form := &plan.Lit{Span: at, Kind: plan.String, Text: format}
		switch strings.ToLower(fn) {
		case "ctime":
			value = call(plan.FnFormatTime, fn, at, field(subject), form)
		case "mktime":
			value = call(plan.FnParseTime, fn, at, field(subject), form)
		case "num", "auto", "memk", "rmunit", "rmcomma", "dur2sec", "mstime", "none":
			value = call("", fn, at, field(subject))
		default:
			return nil, errNotMapped
		}
		// A later conversion that reads an earlier result sees the new value.
		out.Sequential = out.Sequential || written[subject.name()]
		written[name] = true
		out.Sets = append(out.Sets, plan.Assign{Span: at, Name: name, Value: value})
	}
	if out.Sets == nil {
		return nil, errSyntax
	}
	return []plan.Stage{out}, nil
}

// indexStep is the {n} or {@name} of a path that takes an element of an array
// or an XML attribute.
var indexStep = regexp.MustCompile(`\{([0-9]+|@[^{}]+)\}`)

func (c *command) spath() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "input", "output", "path")
	path := opts["path"].value
	if len(toks) == 1 && isName(toks[0]) && path == "" {
		path, toks = toks[0].name(), nil
	}
	if len(toks) != 0 {
		return nil, errNotMapped
	}
	input, output := "_raw", path
	if o, ok := opts["input"]; ok {
		input = o.value
	}
	if o, ok := opts["output"]; ok {
		output = o.value
	}
	if path == "" && output == "" {
		// Auto-extract mode reads every key of the object as a column: "If you
		// don't specify a path, the command runs in auto-extract mode and finds
		// and extracts all the fields from the first 5,000 characters in the
		// input field" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/spath).
		return []plan.Stage{&plan.BagUnpack{Span: c.span, Column: input}}, nil
	}
	// a{} is every item of the array a, which is the array as a multivalue.
	if list, all := strings.CutSuffix(path, "{}"); all && !strings.Contains(list, "{") {
		path = list
	}
	value, ok := jsonMembers(call(plan.FnParseJSON, "spath", c.span, &plan.Field{Span: c.span, Name: input}), path, c.span)
	if !ok {
		return nil, errNotMapped
	}
	c.r.assume(c.span, "spath reads JSON or XML; it is read as JSON.")
	return []plan.Stage{&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: output, Value: value}}}}, nil
}

// iplocation reads the command as the fields it adds, each a member of the
// place an address is in.
func (c *command) iplocation() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "prefix", "allfields", "lang")
	if _, other := opts["lang"]; other || strings.EqualFold(opts["allfields"].value, "true") || len(toks) != 1 || !isName(toks[0]) || strings.Contains(toks[0].name(), "*") {
		return nil, errNotMapped
	}
	place := &plan.Call{Span: c.span, Native: geoFunction, Lang: plan.KQL, Args: []plan.Expr{field(toks[0])}}
	out := &plan.Extend{Span: c.span}
	for _, m := range geoMembers {
		out.Sets = append(out.Sets, plan.Assign{Span: c.span, Name: opts["prefix"].value + m.field,
			Value: &plan.Index{Span: c.span, X: place, Key: &plan.Lit{Span: c.span, Kind: plan.String, Text: m.member}}})
	}
	c.r.assume(c.span, "iplocation is read as a look-up of the address; another database may answer differently.")
	return []plan.Stage{out}, nil
}

// sedReplace is a substitution of every match by a text that refers to nothing.
var sedReplace = regexp.MustCompile(`^s/((?:\\.|[^/\\])+)/([^/\\&$]*)/g$`)

// substitute reads rex in sed mode.
func (c *command) substitute(name, expression string) ([]plan.Stage, error) {
	m := sedReplace.FindStringSubmatch(expression)
	if m == nil {
		return nil, errNotMapped
	}
	if name == "" {
		return nil, errNotMapped
	}
	value := call(plan.FnReplaceRe, "rex", c.span, &plan.Field{Span: c.span, Name: name},
		&plan.Lit{Span: c.span, Kind: plan.String, Text: strings.ReplaceAll(m[1], `\/`, "/")}, &plan.Lit{Span: c.span, Kind: plan.String, Text: m[2]})
	return []plan.Stage{&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: name, Value: value}}}}, nil
}

// makemv reads the splitting of a field at a delimiter or with a regular
// expression tokenizer: "Converts a single valued field into a multivalue field
// by splitting the values on a string delimiter or by using a regular
// expression" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/makemv).
func (c *command) makemv() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "delim", "tokenizer", "allowempty", "setsv")
	if len(toks) != 1 || !isName(toks[0]) || strings.Contains(toks[0].name(), "*") {
		return nil, errNotMapped
	}
	name := toks[0].name()
	if tok, ok := opts["tokenizer"]; ok && len(opts) == 1 {
		return []plan.Stage{&plan.Makemv{Span: c.span, Field: name, Tokenizer: tok.value}}, nil
	}
	delim, ok := opts["delim"]
	if !ok || len(opts) != 1 {
		return nil, errNotMapped
	}
	value := call(plan.FnSplit, "makemv", c.span, &plan.Field{Span: c.span, Name: name}, &plan.Lit{Span: c.span, Kind: plan.String, Text: evalString(delim.value)})
	c.r.q.Notes = append(c.r.q.Notes, plan.Notef(c.span, "function-nuance", "makemv drops the empty values a split keeps."))
	return []plan.Stage{&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: name, Value: value}}}}, nil
}

// returned reads return with a count and field names: the first results,
// those fields.
func (c *command) returned() ([]plan.Stage, error) {
	toks, n := c.toks, "1"
	if len(toks) > 0 && toks[0].kind == tWord && intText.MatchString(toks[0].text) {
		n, toks = toks[0].text, toks[1:]
	}
	if len(toks) != 1 || !isName(toks[0]) || strings.HasPrefix(toks[0].name(), "$") || strings.Contains(toks[0].name(), "*") {
		return nil, errNotMapped
	}
	// return takes the first results as head does.
	stages, err := c.limit(n, false)
	if err != nil {
		return nil, err
	}
	return append(stages, &plan.Project{Span: c.span, Mode: plan.Keep, Cols: cols(toks)}), nil
}

// everyMatch reads rex that keeps all matches of one group as the list they
// are.
func (c *command) everyMatch(x *plan.Extract) ([]plan.Stage, error) {
	groups := captureGroups(x.Regex)
	if len(x.Names) != 1 || groups < 1 {
		return nil, errNotMapped
	}
	pattern := &plan.Lit{Span: c.span, Kind: plan.String, Text: namedGroup.ReplaceAllString(x.Regex, "(")}
	args := []plan.Expr{pattern, x.From}
	if groups > 1 {
		// The one named group of several is selected by its number.
		at := namedGroup.FindStringIndex(x.Regex)
		if at == nil {
			return nil, errNotMapped
		}
		number := captureGroups(x.Regex[:at[0]]) + 1
		list := &plan.Call{Span: c.span, Fn: plan.FnArray, Args: []plan.Expr{&plan.Lit{Span: c.span, Kind: plan.Int, Text: strconv.Itoa(number)}}}
		args = []plan.Expr{pattern, list, x.From}
	}
	value := &plan.Call{Span: c.span, Native: "extract_all", Lang: plan.KQL, Args: args}
	return []plan.Stage{&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: x.Names[0], Value: value}}}}, nil
}

// captureGroups counts the groups of an expression that capture.
func captureGroups(expression string) int {
	n, class := 0, false
	for i := 0; i < len(expression); i++ {
		switch c := expression[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '(':
			rest := expression[i+1:]
			if !strings.HasPrefix(rest, "?") || namedStart.MatchString(rest) {
				n++
			}
		}
	}
	return n
}

var namedStart = regexp.MustCompile(`^\?P?<[A-Za-z_]`)

// knownColumns are the fields a row has after the stages, when the stages say
// all of them.
func knownColumns(stages []plan.Stage) ([]string, bool) {
	var cols []string
	known := false
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				cols, known = nil, true
				for _, k := range x.Keys {
					cols = append(cols, k.Name)
				}
			}
			for _, a := range x.Aggs {
				cols = append(cols, a.Name)
			}
		case *plan.Extend:
			for _, set := range x.Sets {
				if !slices.Contains(cols, set.Name) {
					cols = append(cols, set.Name)
				}
			}
		case *plan.Project:
			switch x.Mode {
			case plan.Keep:
				cols, known = nil, true
				for _, c := range x.Cols {
					known = known && !c.Glob
					cols = append(cols, c.Name)
				}
			case plan.Drop:
				cols = slices.DeleteFunc(slices.Clone(cols), func(name string) bool {
					return slices.ContainsFunc(x.Cols, func(c plan.Col) bool {
						ok, _ := path.Match(spelledName(c.Name), spelledName(name))
						return ok
					})
				})
			case plan.Rename:
				for _, c := range x.Cols {
					from, ok := c.From.(*plan.Field)
					if !ok || c.Glob {
						return nil, false
					}
					if at := slices.Index(cols, from.Name); at >= 0 {
						cols = slices.Clone(cols)
						cols[at] = c.Name
					}
				}
			}
		case *plan.Filter, *plan.Sort, *plan.Limit, *plan.Top, *plan.Dedup:
		default:
			return nil, false
		}
	}
	if slices.ContainsFunc(cols, func(name string) bool { return strings.Contains(name, "*") }) {
		return nil, false
	}
	return cols, known
}

// namedRenames writes out a wildcard rename of columns that are all known.
func namedRenames(stages []plan.Stage) {
	for i, st := range stages {
		x, ok := st.(*plan.Project)
		if !ok || x.Mode != plan.Rename || !slices.ContainsFunc(x.Cols, func(c plan.Col) bool { return c.Glob }) {
			continue
		}
		cols, known := knownColumns(stages[:i])
		if !known {
			continue
		}
		var out []plan.Col
		for _, c := range x.Cols {
			if !c.Glob {
				out = append(out, c)
				continue
			}
			from := c.From.(*plan.Field)
			head, tail, _ := strings.Cut(from.Name, "*")
			toHead, toTail, _ := strings.Cut(c.Name, "*")
			for _, name := range cols {
				if len(name) >= len(head)+len(tail) && strings.HasPrefix(name, head) && strings.HasSuffix(name, tail) {
					to := toHead + name[len(head):len(name)-len(tail)] + toTail
					if to != name {
						out = append(out, plan.Col{Span: c.Span, Name: to, From: &plan.Field{Span: from.Span, Name: name}})
					}
				}
			}
		}
		if len(out) > 0 {
			stages[i] = &plan.Project{Span: x.Span, Mode: plan.Rename, Cols: out}
		}
	}
}

// noteOrder says what a step that reads the order makes of rows the plan has
// no name for the order of: message, or what Splunk says of appended rows.
func (c *command) noteOrder(message string) {
	code := "assumed-definition"
	if c.r.behindAppend(c.p.Stages) {
		code, message = plan.NoteRowOrder, appendedOrder
	}
	c.r.q.Notes = append(c.r.q.Notes, plan.Note{Code: code, Message: message, Span: c.span})
}

// behindAppend reports rows whose order is that of the appending: no later
// step has made other rows of them.
func (r *reader) behindAppend(stages []plan.Stage) bool {
	for i := len(stages) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *plan.Union:
			return r.appended[x]
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				return false
			}
		case *plan.Filter, *plan.Extend, *plan.Extract, *plan.Lookup, *plan.Expand, *plan.Limit, *plan.Dedup, *plan.Project:
		default:
			return false
		}
	}
	return false
}

// firstMatch states the order of the side of a join that takes the first row
// that matches: "only the first row of the subsearch that matches a row of the
// main search is returned".
func (c *command) firstMatch(right *plan.Pipeline) {
	side := &command{r: c.r, p: right, name: c.name, span: plan.Span{Start: right.Span.End, End: c.span.End}}
	if !side.stateOrder() {
		side.noteOrder(unstatedRead)
	}
}

// anyRowAlike reports a side of a join for which no order says which row a key
// takes: it has one row per key, or all of its rows of one key are the same, the
// keys and fixed values.
func (r *reader) anyRowAlike(join *plan.Join) bool {
	fixed := map[string]bool{}
	hidden := hiddenFields(join.Right.Source)
	// single are the columns that tell every row from every other, and list is
	// where the stages last name all the columns; -1 where none does.
	var single []string
	one, list := false, -1
	from := join.Right.Start
	stages := join.Right.Stages
	for i, st := range stages {
		// A step kept in the text of an earlier translation is not among the
		// stages yet, and may have written any column.
		if r.carriedWithin(from, st.Pos().Start) {
			clear(fixed)
			hidden, one, list = hiddenFields(nil), false, -1
		}
		from = st.Pos().Start
		fixedAfter(fixed, st)
		hidden = r.hiddenAfter(hidden, st)
		single, one = singleAfter(single, one, st)
		switch x := st.(type) {
		case *plan.Project:
			if x.Mode == plan.Keep {
				list = i
			}
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				list = i
			}
		}
	}
	isKey := func(name string) bool {
		return slices.ContainsFunc(join.Keys, func(k plan.JoinKey) bool { return k.Right == name })
	}
	if one && !slices.ContainsFunc(single, func(name string) bool { return !isKey(name) }) {
		return true
	}
	if list < 0 || len(hidden) > 0 {
		return false
	}
	columns, known := knownColumns(stages[list:])
	// The rows that match share their key, however it was computed.
	return known && !slices.ContainsFunc(columns, func(name string) bool { return !fixed[name] && !isKey(name) })
}

// hiddenFields are the internal fields the rows of a source have: "By default,
// the internal fields _raw and _time are included in output". Those of a lookup
// file have none.
func hiddenFields(source *plan.Source) []string {
	if source != nil && source.Origin != nil && source.Origin.Lang == plan.SPL && lookupFile.MatchString(source.Origin.Text) {
		return nil
	}
	return []string{timeField, rawField}
}

// hiddenAfter follows the fields that a list of columns does not name, the
// internal ones and those renamed from them, through a stage.
func (r *reader) hiddenAfter(hidden []string, st plan.Stage) []string {
	switch x := st.(type) {
	case *plan.Filter, *plan.Sort, *plan.Top, *plan.Limit, *plan.Dedup:
		return hidden
	case *plan.Aggregate:
		if x.Scope == plan.PerGroup {
			return nil
		}
		return hidden
	case *plan.Extend, *plan.Extract, *plan.Lookup, *plan.Expand:
		out := slices.Clone(hidden)
		names, _ := plan.Defines(st)
		for _, name := range names {
			if name = spelledName(name); internalName(name) && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
		return out
	case *plan.Project:
		_, fields := r.internal[x]
		switch {
		case x.Mode == plan.Keep && !fields:
			return nil
		case x.Mode == plan.Keep:
			return slices.DeleteFunc(slices.Clone(hidden), func(name string) bool { return !internalName(name) })
		case x.Mode == plan.Rename:
			out := slices.Clone(hidden)
			for _, c := range x.Cols {
				if from, ok := c.From.(*plan.Field); ok {
					if at := slices.Index(out, spelledName(from.Name)); at >= 0 {
						out[at] = spelledName(c.Name)
					}
				}
			}
			return out
		case x.Mode == plan.Drop:
			return slices.DeleteFunc(slices.Clone(hidden), func(name string) bool {
				return slices.ContainsFunc(x.Cols, func(c plan.Col) bool {
					ok, _ := path.Match(spelledName(c.Name), name)
					return ok
				})
			})
		}
		return hidden
	}
	return hiddenFields(nil)
}

// internalName reports a name with "the leading underscore [that] is reserved
// for names of internal fields".
func internalName(name string) bool { return strings.HasPrefix(name, "_") }

// singleAfter follows the columns that tell every row from every other through
// a stage: those a grouping is by. ok is false where there are none.
func singleAfter(single []string, ok bool, st plan.Stage) ([]string, bool) {
	switch x := st.(type) {
	case *plan.Filter, *plan.Sort, *plan.Top, *plan.Limit, *plan.Dedup:
		return single, ok
	case *plan.Aggregate:
		if x.Scope != plan.PerGroup {
			break
		}
		single = nil
		for _, k := range x.Keys {
			single = append(single, k.Name)
		}
		return single, true
	case *plan.Project:
		switch {
		case x.Mode == plan.Keep || x.Mode == plan.Drop:
			// A column left out still told the rows apart: it is no key of
			// the join.
			return single, ok
		case x.Mode == plan.Rename:
			moved := slices.Clone(single)
			for _, c := range x.Cols {
				from, field := c.From.(*plan.Field)
				if !field || c.Glob || slices.Contains(single, c.Name) {
					return nil, false
				}
				if at := slices.Index(single, from.Name); at >= 0 {
					moved[at] = c.Name
				}
			}
			return moved, ok
		}
	case *plan.Extend, *plan.Extract, *plan.Lookup:
	default:
		return nil, false
	}
	names, all := plan.Defines(st)
	if agg, is := st.(*plan.Aggregate); is {
		all = false
		for _, a := range agg.Aggs {
			names = append(names, a.Name)
		}
	}
	if all || slices.ContainsFunc(names, func(name string) bool { return slices.Contains(single, name) }) {
		return nil, false
	}
	return single, ok
}

// fixedAfter follows the columns that hold one value in every row through a
// stage: a column that the stage may write is no longer one of them.
func fixedAfter(fixed map[string]bool, st plan.Stage) {
	switch x := st.(type) {
	case *plan.Filter, *plan.Sort, *plan.Top, *plan.Limit, *plan.Dedup:
	case *plan.Extend:
		for _, set := range x.Sets {
			_, fixed[set.Name] = set.Value.(*plan.Lit)
		}
	case *plan.Aggregate:
		if x.Scope == plan.PerGroup {
			// Only the columns grouped by keep their values.
			maps.DeleteFunc(fixed, func(name string, _ bool) bool {
				return !slices.ContainsFunc(x.Keys, func(k plan.Key) bool { return k.Name == name && k.Value == nil })
			})
		}
		for _, agg := range x.Aggs {
			delete(fixed, agg.Name)
		}
	default:
		// A list of columns writes none of them.
		if p, ok := st.(*plan.Project); ok && p.Mode != plan.Rename && !slices.ContainsFunc(p.Cols, func(c plan.Col) bool { return c.From != nil }) {
			return
		}
		names, all := plan.Defines(st)
		if all {
			clear(fixed)
		}
		for _, name := range names {
			delete(fixed, name)
		}
	}
}

// carriedWithin reports a step kept in the text of an earlier translation
// between two offsets.
func (r *reader) carriedWithin(from, to int) bool {
	return slices.ContainsFunc(r.carriers, func(o *plan.Opaque) bool { return o.Start >= from && o.Start < to })
}
