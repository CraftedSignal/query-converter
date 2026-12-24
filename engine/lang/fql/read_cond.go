package fql

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// value is one scalar operand as written.
type value struct {
	plan.Span
	quote byte   // 0 for a bare value
	body  string // the source text, without the quotes of a string
}

type operand struct {
	list  bool
	items []value
}

// The classes of operators. An operator ending in a negation is in negations.
var (
	equality  = map[string]bool{":": true, "=": true, ":!": true, "!:": true, "!=": true}
	wildcard  = map[string]bool{":*": true, ":~*": true, ":~*!": true}
	textMatch = map[string]bool{":~": true, "~": true, ":!~": true, "!~": true}
	ordering  = map[string]plan.CmpOp{":>": plan.Gt, ">": plan.Gt, ":>=": plan.Ge, ">=": plan.Ge, ":<": plan.Lt, "<": plan.Lt, ":<=": plan.Le, "<=": plan.Le}
	negations = map[string]bool{":!": true, "!:": true, "!=": true, ":!~": true, "!~": true, ":~*!": true}
)

var (
	intPattern   = regexp.MustCompile(`^[+-]?[0-9]+$`)
	floatPattern = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	timePattern  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}([T ][0-9]{2}:[0-9]{2}(:[0-9]{2}(\.[0-9]+)?)?(Z|[+-][0-9]{2}:?[0-9]{2})?)?$`)
	// relativeTime is "now", "now-15d"; other now-expressions use units or
	// signs the model has no literal for.
	relativeTime = regexp.MustCompile(`^now(?:-([0-9]+(?:ms|s|m|h|d|w)))?$`)
	nowExpr      = regexp.MustCompile(`^now[+-][0-9]+[A-Za-z]+$`)
)

const questionNote = "\"?\" is read as the character itself: the FQL reference names \"*\" as the only wildcard."

// The two readings of a "*": as any text, and under ":" as a wildcard at all.
const (
	anyTextRead = "\"*\" is read as any text, also none; the FQL reference says it matches one or more characters, so a value that is exactly the fixed text may not match."
	colonRead   = anyTextRead + " Whether it is a wildcard in a value of \":\" also depends on the Falcon endpoint."
)

// condition reads "property operator value"; from is the index of the leading
// "!" when bang is set, else of the property.
func (r *reader) condition(from int, bang bool) plan.Truth {
	at := r.operatorAt()
	name := r.src[r.peek().start:r.tokens[at].start]
	nameSpan := plan.Span{Start: r.peek().start, End: r.tokens[at].start}
	if !propertyPath.MatchString(name) {
		return r.fail()
	}
	r.pos = at
	op := r.operator()
	rhs, ok := r.operand(wildcard[op])
	if !ok || r.failed {
		return r.fail()
	}
	span := r.since(from)
	field := &plan.Field{Span: nameSpan, Name: name}

	truth, what := r.test(field, op, rhs, span)
	if what != "" {
		// The text holds the operator and the "!", so neither negates again.
		return r.kept(span, what)
	}
	for _, v := range rhs.items {
		if strings.Contains(v.body, "?") {
			r.note(span, "assumed-definition", questionNote)
			break
		}
	}
	if negations[op] {
		truth = negate(truth, span)
	}
	if bang {
		truth = negate(truth, span)
	}
	return truth
}

// operator reads the operator at the current position. Classic FQL writes a
// second operator after the property's colon.
func (r *reader) operator() string {
	first := r.peek()
	r.pos++
	op := first.text
	if op != ":" {
		return op
	}
	t := r.peek()
	switch t.text {
	case "!", ">", ">=", "<", "<=", "!~":
		r.pos++
		return op + t.text
	case "~":
		r.pos++
		op += t.text
		// ~* and ~*! only when every byte and the quoted value touch.
		if r.touching(t, "*") {
			star := r.peek()
			r.pos++
			switch next := r.peek(); {
			case next.kind == tokString && next.start == star.end:
				return op + "*"
			case r.touching(star, "!") && r.pos+1 < len(r.tokens) && r.tokens[r.pos+1].kind == tokString && r.tokens[r.pos+1].start == next.end:
				r.pos++
				return op + "*!"
			}
			r.pos--
		}
	case "*":
		if next := r.pos + 1; next < len(r.tokens) && r.tokens[next].kind == tokString && r.tokens[next].start == t.end {
			r.pos++
			return op + "*"
		}
	}
	return op
}

func (r *reader) touching(before token, text string) bool {
	t := r.peek()
	return t.text == text && t.start == before.end
}

// operand reads a scalar or a bracketed list. Lists are not defined for the
// wildcard operators.
func (r *reader) operand(wild bool) (operand, bool) {
	if r.peek().text != "[" {
		v, ok := r.scalar()
		return operand{items: []value{v}}, ok
	}
	r.pos++
	out := operand{list: true}
	for r.peek().text != "]" {
		v, ok := r.scalar()
		if !ok {
			return out, false
		}
		out.items = append(out.items, v)
		if r.peek().text == "," {
			r.pos++
			if r.peek().text == "]" {
				return out, false
			}
		} else if r.peek().text != "]" {
			return out, false
		}
	}
	r.pos++
	return out, !wild
}

func (r *reader) scalar() (value, bool) {
	t := r.peek()
	span := plan.Span{Start: t.start, End: t.end}
	switch {
	case t.kind == tokString:
		r.pos++
		return value{Span: span, quote: t.text[0], body: t.text[1 : len(t.text)-1]}, true
	case t.kind == tokWord:
		r.pos++
		// A "*" touching a string here is a misplaced wildcard hint.
		misplaced := t.text == "*" && r.peek().kind == tokString && r.peek().start == t.end
		return value{Span: span, body: t.text}, !misplaced && !smartQuoted(t.text)
	case t.text == "+" && r.pos+1 < len(r.tokens):
		if n := r.tokens[r.pos+1]; n.start == t.end && floatPattern.MatchString("+"+n.text) {
			r.pos += 2
			return value{Span: plan.Span{Start: t.start, End: n.end}, body: "+" + n.text}, true
		}
	}
	return value{}, false
}

func smartQuoted(word string) bool {
	first, _ := utf8.DecodeRuneInString(word)
	return strings.ContainsRune("\u2018\u2019\u201c\u201d", first)
}

// test builds the positive test of an operator. what names the construct when
// the model cannot say it.
func (r *reader) test(field *plan.Field, op string, rhs operand, span plan.Span) (plan.Truth, string) {
	if rhs.list && len(rhs.items) == 0 {
		return plan.Truth{}, "empty-list"
	}
	switch {
	case equality[op] && rhs.list:
		return r.exactList(field, rhs.items, span), ""
	case equality[op]:
		return r.pattern(field, rhs.items[0], false, false, span), ""
	case wildcard[op]:
		return r.pattern(field, rhs.items[0], true, op != ":*", span), ""
	case textMatch[op]:
		tests := make([]plan.Truth, len(rhs.items))
		for i, v := range rhs.items {
			text, ok := words(v)
			if !ok {
				return plan.Truth{}, "text-match"
			}
			tests[i] = strict(&plan.Match{Span: span, Kind: plan.Term, X: field, Pattern: &plan.Lit{Span: v.Span, Kind: plan.String, Text: text}, CI: true}, span)
		}
		r.note(span, "term-match", "FQL text match ignores case and compares words; it is read as a whole-term test, which keeps punctuation between the words as written.")
		if len(tests) == 1 {
			return tests[0], ""
		}
		return spanned(plan.TOr(tests...), span), ""
	}
	cmp, ok := ordering[op]
	if !ok || rhs.list {
		return plan.Truth{}, "comparison"
	}
	right, what := orderOperand(rhs.items[0])
	if what != "" {
		return plan.Truth{}, what
	}
	return strict(&plan.Cmp{Span: span, Op: cmp, L: field, R: right}, span), ""
}

// words returns the text of a text-match operand that a term test can say: it
// starts and ends with a letter or digit and holds no "*". The text match
// ignores other punctuation at the ends, which a term test would require.
func words(v value) (string, bool) {
	if v.quote == 0 && v.body == "null" {
		return "", false
	}
	text := unescape(v)
	return text, textMatches(plan.Str(text))
}

// literal types a scalar that is not a pattern.
func literal(v value) *plan.Lit {
	lit := &plan.Lit{Span: v.Span, Kind: plan.String, Text: v.body}
	switch {
	case v.quote != 0:
		lit.Text = unescape(v)
	case v.body == "null":
		lit.Kind, lit.Text = plan.Null, ""
	case v.body == "true" || v.body == "false":
		lit.Kind = plan.Bool
	case intPattern.MatchString(v.body):
		lit.Kind = plan.Int
	case floatPattern.MatchString(v.body):
		lit.Kind = plan.Float
	}
	return lit
}

// unescape decodes a value as fql-parser does: only the quote and the
// backslash are escapes, so that Windows paths stay as written.
func unescape(v value) string {
	if v.quote == 0 {
		return v.body
	}
	var b strings.Builder
	for i := 0; i < len(v.body); i++ {
		if v.body[i] == '\\' && i+1 < len(v.body) && (v.body[i+1] == '\\' || v.body[i+1] == v.quote) {
			i++
		}
		b.WriteByte(v.body[i])
	}
	return b.String()
}

// exactList reads "[a, b]": the property equals one of the values exactly. A
// "*" inside brackets is not a wildcard.
func (r *reader) exactList(field *plan.Field, items []value, span plan.Span) plan.Truth {
	var lits []plan.Expr
	var null *value
	for i := range items {
		lit := literal(items[i])
		if lit.Kind == plan.Null {
			null = &items[i]
			continue
		}
		if lit.Kind == plan.String && strings.Contains(lit.Text, "*") {
			r.note(span, "assumed-definition", "A \"*\" inside brackets is read as a literal character, because FQL brackets ask for an exact match.")
		}
		lits = append(lits, lit)
	}
	var tests []plan.Truth
	switch len(lits) {
	case 0:
	case 1:
		tests = append(tests, strict(&plan.Cmp{Span: span, Op: plan.Eq, L: field, R: lits[0]}, span))
	default:
		tests = append(tests, strict(&plan.In{Span: span, X: field, Items: lits}, span))
	}
	if null != nil {
		tests = append(tests, known(&plan.IsNull{Span: span, X: field}, span))
	}
	if len(tests) == 1 {
		return tests[0]
	}
	return spanned(plan.TOr(tests...), span)
}

// pattern reads a scalar in which "*" is any run of characters. With star set
// the operator is a wildcard operator (":*", ":~*"); ci is set for ":~*", which
// ignores case.
func (r *reader) pattern(field *plan.Field, v value, star, ci bool, span plan.Span) plan.Truth {
	if v.quote == 0 && literal(v).Kind == plan.Null {
		return known(&plan.IsNull{Span: span, X: field}, span)
	}
	tokens, wild := glob(v)
	if !wild {
		lit := literal(v)
		if lit.Kind == plan.String {
			lit.Text = ""
			if len(tokens) > 0 {
				lit.Text = tokens[0].Lit
			}
		}
		return strict(&plan.Cmp{Span: span, Op: plan.Eq, L: field, R: lit, CI: ci && lit.Kind == plan.String}, span)
	}
	// A "*" alone asks for a value, under any operator.
	if star || len(tokens) == 1 && tokens[0].Any {
		r.note(span, "assumed-definition", anyTextRead)
	} else {
		r.note(span, "assumed-definition", colonRead)
	}
	if len(tokens) == 1 && tokens[0].Any {
		return known(&plan.Not{Span: span, X: &plan.IsNull{Span: span, X: field}}, span)
	}
	match := &plan.Match{Span: span, X: field, CI: ci}
	leading, trailing := tokens[0].Any, tokens[len(tokens)-1].Any
	body := tokens
	if leading {
		body = body[1:]
	}
	if trailing {
		body = body[:len(body)-1]
	}
	if len(body) == 1 && !body[0].Any {
		switch {
		case leading && trailing:
			match.Kind = plan.Contains
		case leading:
			match.Kind = plan.Suffix
		default:
			match.Kind = plan.Prefix
		}
		match.Pattern = &plan.Lit{Span: v.Span, Kind: plan.String, Text: body[0].Lit}
	} else {
		match.Kind, match.Glob = plan.Glob, tokens
	}
	return strict(match, span)
}

// glob splits a value into wildcard tokens. "\*" and "\?" are the literal
// characters; a backslash before anything else but the quote and a backslash
// stays. wild reports whether a wildcard occurs.
func glob(v value) (tokens []plan.GlobTok, wild bool) {
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			tokens = append(tokens, plan.GlobTok{Lit: text.String()})
			text.Reset()
		}
	}
	for i := 0; i < len(v.body); i++ {
		c := v.body[i]
		switch {
		case c == '\\' && i+1 < len(v.body) && strings.IndexByte(`\*?`, v.body[i+1]) >= 0, c == '\\' && i+1 < len(v.body) && v.body[i+1] == v.quote:
			i++
			text.WriteByte(v.body[i])
		case c == '*':
			flush()
			if len(tokens) == 0 || !tokens[len(tokens)-1].Any {
				tokens = append(tokens, plan.GlobTok{Any: true})
			}
			wild = true
		default:
			text.WriteByte(c)
		}
	}
	flush()
	return tokens, wild
}

// orderOperand types the right side of >, >=, < and <=, where a quoted string
// can be a timestamp or a time relative to now.
func orderOperand(v value) (plan.Expr, string) {
	lit := literal(v)
	if lit.Kind == plan.Null || lit.Kind == plan.Bool {
		return nil, "comparison"
	}
	if lit.Kind != plan.String {
		return lit, ""
	}
	if m := relativeTime.FindStringSubmatch(lit.Text); m != nil {
		if m[1] == "" {
			return &plan.Call{Span: v.Span, Fn: plan.FnNow, Native: "now", Lang: plan.FQL}, ""
		}
		span := &plan.Lit{Span: v.Span, Kind: plan.Duration, Text: m[1]}
		return &plan.Call{Span: v.Span, Fn: plan.FnAgo, Native: "now", Lang: plan.FQL, Args: []plan.Expr{span}}, ""
	}
	switch {
	case nowExpr.MatchString(lit.Text):
		return nil, "relative-time"
	case timePattern.MatchString(lit.Text):
		lit.Kind = plan.Time
	case strings.Contains(lit.Text, "*"):
		return nil, "comparison"
	}
	return lit, ""
}

func (r *reader) note(span plan.Span, code, message string) {
	r.notes = append(r.notes, plan.Note{Code: code, Message: message, Span: span})
}

// kept is a condition that stays as text.
func (r *reader) kept(span plan.Span, what string) plan.Truth {
	return known(&plan.OpaqueExpr{Span: span, Lang: plan.FQL, Text: r.src[span.Start:span.End], Reason: plan.NotMapped, What: what}, span)
}

// strict is a comparison: unknown on a missing property, so its negation is
// true only when the property is there.
func strict(t plan.Expr, span plan.Span) plan.Truth {
	return plan.Truth{T: t, F: &plan.Not{Span: span, X: t, Strict: true}}
}

// known is a test that is never unknown (null and presence tests).
func known(t plan.Expr, span plan.Span) plan.Truth {
	truth := plan.Known(t)
	if n, ok := truth.F.(*plan.Not); ok && n.Span.Empty() {
		n.Span = span
	}
	return truth
}

func negate(t plan.Truth, span plan.Span) plan.Truth {
	if t.T == nil {
		return t
	}
	return spanned(plan.TNot(t), span)
}

// spanned gives the And and Or nodes a reading made their span.
func spanned(t plan.Truth, span plan.Span) plan.Truth {
	for _, e := range []plan.Expr{t.T, t.F} {
		switch x := e.(type) {
		case *plan.And:
			if x.Span.Empty() {
				x.Span = span
			}
		case *plan.Or:
			if x.Span.Empty() {
				x.Span = span
			}
		}
	}
	return t
}
