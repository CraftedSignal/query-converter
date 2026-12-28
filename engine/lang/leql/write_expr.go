package leql

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

var symbols = map[plan.CmpOp]string{plan.Eq: "=", plan.Lt: "<", plan.Le: "<=", plan.Gt: ">", plan.Ge: ">="}

var operators = map[plan.MatchKind]string{plan.Contains: "CONTAINS", plan.Prefix: "STARTS-WITH", plan.Suffix: "ENDS-WITH"}

var ipv4Network = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+/\d+$`)

// The characters around a whole term, as plan.Term defines it.
const (
	termStart = `(?:^|[^\p{L}\p{N}])`
	termEnd   = `(?:[^\p{L}\p{N}]|$)`
)

type writer struct {
	q   *plan.Query
	w   *emit.Writer
	agg *plan.Aggregate // set once the aggregation is written
	at  int             // index of the step being written
	own bool            // the sort written is the order LEQL lists groups in
}

func (out *writer) stage(st plan.Stage) int { return slices.Index(out.q.Root.Stages, st) }

// condition is the text of one filter; or says that it needs brackets beside
// another one.
type condition struct {
	text string
	or   bool
}

func joinConditions(items []condition) string {
	// Reading drops a repeated condition, so writing does too.
	var once []condition
	for _, item := range items {
		if !slices.Contains(once, item) {
			once = append(once, item)
		}
	}
	// A test that only a value can pass says "has a value" too, and reads back
	// alone.
	once = slices.DeleteFunc(once, func(item condition) bool {
		name, presence := strings.CutSuffix(item.text, "/")
		return presence && slices.ContainsFunc(once, func(other condition) bool { return !other.or && needsValue(other.text, name) })
	})
	texts := make([]string, len(once))
	for i, item := range once {
		texts[i] = item.text
		if item.or && len(once) > 1 {
			texts[i] = "(" + item.text + ")"
		}
	}
	return strings.Join(texts, " AND ")
}

// filter writes the conditions of one filter step, one per part of its AND.
func (out *writer) filter(f *plan.Filter) ([]condition, *emit.Cannot) {
	out.at = out.stage(f)
	cond := out.spellable(plan.Simplify(plan.Map(f.Cond, out.memberFields)))
	items := []plan.Expr{cond}
	if and, ok := cond.(*plan.And); ok {
		items = and.Items
	}
	// A containment between two keys has one spelling, loose, which changes
	// every test of the where clause: it is written when it is the only one.
	if pair, ok := out.looseKeys(cond); ok {
		return pair, nil
	}
	var written []condition
	for _, item := range items {
		or := false
		or = out.disjunction(item)
		text, no := out.expr(item)
		if no != nil {
			return nil, no
		}
		written = append(written, condition{text: text, or: or})
	}
	return written, nil
}

// captured checks that every Extract before a filter is what reading the
// written filter gives back: a named group of one of its own regular
// expressions. LEQL drops entries that do not match, so another language's
// extraction, which keeps them, has no form.
func (out *writer) captured(extracts []plan.Stage, f *plan.Filter) *emit.Cannot {
	tests := regexTests(f.Cond, nil)
	for _, st := range extracts {
		x := st.(*plan.Extract)
		found := slices.ContainsFunc(tests, func(m *plan.Match) bool {
			lit, ok := m.Pattern.(*plan.Lit)
			if !ok {
				return false
			}
			names, rewritten := captures(lit.Text)
			if m.CI {
				rewritten = "(?i)" + rewritten
			}
			return rewritten == x.Regex && slices.Equal(names, x.Names) && plan.DumpExpr(m.X) == plan.DumpExpr(x.From)
		})
		if out.q.Lang != plan.LEQL || !found {
			return refuse(whatExtract)
		}
	}
	return nil
}

// isTrue is the test a field means where it stands as a condition.
func isTrue(f *plan.Field) *plan.Cmp {
	return &plan.Cmp{Span: f.Span, Op: plan.Eq, L: f, R: &plan.Lit{Span: f.Span, Kind: plan.Bool, Text: "true"}}
}

// noValue says why a value that is not a field or a literal cannot be written.
func noValue(e plan.Expr) *emit.Cannot {
	switch x := e.(type) {
	case *plan.Call:
		name := x.Fn
		if name == "" {
			name = x.Native
		}
		return refuse("fn:" + name)
	case *plan.Arith, *plan.Neg:
		return refuse("arithmetic")
	case *plan.EventTime:
		return refuse("time-window")
	case *plan.Index:
		return refuse("index")
	case *plan.Scalar, *plan.InQuery:
		return refuse("subquery")
	case *plan.OpaqueExpr:
		return emit.No(x.Reason, x.What)
	}
	return emit.No(plan.NotMapped, "expression")
}

// join writes the items of an AND or OR; a group inside it gets brackets.
func (out *writer) join(items []plan.Expr, operator string) (string, *emit.Cannot) {
	texts := make([]string, len(items))
	for i, item := range items {
		text, no := out.expr(item)
		if no != nil {
			return "", no
		}
		if _, and := item.(*plan.And); and || out.disjunction(item) {
			text = "(" + text + ")"
		}
		texts[i] = text
	}
	return strings.Join(texts, operator), nil
}

func (out *writer) expr(e plan.Expr) (string, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.And:
		return out.join(x.Items, " AND ")
	case *plan.Or:
		return out.join(x.Items, " OR ")
	case *plan.Not:
		if f, ok := x.X.(*plan.Field); ok {
			negated := *x
			negated.X = isTrue(f)
			return out.not(&negated)
		}
		return out.not(x)
	case *plan.Field:
		return out.compare(isTrue(x), false)
	case *plan.Cmp:
		return out.compare(x, false)
	case *plan.In:
		return out.in(x, false)
	case *plan.Match:
		return out.match(x, false)
	case *plan.IsNull:
		text, no := out.presence(x.X)
		return "NOT " + text, no
	case *plan.IsEmpty:
		// A missing key or an empty value.
		text, no := out.presence(x.X)
		if no != nil {
			return "", no
		}
		name := strings.TrimSuffix(text, "/")
		return "NOT " + text + " OR " + name + ` = ""`, nil
	case *plan.OpaqueExpr:
		if x.Lang == plan.LEQL {
			return x.Text, nil
		}
		return "", noValue(x)
	case *plan.Lit:
		return "", refuse("constant")
	}
	return "", noValue(e)
}

// presence writes key/, the test that the entry has the key. A quoted or
// escaped key has no such form.
func (out *writer) presence(e plan.Expr) (string, *emit.Cannot) {
	f, ok := e.(*plan.Field)
	if !ok || !bareKey(f.Name) {
		return "", refuse("missing-value-test")
	}
	return f.Name + "/", nil
}

// missing lists the keys whose absence makes a plain negation true: LEQL's own
// negated tests drop such entries.
func (out *writer) missing(n *plan.Not) []string {
	if n.Strict {
		return nil
	}
	switch n.X.(type) {
	case *plan.Cmp, *plan.In, *plan.Match:
	default:
		return nil
	}
	var names []string
	for _, name := range plan.Reads(n.X) {
		if !plan.Present(out.q.Root.Stages, out.at, name) {
			names = append(names, name)
		}
	}
	// Of two keys, both guards are written: only so does the text read back
	// as the plain negation.
	if cmp, ok := n.X.(*plan.Cmp); ok && len(names) > 0 {
		if _, keys := cmp.R.(*plan.Field); keys {
			return plan.Reads(n.X)
		}
	}
	return names
}

// disjunction reports whether e is written as tests joined by OR.
func (out *writer) disjunction(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Or, *plan.IsEmpty:
		return true
	case *plan.Not:
		if f, ok := x.X.(*plan.Field); ok {
			negated := *x
			negated.X = isTrue(f)
			return len(out.missing(&negated)) > 0
		}
		return len(out.missing(x)) > 0
	}
	return false
}

// not writes a negation. A plain one also lets through the entries without
// the key.
func (out *writer) not(n *plan.Not) (string, *emit.Cannot) {
	var text string
	var no *emit.Cannot
	switch x := n.X.(type) {
	case *plan.IsNull:
		return out.presence(x.X)
	case *plan.IsEmpty:
		// Present and not empty: exactly what != "" says.
		f, ok := x.X.(*plan.Field)
		if !ok {
			return "", noValue(x.X)
		}
		name, no := out.key(f.Name)
		return name + ` != ""`, no
	case *plan.Cmp:
		text, no = out.compare(x, true)
	case *plan.In:
		text, no = out.in(x, true)
	case *plan.Match:
		text, no = out.match(x, true)
	default:
		return "", noValue(n.X)
	}
	if no != nil {
		return "", no
	}
	var tests []string
	for _, name := range out.missing(n) {
		test, no := out.presence(&plan.Field{Name: name})
		if no != nil {
			return "", no
		}
		tests = append(tests, "NOT "+test)
	}
	return strings.Join(append(tests, text), " OR "), nil
}

// operand spells a literal value.
func operand(e plan.Expr, ci bool) (string, *emit.Cannot) {
	lit, ok := e.(*plan.Lit)
	if !ok {
		return "", noValue(e)
	}
	var text string
	var no *emit.Cannot
	switch lit.Kind {
	case plan.String:
		// A truth value is its text and is written bare, so both stay one.
		if lit.Text == "true" || lit.Text == "false" {
			text = lit.Text
		} else {
			text, no = quote(lit.Text)
		}
	case plan.Int, plan.Float:
		text = lit.Text
		if !numberRe.MatchString(text) {
			return "", emit.No(plan.NotMapped, "number")
		}
	case plan.Bool:
		// LEQL has no truth values: the pair of an entry holds their text.
		return strings.ToLower(lit.Text), nil
	case plan.Null:
		return "", refuse("missing-value-test")
	default:
		return "", refuse("time-literal")
	}
	// Letter case does not apply to empty text, and != NOCASE("") reads as
	// != "".
	if ci && !(lit.Kind == plan.String && lit.Text == "") {
		text = "NOCASE(" + text + ")"
	}
	return text, no
}

func (out *writer) compare(c *plan.Cmp, negated bool) (string, *emit.Cannot) {
	// A test compared with true or false is the test or its negation.
	if lit, ok := c.R.(*plan.Lit); ok && lit.Kind == plan.Bool && c.Op == plan.Eq && isTest(c.L) {
		test := c.L
		if strings.EqualFold(lit.Text, "false") != negated {
			test = &plan.Not{Span: c.Span, X: test}
		}
		text, no := out.expr(test)
		if _, and := test.(*plan.And); and || out.disjunction(test) {
			text = "(" + text + ")"
		}
		return text, no
	}
	left, ok := c.L.(*plan.Field)
	if !ok {
		return "", noValue(c.L)
	}
	name, no := out.key(left.Name)
	if no != nil {
		return "", no
	}
	op := symbols[c.Op]
	var right string
	switch r := c.R.(type) {
	case *plan.Field:
		if c.CI {
			if c.Op != plan.Eq {
				return "", refuse("key-comparison")
			}
			out.w.Note(c.Pos(), "case-sensitivity", "LEQL compares two keys with their letter case.")
		}
		if c.Op == plan.Eq {
			op = "=="
			right, no = out.key(r.Name)
		} else if bareKey(r.Name) {
			right = r.Name
		} else {
			return "", emit.No(plan.NotMapped, "key-comparison")
		}
	default:
		if lit, ok := c.R.(*plan.Lit); ok && c.Op != plan.Eq && lit.Kind == plan.String && out.q.Lang != plan.LEQL {
			return "", refuse("string-ordering")
		}
		right, no = operand(c.R, c.CI && c.Op == plan.Eq)
	}
	if no != nil {
		return "", no
	}
	text := name + " " + op + " " + right
	if !negated {
		return text, nil
	}
	switch op {
	case "=":
		return name + " != " + right, nil
	case "==":
		return name + " !== " + right, nil
	}
	return "NOT (" + text + ")", nil
}

func (out *writer) in(x *plan.In, negated bool) (string, *emit.Cannot) {
	f, ok := x.X.(*plan.Field)
	if !ok {
		return "", noValue(x.X)
	}
	name, no := out.key(f.Name)
	if no != nil {
		return "", no
	}
	if len(x.Items) == 0 {
		return "", emit.No(plan.NotMapped, "empty-list")
	}
	items := make([]string, len(x.Items))
	for i, item := range x.Items {
		if items[i], no = operand(item, false); no != nil {
			return "", no
		}
	}
	op := "IN"
	if x.CI {
		op = "IIN"
	}
	if negated {
		op = "NOT " + op
	}
	return name + " " + op + " [" + strings.Join(items, ", ") + "]", nil
}

func (out *writer) match(m *plan.Match, negated bool) (string, *emit.Cannot) {
	name, whole := "", false
	switch x := m.X.(type) {
	case *plan.AnyField:
		whole = true
	case *plan.Field:
		var no *emit.Cannot
		if name, no = out.key(x.Name); no != nil {
			return "", no
		}
	default:
		return "", noValue(m.X)
	}
	not := func(text string) string {
		if negated {
			return "NOT " + text
		}
		return text
	}
	// test writes a test of the whole entry, or "key = value".
	test := func(value string) string {
		if whole {
			return not(value)
		}
		if negated {
			return name + " != " + value
		}
		return name + " = " + value
	}
	if m.Kind == plan.Glob {
		var b strings.Builder
		b.WriteString("(?s)^")
		for _, tok := range m.Glob {
			switch {
			case tok.Any:
				b.WriteString(".*")
			case tok.One:
				b.WriteString(".")
			default:
				b.WriteString(literalRegex(tok.Lit))
			}
		}
		pattern := b.String() + "$"
		if whole {
			// A search of the entry finds the pattern anywhere: "any text"
			// at an end of it says nothing.
			pattern = "(?s)" + strings.TrimSuffix(strings.TrimPrefix(b.String()+"$", "(?s)^"), "$")
			pattern = anchored(m.Glob, pattern)
		}
		return test(regexValue(pattern, m.CI)), nil
	}
	lit, ok := m.Pattern.(*plan.Lit)
	if !ok {
		if _, field := m.Pattern.(*plan.Field); field {
			return "", refuse("field-reference")
		}
		return "", noValue(m.Pattern)
	}
	switch m.Kind {
	case plan.Contains, plan.Prefix, plan.Suffix:
		if whole {
			if m.Kind != plan.Contains {
				return "", emit.No(plan.NotMapped, "keyword")
			}
			return test(regexValue(literalRegex(lit.Text), m.CI)), nil
		}
		value, no := quote(lit.Text)
		if no != nil {
			return "", no
		}
		op := operators[m.Kind]
		if m.CI {
			op = "I" + op
		}
		text := name + " " + op + " " + value
		if negated {
			return "NOT (" + text + ")", nil
		}
		return text, nil
	case plan.Term, plan.TermPrefix, plan.TermSuffix:
		// A keyword is a whole term, matched with letter case, of the entry.
		if m.Kind == plan.Term && whole && !m.CI {
			value, no := quote(lit.Text)
			return not(value), no
		}
		pattern := literalRegex(lit.Text)
		if m.Kind != plan.TermSuffix {
			pattern = termStart + pattern
		}
		if m.Kind != plan.TermPrefix {
			pattern += termEnd
		}
		return test(regexValue(pattern, m.CI)), nil
	case plan.Regex:
		pattern := lit.Text
		if m.Flavor != plan.LEQL {
			if _, err := regexp.Compile(pattern); err != nil {
				return "", refuse("regex-dialect")
			}
		}
		if pattern == "" {
			return "", emit.No(plan.NotMapped, "empty-regex")
		}
		if m.Full {
			pattern = "^(?:" + pattern + ")$"
			// The dot of an EQL expression also stands for a line break.
			if m.Flavor == plan.EQL && strings.Contains(pattern, ".") {
				pattern = "(?s)" + pattern
			}
		}
		return test(regexValue(pattern, m.CI)), nil
	case plan.CIDR:
		value := lit.Text
		// One address is the block of its full length.
		if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
			value = netip.PrefixFrom(addr, addr.BitLen()).String()
		}
		// LEQL's IP() takes a block of addresses; this text is none.
		if whole || !strings.Contains(value, "/") {
			return "", refuse(wrapIP)
		}
		if !ipv4Network.MatchString(value) {
			var no *emit.Cannot
			if value, no = quote(value); no != nil {
				return "", no
			}
		}
		return test("IP(" + value + ")"), nil
	}
	return "", emit.No(plan.NotMapped, "match")
}

// literalRegex matches text itself.
func literalRegex(text string) string {
	return strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(regexp.QuoteMeta(text))
}

func regexValue(pattern string, ci bool) string {
	if ci {
		return slashed(pattern) + "i"
	}
	return slashed(pattern)
}

// fieldName is the field a value reads, where it is written as a key: a column,
// a grouping key, the key of a calculation or of a sort. Tests of the time of
// the entry do not come here.
func fieldName(e plan.Expr) (string, bool) {
	switch x := e.(type) {
	case *plan.Field:
		return x.Name, true
	case *plan.Index:
		return member(x)
	case *plan.EventTime:
		return plan.TimeName, true
	}
	return "", false
}

// anchored keeps the ends of a glob that does not start or end with any text.
func anchored(glob []plan.GlobTok, pattern string) string {
	body := strings.TrimPrefix(pattern, "(?s)")
	if len(glob) > 0 && glob[0].Any {
		body = strings.TrimPrefix(body, ".*")
	} else {
		body = "^" + body
	}
	if n := len(glob); n > 0 && glob[n-1].Any {
		body = strings.TrimSuffix(body, ".*")
	} else {
		body += "$"
	}
	return "(?s)" + body
}

// isTest reports whether e is a condition by its form.
func isTest(e plan.Expr) bool {
	switch e.(type) {
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.In, *plan.Match, *plan.IsNull, *plan.IsEmpty:
		return true
	}
	return false
}

// The halves of the IPv4 address space. Rapid7 takes masks from /1 to /32, so
// the block with no bits is written as its two halves.
var halves = []string{"0.0.0.0/1", "128.0.0.0/1"}

// everyAddress returns the two tests that say what a test of the block with no
// bits says, or nil.
func everyAddress(e plan.Expr) []*plan.Match {
	m, ok := e.(*plan.Match)
	if !ok || m.Kind != plan.CIDR {
		return nil
	}
	lit, ok := m.Pattern.(*plan.Lit)
	if !ok || lit.Text != "0.0.0.0/0" {
		return nil
	}
	out := make([]*plan.Match, len(halves))
	for i, half := range halves {
		test, pattern := *m, *lit
		pattern.Text = half
		test.Pattern = &pattern
		out[i] = &test
	}
	return out
}

// spellable rewrites the tests that LEQL has no single spelling for into tests
// that say the same.
func (out *writer) spellable(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = out.spellable(item)
		}
		return &plan.And{Span: x.Span, Items: items}
	case *plan.Or:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = out.spellable(item)
		}
		return &plan.Or{Span: x.Span, Items: items}
	case *plan.Cmp:
		if m := lengthTest(x); m != nil {
			return m
		}
	case *plan.Match:
		if tests := everyAddress(x); tests != nil {
			return &plan.Or{Span: x.Span, Items: []plan.Expr{tests[0], tests[1]}}
		}
		return out.emptyPattern(x)
	case *plan.Not:
		if tests := everyAddress(x.X); tests != nil {
			neither := &plan.And{Span: x.Span, Items: []plan.Expr{
				&plan.Not{Span: x.Span, X: tests[0], Strict: true}, &plan.Not{Span: x.Span, X: tests[1], Strict: true},
			}}
			if names := out.missing(&plan.Not{Span: x.Span, X: x.X, Strict: x.Strict}); len(names) > 0 {
				f := &plan.Field{Span: x.Span, Name: names[0]}
				return &plan.Or{Span: x.Span, Items: []plan.Expr{&plan.IsNull{Span: x.Span, X: f}, neither}}
			}
			return neither
		}
		if cmp, ok := x.X.(*plan.Cmp); ok {
			if m := lengthTest(cmp); m != nil {
				return &plan.Not{Span: x.Span, X: m, Strict: x.Strict}
			}
		}
		if m, ok := x.X.(*plan.Match); ok {
			if to := out.emptyPattern(m); to != plan.Expr(m) {
				return &plan.Not{Span: x.Span, X: to, Strict: x.Strict}
			}
			return x
		}
		return &plan.Not{Span: x.Span, X: out.spellable(x.X), Strict: x.Strict}
	}
	return e
}

// emptyPattern rewrites a test against the empty regular expression: for the
// whole value it asks for empty text, anywhere in it for any value at all.
// LEQL cannot write an empty pattern.
func (out *writer) emptyPattern(m *plan.Match) plan.Expr {
	lit, ok := m.Pattern.(*plan.Lit)
	if m.Kind != plan.Regex || !ok || lit.Text != "" {
		return m
	}
	f, ok := m.X.(*plan.Field)
	if !ok {
		return m
	}
	if m.Full {
		return &plan.Cmp{Span: m.Span, Op: plan.Eq, L: f, R: &plan.Lit{Span: lit.Span, Kind: plan.String}}
	}
	return &plan.Not{Span: m.Span, X: &plan.IsNull{Span: m.Span, X: f}, Strict: true}
}

// looseKeys writes "the value of one key contains that of another, in any
// letter case" as where(a==b, loose).
func (out *writer) looseKeys(cond plan.Expr) ([]condition, bool) {
	m, ok := cond.(*plan.Match)
	if !ok || m.Kind != plan.Contains || !m.CI {
		return nil, false
	}
	left, ok := m.X.(*plan.Field)
	right, other := m.Pattern.(*plan.Field)
	if !ok || !other {
		return nil, false
	}
	for _, st := range out.q.Root.Stages {
		if f, is := st.(*plan.Filter); is && out.stage(f) != out.at {
			return nil, false
		}
	}
	a, no := out.key(left.Name)
	if no != nil {
		return nil, false
	}
	b, no := out.key(right.Name)
	if no != nil {
		return nil, false
	}
	return []condition{{text: a + "==" + b + ", " + wrapLoose}}, true
}

// memberFields reads a member of a field of the entry, or of the JSON a stored
// field holds, as the key LEQL names it by.
func (out *writer) memberFields(e plan.Expr) plan.Expr {
	if x, ok := e.(*plan.Index); ok {
		if f, ok := out.w.StoredMember(x); ok {
			return f
		}
		if name, ok := member(x); ok {
			return &plan.Field{Span: x.Span, Name: name}
		}
	}
	return e
}

// member is the dotted name of a member or an array item of a field of the
// entry: obj.field1 and key.0 (Rapid7 components page).
func member(x *plan.Index) (string, bool) {
	base, ok := "", false
	switch of := x.X.(type) {
	case *plan.Field:
		base, ok = of.Name, true
	case *plan.Index:
		base, ok = member(of)
	}
	key, isLit := x.Key.(*plan.Lit)
	if !ok || !isLit {
		return "", false
	}
	switch {
	case key.Kind == plan.Int && integerRe.MatchString(key.Text) && key.Text[0] != '-' && key.Text[0] != '+':
	case key.Kind == plan.String && bareKey(key.Text) && !strings.Contains(key.Text, "."):
	default:
		return "", false
	}
	return base + "." + key.Text, true
}

// needsValue reports a written test of the key name that no entry without the
// key passes: every comparison but a negated one, and "has text".
func needsValue(test, name string) bool {
	rest, ok := strings.CutPrefix(test, name+" ")
	return ok && (!strings.HasPrefix(rest, "!") || rest == `!= ""`)
}
