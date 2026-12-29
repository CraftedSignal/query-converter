package spl

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// term is a piece of a search: how it binds decides the parentheses.
type term struct {
	text string
	or   bool
	and  bool
}

func atom(text string) term { return term{text: text} }

// fromWhere reports whether kept text was read inside a where command, whose
// syntax a search does not take.
func (p *printer) fromWhere(span plan.Span) bool {
	text := p.w.Query().Text
	if span.Start > len(text) {
		return false
	}
	before := text[:span.Start]
	return strings.HasPrefix(strings.TrimSpace(before[strings.LastIndexByte(before, '|')+1:]), "where")
}

// searchField writes a field name of a search test.
func searchField(e plan.Expr) (string, bool) {
	f, ok := e.(*plan.Field)
	// The event time is _time, which a search tests in a time modifier.
	if !ok || colName(f.Name) == plan.TimeName {
		return "", false
	}
	switch f.Name {
	case "earliest", "latest", "starttime", "endtime", "_index_earliest", "_index_latest",
		"daysago", "hoursago", "minutesago", "startdaysago", "enddaysago":
		return "", false // a search reads these as time modifiers
	}
	if bareSearch.MatchString(f.Name) && !keywords[f.Name] && f.Name != "TERM" && f.Name != "CASE" {
		return f.Name, true
	}
	return quote(f.Name), true
}

// cidrText reports a string that a search reads as a network.
func cidrText(s string) bool {
	_, err := netip.ParsePrefix(s)
	return err == nil
}

// searchLiteral writes the value of field=value for a test that ignores case,
// or a number.
func searchLiteral(l *plan.Lit, ci bool) (string, bool) {
	if text, ok := numberText(l); ok {
		return text, true
	}
	switch {
	case l.Kind == plan.String && ci && !cidrText(l.Text):
		return `"` + wildcard.Replace(l.Text) + `"`, true
	}
	return "", false
}

// search writes e in search syntax. ok is false when a search cannot say it
// with the same truth table.
func (p *printer) search(e plan.Expr) (term, bool) {
	switch x := e.(type) {
	case *plan.And:
		parts, ok := p.searchAll(x.Items, true)
		return term{text: strings.Join(parts, " "), and: true}, ok
	case *plan.Or:
		// A time modifier under OR is a time range on every side or none.
		if slices.ContainsFunc(x.Items, timed) && slices.ContainsFunc(x.Items, func(item plan.Expr) bool { return !timed(item) }) {
			return term{}, false
		}
		parts, ok := p.searchAll(x.Items, false)
		return term{text: strings.Join(parts, " OR "), or: true}, ok
	case *plan.Not:
		if timed(x) {
			return term{}, false
		}
		return p.searchNot(x)
	case *plan.IsNull:
		f, ok := searchField(x.X)
		return atom("NOT " + f + "=*"), ok
	case *plan.IsEmpty:
		f, ok := searchField(x.X)
		return term{text: "NOT " + f + `=* OR ` + f + `=""`, or: true}, ok
	case *plan.Cmp:
		return p.searchCmp(x)
	case *plan.Match:
		return p.searchMatch(x)
	case *plan.In:
		return p.searchIn(x)
	case *plan.InQuery:
		return p.subquery(x)
	case *plan.Lit:
		return atom("*"), x.Kind == plan.Bool && x.Text == "true"
	case *plan.OpaqueExpr:
		return atom(x.Text), x.Lang == plan.SPL && !p.fromWhere(x.Span)
	}
	return term{}, false
}

// timed reports a comparison of the event time, which a search writes as a
// time modifier.
func timed(e plan.Expr) bool {
	return has(e, func(e plan.Expr) bool {
		c, ok := e.(*plan.Cmp)
		if !ok {
			return false
		}
		_, at := c.L.(*plan.EventTime)
		return at
	})
}

func (p *printer) searchAll(items []plan.Expr, inAnd bool) ([]string, bool) {
	out := make([]string, len(items))
	for i, item := range items {
		t, ok := p.search(item)
		if !ok {
			return nil, false
		}
		if inAnd && t.or || !inAnd && t.and {
			t.text = "(" + t.text + ")"
		}
		out[i] = t.text
	}
	return out, true
}

func (p *printer) searchNot(n *plan.Not) (term, bool) {
	switch x := n.X.(type) {
	case *plan.IsNull:
		f, ok := searchField(x.X)
		return atom(f + "=*"), ok
	case *plan.IsEmpty:
		f, ok := searchField(x.X)
		return atom(f + `!=""`), ok
	}
	if !n.Strict {
		t, ok := p.search(n.X)
		if t.or || t.and {
			t.text = "(" + t.text + ")"
		}
		return atom("NOT " + t.text), ok
	}
	// The strict negation is !=, which only a single comparison has.
	switch x := n.X.(type) {
	case *plan.Cmp:
		if x.Op != plan.Eq {
			return term{}, false
		}
	case *plan.Match:
		if _, anyField := x.X.(*plan.AnyField); anyField {
			return term{}, false
		}
	case *plan.InQuery:
		f, ok := searchField(x.X)
		t, sub := p.subquery(x)
		return term{text: f + "=* NOT " + t.text, and: true}, ok && sub
	default:
		return term{}, false
	}
	t, ok := p.search(n.X)
	if !ok {
		return term{}, false
	}
	f, _, found := cutTest(t.text)
	return atom(f + "!" + strings.TrimPrefix(t.text, f)), found
}

// cutTest splits field=value written by search.
func cutTest(s string) (field, value string, ok bool) {
	at := 0
	if strings.HasPrefix(s, `"`) {
		at = stringEnd(s, 0)
		if at < 0 {
			return "", "", false
		}
	}
	i := strings.IndexByte(s[at:], '=')
	if i < 0 {
		return "", "", false
	}
	return s[:at+i], s[at+i+1:], true
}

var orderSigns = map[plan.CmpOp]string{plan.Lt: "<", plan.Le: "<=", plan.Gt: ">", plan.Ge: ">="}

func (p *printer) searchCmp(x *plan.Cmp) (term, bool) {
	if _, ok := x.L.(*plan.EventTime); ok {
		return p.window(x)
	}
	f, ok := searchField(x.L)
	l, lit := x.R.(*plan.Lit)
	if !ok || !lit {
		return term{}, false
	}
	if n, span := seconds(l); span {
		l = &plan.Lit{Span: l.Span, Kind: plan.Int, Text: strconv.Itoa(n)}
	}
	if x.Op == plan.Eq {
		v, ok := searchLiteral(l, x.CI)
		return atom(f + "=" + v), ok
	}
	v := l.Text
	switch {
	case number(l):
		if text, ok := numberText(l); ok {
			v = text
		}
	case l.Kind == plan.String && !x.CI && !strings.Contains(l.Text, "*"):
		v = `"` + wildcard.Replace(l.Text) + `"`
	default:
		return term{}, false
	}
	return atom(f + orderSigns[x.Op] + v), true
}

func (p *printer) searchMatch(m *plan.Match) (term, bool) {
	if _, anyField := m.X.(*plan.AnyField); anyField {
		return freeText(m)
	}
	f, ok := searchField(m.X)
	if !ok {
		return term{}, false
	}
	if m.Kind == plan.CIDR {
		l, ok := m.Pattern.(*plan.Lit)
		if !ok || !cidrText(l.Text) {
			return term{}, false
		}
		return atom(f + "=" + quote(l.Text)), true
	}
	toks, ok := tokens(m)
	if !ok || !m.CI {
		return term{}, false
	}
	v, ok := searchValue(toks)
	if v == "*" {
		return atom(f + "=*"), ok
	}
	return atom(f + `="` + v + `"`), ok
}

// freeText writes a test of the whole event.
func freeText(m *plan.Match) (term, bool) {
	l, ok := m.Pattern.(*plan.Lit)
	if m.Kind != plan.Glob && (!ok || l.Kind != plan.String) {
		return term{}, false
	}
	text := ""
	if m.Kind != plan.Glob {
		text = wildcard.Replace(l.Text)
	}
	switch m.Kind {
	case plan.Term:
	case plan.TermPrefix:
		text += "*"
	case plan.TermSuffix:
		text = "*" + text
	case plan.Contains:
		text = "*" + text + "*"
	default:
		return term{}, false
	}
	if !bareTerm.MatchString(text) || keywords[text] {
		text = `"` + text + `"`
	}
	if !m.CI {
		if m.Kind != plan.Term {
			return term{}, false
		}
		text = "CASE(" + text + ")"
	}
	return atom(text), true
}

// searchList writes the values of IN.
func searchList(x *plan.In) (string, bool) {
	out := make([]string, len(x.Items))
	for i, item := range x.Items {
		l, ok := item.(*plan.Lit)
		if !ok {
			return "", false
		}
		if out[i], ok = searchLiteral(l, x.CI); !ok {
			return "", false
		}
	}
	return "(" + strings.Join(out, ", ") + ")", len(out) > 0
}

func (p *printer) searchIn(x *plan.In) (term, bool) {
	f, ok := searchField(x.X)
	list, values := searchList(x)
	return atom(f + " IN " + list), ok && values
}

// subquery writes a subsearch whose one column carries the name of the
// tested field. A test other than equality makes the column the pattern.
func (p *printer) subquery(x *plan.InQuery) (term, bool) {
	name, ok := fieldName(x.X)
	if !ok || x.Sub == nil {
		return term{}, false
	}
	found, ok := outputColumn(x.Sub)
	if !ok {
		return term{}, false
	}
	inner := x.Sub
	if x.Kind != "" {
		inner = without(inner, found)
	}
	text, no := p.pipeline(inner)
	if no != nil {
		// Why the sub-query cannot be written says more than that it cannot.
		p.inside = no
		return term{}, false
	}
	switch x.Kind {
	case "":
		if found != name {
			text += " | rename " + column(found) + " AS " + column(name)
		}
	default:
		pattern, ok := wildcarded(x.Kind, reference(found))
		if !ok {
			return term{}, false
		}
		text += " | eval " + reference(name) + "=" + pattern + " | table " + column(name)
		if x.Kind == plan.Term {
			p.note(x.Span, "term-match", "A wildcard also matches inside a longer word.")
		}
	}
	if !x.CI {
		p.note(x.Span, "case-sensitivity", "A subsearch compares ignoring case.")
	}
	if p.foreign() {
		p.note(x.Span, "result-limit", "A subsearch returns at most 10,000 results.")
	}
	return atom("[" + text + "]"), true
}

// wildcarded writes the value as a search pattern for the kind of match.
func wildcarded(kind plan.MatchKind, value string) (string, bool) {
	switch kind {
	case plan.Term, plan.Contains:
		return `"*".` + value + `."*"`, true
	case plan.Prefix:
		return value + `."*"`, true
	case plan.Suffix:
		return `"*".` + value, true
	}
	return "", false
}

// without drops a last step that only keeps the column, which the steps that
// make the pattern do themselves.
func without(p *plan.Pipeline, column string) *plan.Pipeline {
	n := len(p.Stages)
	if n == 0 {
		return p
	}
	keep, ok := p.Stages[n-1].(*plan.Project)
	if !ok || keep.Mode != plan.Keep || len(keep.Cols) != 1 || keep.Cols[0].From != nil || keep.Cols[0].Name != column {
		return p
	}
	out := *p
	out.Stages = p.Stages[:n-1]
	return &out
}

var relativeUnit = regexp.MustCompile(`^[0-9]+(s|m|h|d|w)$`)

var snapUnits = map[string]string{
	plan.FnStartOfHour: "h", plan.FnStartOfDay: "d", plan.FnStartOfWeek: "w0",
	plan.FnStartOfMon: "mon", plan.FnStartOfYear: "y",
}

// relative writes a time as a relative time string applied to now; it is the
// inverse of relativeTime. now itself is "".
func relative(e plan.Expr) (string, bool) {
	switch x := e.(type) {
	case *plan.Arith:
		base, ok := relative(x.L)
		d, lit := x.R.(*plan.Lit)
		if !ok || !lit || d.Kind != plan.Duration || !relativeUnit.MatchString(d.Text) || x.Op != "+" && x.Op != "-" {
			return "", false
		}
		return base + x.Op + d.Text, true
	case *plan.Call:
		switch {
		case x.Fn == plan.FnNow:
			return "", true
		case x.Fn == plan.FnAgo && len(x.Args) == 1:
			d, lit := x.Args[0].(*plan.Lit)
			if !lit || d.Kind != plan.Duration || !relativeUnit.MatchString(d.Text) {
				return "", false
			}
			return "-" + d.Text, true
		case snapUnits[x.Fn] != "" && len(x.Args) == 1:
			base, ok := relative(x.Args[0])
			return base + "@" + snapUnits[x.Fn], ok
		case x.Fn == plan.FnBin && len(x.Args) == 2:
			d, lit := x.Args[1].(*plan.Lit)
			if !lit || d.Text != "1s" && d.Text != "1m" {
				return "", false
			}
			base, ok := relative(x.Args[0])
			return base + "@" + d.Text[1:], ok
		}
	}
	return "", false
}

// window writes a bound of the event time as earliest= or latest=.
func (p *printer) window(x *plan.Cmp) (term, bool) {
	key := ""
	switch x.Op {
	case plan.Ge, plan.Gt:
		key = "earliest="
	case plan.Lt, plan.Le:
		key = "latest="
	default:
		return term{}, false
	}
	spec, isRelative := relative(x.R)
	if x.Op == plan.Le && !(isRelative && (spec == "" || spec == "now")) {
		// latest= leaves out the bound, which the source keeps: the test
		// says it.
		return term{}, false
	}
	if isRelative {
		if spec == "" {
			spec = "now"
		}
		return atom(key + spec), true
	}
	switch v := x.R.(type) {
	case *plan.Call:
		if v.Fn == plan.FnFromUnix && len(v.Args) == 1 {
			if l, ok := v.Args[0].(*plan.Lit); ok && number(l) && !strings.HasPrefix(l.Text, "-") {
				if text, ok := numberText(l); ok {
					p.boundary(x)
					return atom(key + text), true
				}
			}
		}
	case *plan.Lit:
		t, ok := readInstant(v.Text)
		if v.Kind != plan.Time || !ok || t.fraction != "" {
			return term{}, false
		}
		clock := t.clock
		if clock == "" {
			clock = "00:00:00"
		}
		if p.foreign() {
			p.note(x.Span, "time-format", "SPL reads this time in the time zone of the user who searches.")
		}
		p.boundary(x)
		return atom(key + t.month + "/" + t.day + "/" + t.year + ":" + clock), true
	}
	return term{}, false
}

// boundary says which instant of a fixed bound falls the other way: earliest
// includes its time and latest does not.
func (p *printer) boundary(x *plan.Cmp) {
	switch {
	case !p.foreign():
	case x.Op == plan.Gt:
		p.note(x.Span, "function-nuance", "earliest also keeps an event at exactly this time, which the source leaves out.")
	}
}
