package eql

import (
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Binding strength of a written expression; a child that binds more weakly
// than its parent is bracketed.
const (
	levelOr = iota + 1
	levelAnd
	levelTest
)

const (
	whatFreeText   = "free-text"
	whatTimeWindow = "time-window"
	whatSubquery   = "subquery"
	whatCompareCI  = "case-insensitive-comparison"
	whatNull       = "compare-null"
	whatWildcard   = "wildcard-literal"
)

func wrap(text string, level, parent int) string {
	if level < parent {
		return "(" + text + ")"
	}
	return text
}

// test writes a condition and returns its binding strength.
func (w *writer) test(e plan.Expr) (string, int, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.And:
		return w.join(x.Items, " and ", levelAnd)
	case *plan.Or:
		return w.or(x.Items)
	case *plan.Not:
		return w.not(x)
	case *plan.Cmp:
		return atom(w.cmp(x, false))
	case *plan.Match:
		return atom(w.match(x))
	case *plan.In:
		return atom(w.in(x, false))
	case *plan.IsNull:
		text, no := w.null(x.X, " == null")
		return text, levelTest, no
	case *plan.IsEmpty:
		if lit, ok := x.X.(*plan.Lit); ok && lit.Kind == plan.String {
			return strconv.FormatBool(lit.Text == ""), levelTest, nil
		}
		missing, no := w.null(x.X, " == null")
		if no != nil {
			return "", 0, no
		}
		value, _, no := w.value(x.X)
		return missing + " or " + value + ` == ""`, levelOr, no
	case *plan.InQuery:
		return "", 0, emit.No(plan.NoEquivalent, whatSubquery)
	case *plan.OpaqueExpr:
		text, _, no := w.value(x)
		level := levelTest
		if low := strings.ToLower(text); strings.Contains(low, " or ") {
			level = levelOr
		} else if strings.Contains(low, " and ") {
			level = levelAnd
		}
		return text, level, no
	case *plan.AnyField:
		return "", 0, emit.No(plan.NoEquivalent, whatFreeText)
	default:
		text, _, no := w.value(e)
		return text, levelTest, no
	}
}

func atom(text string, no *emit.Cannot) (string, int, *emit.Cannot) { return text, levelTest, no }

func (w *writer) join(items []plan.Expr, operator string, level int) (string, int, *emit.Cannot) {
	parts := make([]string, len(items))
	for i, item := range items {
		text, own, no := w.test(item)
		if no != nil {
			return "", 0, no
		}
		parts[i] = wrap(text, own, level)
	}
	return strings.Join(parts, operator), level, nil
}

// null writes "?f == null" and "?f != null"; the "?" keeps the test valid
// when the field is not in the index mapping.
func (w *writer) null(x plan.Expr, test string) (string, *emit.Cannot) {
	if at, ok := x.(*plan.Index); ok {
		if field, ok := w.stored(at); ok {
			x = field
		}
	}
	if f, ok := x.(*plan.Field); ok {
		text, no := w.optional(f.Name)
		return text + test, no
	}
	if at, ok := x.(*plan.Index); ok {
		if name, ok := indexName(at); ok {
			text, no := w.optional(name)
			return text + test, no
		}
	}
	text, _, no := w.value(x)
	if _, ok := x.(*plan.EventTime); ok {
		text = "?" + text
	}
	return text + test, no
}

// reads lists the fields a test reads, a member of an array or of a stored
// text as the one field it is written as.
func (w *writer) reads(e plan.Expr) []string {
	var out []string
	within := map[plan.Expr]bool{}
	plan.Walk(e, func(n plan.Expr) {
		if within[n] {
			return
		}
		switch x := n.(type) {
		case *plan.Field:
			out = append(out, x.Name)
		case *plan.Index:
			name, ok := "", false
			if field, stored := w.stored(x); stored {
				name, ok = field.Name, true
			} else {
				name, ok = indexName(x)
			}
			if ok {
				out = append(out, name)
				// What the member is taken from is not read by itself.
				plan.Walk(x, func(part plan.Expr) { within[part] = true })
			}
		}
	})
	return out
}

// or writes a disjunction. Neighbouring ":" tests of one value, of which one
// holds a wildcard, and network tests of one address become one test with a
// list, which reads back as the same items in the same order. A plain
// negation adds its missing-field tests to the same disjunction.
func (w *writer) or(items []plan.Expr) (string, int, *emit.Cannot) {
	var parts []string
	seen := map[string]bool{}
	add := func(text string) {
		if !seen[text] {
			seen[text] = true
			parts = append(parts, text)
		}
	}
	for i := 0; i < len(items); i++ {
		if key, pattern, wildcard := w.listable(items[i]); key != "" {
			patterns := []string{pattern}
			for _, item := range items[i+1:] {
				next, p, more := w.listable(item)
				if next != key {
					break
				}
				patterns, wildcard = append(patterns, p), wildcard || more
			}
			if len(patterns) > 1 && wildcard {
				list := strings.Join(patterns, ", ")
				if open, subject, _ := strings.Cut(key, "\x00"); open == cidrCall {
					add(cidrCall + "(" + subject + ", " + list + ")")
				} else {
					add(subject + " : (" + list + ")")
				}
				i += len(patterns) - 1
				continue
			}
		}
		text, level, no := w.test(items[i])
		if no != nil {
			return "", 0, no
		}
		// A disjunction inside a disjunction needs no brackets.
		if n, ok := items[i].(*plan.Not); ok && level == levelOr && !n.Strict {
			guards, rest, no := w.negation(n)
			if no != nil {
				return "", 0, no
			}
			for _, guard := range guards {
				add(guard)
			}
			add(rest)
			continue
		}
		add(wrap(text, level, levelOr))
	}
	if len(parts) == 1 {
		return parts[0], levelTest, nil
	}
	return strings.Join(parts, " or "), levelOr, nil
}

const cidrCall = "cidrMatch"

// listable reports whether an item of a disjunction can share a list: key
// names the list, pattern is its entry. wildcard says that a list with this
// entry reads back as separate tests.
func (w *writer) listable(e plan.Expr) (key, pattern string, wildcard bool) {
	subject := func(x plan.Expr) string {
		text, no := w.subject(x)
		if no != nil {
			return ""
		}
		return text
	}
	switch x := e.(type) {
	case *plan.Cmp:
		lit, ok := x.R.(*plan.Lit)
		if x.Op == plan.Eq && x.CI && ok && lit.Kind == plan.String && !hasWildcard(lit.Text) {
			if s := subject(x.L); s != "" {
				return ":\x00" + s, quote(lit.Text), false
			}
		}
	case *plan.Match:
		if s := subject(x.X); s != "" {
			if x.Kind == plan.CIDR {
				if lit, ok := x.Pattern.(*plan.Lit); ok && lit.Kind == plan.String {
					return cidrCall + "\x00" + s, quote(lit.Text), true
				}
			} else if p, ok := wildcardPattern(x); ok && x.CI {
				return ":\x00" + s, quote(p), true
			}
		}
	}
	return "", "", false
}

func (w *writer) not(n *plan.Not) (string, int, *emit.Cannot) {
	switch x := n.X.(type) {
	case *plan.IsNull:
		text, no := w.null(x.X, " != null")
		return text, levelTest, no
	case *plan.IsEmpty:
		if lit, ok := x.X.(*plan.Lit); ok && lit.Kind == plan.String {
			return strconv.FormatBool(lit.Text != ""), levelTest, nil
		}
		value, _, no := w.value(x.X)
		return value + ` != ""`, levelTest, no
	case *plan.InQuery:
		return "", 0, emit.No(plan.NoEquivalent, whatSubquery)
	}
	guards, rest, no := w.negation(n)
	if no != nil || len(guards) == 0 {
		return rest, levelTest, no
	}
	return strings.Join(append(guards, rest), " or "), levelOr, nil
}

// regroup is plan.Regroup, except where "not (...)" behind the missing-field
// tests would not read back: a negation of an empty-text test, and a test of
// a function of a field. The reader folds those tests into a negation only
// where it reads the field itself, so the disjunction stays.
func regroup(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = regroup(item)
		}
		return &plan.And{Span: x.Span, Items: items}
	case *plan.Or:
		items := make([]plan.Expr, len(x.Items))
		stays := false
		for i, item := range x.Items {
			items[i] = regroup(item)
			if n, ok := items[i].(*plan.Not); ok && (isEmptyTest(n.X) || testsFunction(n.X)) {
				stays = true
			}
		}
		or := &plan.Or{Span: x.Span, Items: items}
		if stays {
			return or
		}
		return plan.Regroup(or)
	}
	return e
}

// testsFunction reports whether the test, as it is written, calls a function.
// A function inside a member that is written as a stored field is not written.
func testsFunction(e plan.Expr) bool {
	found := false
	within := map[plan.Expr]bool{}
	plan.Walk(caseless(e), func(n plan.Expr) {
		switch n.(type) {
		case *plan.Index:
			plan.Walk(n, func(part plan.Expr) { within[part] = true })
		case *plan.Call:
			found = found || !within[n]
		}
	})
	return found
}

func isEmptyTest(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.IsEmpty:
		return true
	case *plan.Cmp:
		lit, ok := x.R.(*plan.Lit)
		return ok && x.Op == plan.Eq && lit.Kind == plan.String && lit.Text == ""
	}
	return false
}

// negation writes a negation as the missing-field tests it needs, which only
// a plain negation has, and the negated test. EQL's "not" of a test on a
// missing field is unknown, which is the strict negation.
func (w *writer) negation(n *plan.Not) (guards []string, rest string, no *emit.Cannot) {
	inner := []plan.Expr{n.X}
	if and, ok := n.X.(*plan.And); ok {
		inner = and.Items
	}
	if !n.Strict {
		seen := map[string]bool{}
		for _, item := range inner {
			switch item.(type) {
			case *plan.IsNull, *plan.IsEmpty:
				continue // never unknown
			}
			for _, name := range w.reads(item) {
				// The event time is never missing.
				if !seen[name] && name != plan.TimeName {
					seen[name] = true
					guards = append(guards, "?"+fieldName(name)+" == null")
				}
			}
		}
	}
	switch x := n.X.(type) {
	case *plan.Cmp:
		if isEmptyTest(x) {
			// However case is treated, this reads back as "not empty".
			var value string
			value, _, no = w.value(x.L)
			return guards, value + ` != ""`, no
		}
		rest, no = w.cmp(x, true)
	case *plan.In:
		rest, no = w.in(x, true)
	default:
		var level int
		rest, level, no = w.test(x)
		rest = "not " + wrap(rest, level, levelTest)
	}
	return guards, rest, no
}

var cmpText = map[plan.CmpOp]string{plan.Eq: "==", plan.Lt: "<", plan.Le: "<=", plan.Gt: ">", plan.Ge: ">="}

// caseless turns a test of a lower- or upper-cased value against text of that
// case into the test of the value itself that ignores case, which EQL can say,
// while it has no case functions. Other expressions stay.
func caseless(e plan.Expr) plan.Expr {
	// folded returns the value inside a case function whose result can equal
	// each of the texts.
	folded := func(x plan.Expr, texts ...string) (plan.Expr, bool) {
		c, ok := x.(*plan.Call)
		if !ok || len(c.Args) != 1 || (c.Fn != plan.FnLower && c.Fn != plan.FnUpper) {
			return nil, false
		}
		fold := strings.ToLower
		if c.Fn == plan.FnUpper {
			fold = strings.ToUpper
		}
		for _, text := range texts {
			if text == "" || fold(text) != text {
				return nil, false
			}
		}
		return c.Args[0], true
	}
	text := func(x plan.Expr) string {
		if lit, ok := x.(*plan.Lit); ok && lit.Kind == plan.String {
			return lit.Text
		}
		return "" // never accepted
	}
	switch x := e.(type) {
	case *plan.Cmp:
		if inner, ok := folded(x.L, text(x.R)); ok && x.Op == plan.Eq && !x.CI {
			return &plan.Cmp{Span: x.Span, Op: x.Op, L: inner, R: x.R, CI: true}
		}
	case *plan.In:
		texts := make([]string, len(x.Items))
		for i, item := range x.Items {
			texts[i] = text(item)
		}
		if inner, ok := folded(x.X, texts...); ok && !x.CI && len(texts) > 0 {
			return &plan.In{Span: x.Span, X: inner, Items: x.Items, CI: true}
		}
	case *plan.Match:
		var texts []string
		switch x.Kind {
		case plan.Contains, plan.Prefix, plan.Suffix, plan.Term, plan.TermPrefix, plan.TermSuffix:
			texts = []string{text(x.Pattern)}
		case plan.Glob:
			for _, t := range x.Glob {
				if t.Lit != "" {
					texts = append(texts, t.Lit)
				}
			}
		}
		if inner, ok := folded(x.X, texts...); ok && !x.CI && len(texts) > 0 {
			out := *x
			out.X, out.CI = inner, true
			return &out
		}
	}
	return e
}

// timeBound reports whether c bounds the event time by a moment: the search
// request carries such a window, not the query text.
func timeBound(c *plan.Cmp) bool {
	onTime, moment := false, false
	for _, side := range []plan.Expr{c.L, c.R} {
		plan.Walk(side, func(e plan.Expr) {
			switch x := e.(type) {
			case *plan.EventTime:
				onTime = true
			case *plan.Call:
				moment = moment || x.Fn == plan.FnAgo || x.Fn == plan.FnNow
			case *plan.Lit:
				moment = moment || x.Kind == plan.Time || x.Kind == plan.Duration
			}
		})
	}
	return onTime && moment
}

// cmp writes a comparison, or its strict negation.
func (w *writer) cmp(c *plan.Cmp, negated bool) (string, *emit.Cannot) {
	not := func(text string) string {
		if negated {
			return "not " + text
		}
		return text
	}
	operator, ok := cmpText[c.Op]
	if !ok {
		return "", emit.No(plan.NotMapped, "comparison")
	}
	// A missing-value test compared with true or false is the test or its
	// negation; it is never unknown.
	if lit, ok := c.R.(*plan.Lit); ok && lit.Kind == plan.Bool && c.Op == plan.Eq && isMissingTest(c.L) {
		test := c.L
		if (lit.Text == "false") != negated {
			test = &plan.Not{Span: c.Span, X: test}
		}
		text, level, no := w.test(test)
		return wrap(text, level, levelTest), no
	}
	if timeBound(c) {
		return "", emit.No(plan.NoEquivalent, whatTimeWindow)
	}
	lit, isLit := c.R.(*plan.Lit)
	if isNull(c.L) || isNull(c.R) {
		// "== null" is EQL's test for a missing field, not a comparison.
		return "", emit.No(plan.NotMapped, whatNull)
	}
	if c.CI && !(isLit && lit.Kind != plan.String) {
		if !isLit || c.Op != plan.Eq {
			return "", emit.No(plan.NoEquivalent, whatCompareCI)
		}
		left, no := w.subject(c.L)
		if no != nil {
			return "", no
		}
		text, ok := literalText(lit)
		if !ok {
			return "", emit.No(plan.NotMapped, "literal")
		}
		// ":" reads "*" and "?" as wildcards and has no escape.
		if hasWildcard(lit.Text) {
			if negated {
				return left + " not in~ (" + text + ")", nil
			}
			return left + " in~ (" + text + ")", nil
		}
		return not(left + " : " + text), nil
	}
	left, _, no := w.value(c.L)
	if no != nil {
		return "", no
	}
	right, _, no := w.value(c.R)
	if no != nil {
		return "", no
	}
	if negated && c.Op == plan.Eq {
		return left + " != " + right, nil
	}
	return not(left + " " + operator + " " + right), nil
}

func isMissingTest(e plan.Expr) bool {
	switch e.(type) {
	case *plan.IsNull, *plan.IsEmpty:
		return true
	}
	return false
}

func isNull(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Null
}

// in writes a list test, or its strict negation.
func (w *writer) in(x *plan.In, negated bool) (string, *emit.Cannot) {
	if len(x.Items) == 0 {
		return "", emit.No(plan.NotMapped, "empty-list")
	}
	left, no := w.subject(x.X)
	if no != nil {
		return "", no
	}
	items := make([]string, len(x.Items))
	colon := x.CI
	for i, item := range x.Items {
		if isNull(item) {
			return "", emit.No(plan.NotMapped, whatNull)
		}
		text, _, no := w.value(item)
		if no != nil {
			return "", no
		}
		items[i] = text
		lit, ok := item.(*plan.Lit)
		colon = colon && ok && lit.Kind == plan.String && !hasWildcard(lit.Text)
	}
	list := " (" + strings.Join(items, ", ") + ")"
	operator := "in"
	if x.CI {
		operator = "in~"
	}
	switch {
	case colon && negated:
		return "not " + left + " :" + list, nil
	case colon:
		return left + " :" + list, nil
	case negated:
		return left + " not " + operator + list, nil
	}
	return left + " " + operator + list, nil
}

// wildcardPattern returns the pattern of a substring or wildcard test as
// ":" and "like" read it. ok is false when a literal part holds "*" or "?",
// which they cannot escape, or the test reads back as another one.
func wildcardPattern(m *plan.Match) (string, bool) {
	if m.Kind == plan.Glob {
		var b strings.Builder
		for _, t := range m.Glob {
			switch {
			case t.Any:
				b.WriteByte('*')
			case t.One:
				b.WriteByte('?')
			case hasWildcard(t.Lit):
				return "", false
			default:
				b.WriteString(t.Lit)
			}
		}
		return b.String(), true
	}
	lit, ok := m.Pattern.(*plan.Lit)
	if !ok || lit.Kind != plan.String || lit.Text == "" || hasWildcard(lit.Text) {
		return "", false
	}
	switch m.Kind {
	case plan.Contains:
		return "*" + lit.Text + "*", true
	case plan.Prefix:
		return lit.Text + "*", true
	case plan.Suffix:
		return "*" + lit.Text, true
	}
	return "", false
}

var substringFunctions = map[plan.MatchKind]string{plan.Contains: "stringContains", plan.Prefix: "startsWith", plan.Suffix: "endsWith"}

// match writes a string test.
func (w *writer) match(m *plan.Match) (string, *emit.Cannot) {
	if _, ok := m.X.(*plan.AnyField); ok {
		return "", emit.No(plan.NoEquivalent, whatFreeText)
	}
	left, no := w.subject(m.X)
	if no != nil {
		return "", no
	}
	tilde := ""
	if m.CI {
		tilde = "~"
	}
	if p, ok := wildcardPattern(m); ok {
		if m.CI {
			return left + " : " + quote(p), nil
		}
		return left + " like " + quote(p), nil
	}
	switch m.Kind {
	case plan.Contains, plan.Prefix, plan.Suffix:
		// The functions take their text as it is, also "*" and "?".
		subject, _, no := w.value(m.X)
		if no != nil {
			return "", no
		}
		pattern, _, no := w.value(m.Pattern)
		if no != nil {
			return "", no
		}
		return substringFunctions[m.Kind] + tilde + "(" + subject + ", " + pattern + ")", nil
	case plan.Glob:
		return "", emit.No(plan.NoEquivalent, whatWildcard)
	}
	lit, ok := m.Pattern.(*plan.Lit)
	if !ok || lit.Kind != plan.String {
		return "", emit.No(plan.NoEquivalent, string(m.Kind))
	}
	switch m.Kind {
	case plan.CIDR:
		subject, _, no := w.value(m.X)
		return cidrCall + "(" + subject + ", " + quote(lit.Text) + ")", no
	case plan.Regex:
		pattern := lit.Text
		if m.Flavor != plan.EQL || !m.Full {
			var caseless, ok bool
			if pattern, caseless, ok = w.regex(m, pattern); !ok {
				return "", emit.No(plan.NoEquivalent, "regex-syntax")
			}
			if caseless {
				tilde = "~"
			}
		}
		return left + " regex" + tilde + " " + quote(pattern), nil
	case plan.Term, plan.TermPrefix, plan.TermSuffix:
		return left + " regex" + tilde + " " + quote(w.term(m, lit.Text)), nil
	}
	return "", emit.No(plan.NotMapped, string(m.Kind))
}
