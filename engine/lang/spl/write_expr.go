package spl

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Binding strength of the pieces of an expression.
const (
	bindOr = iota + 1
	bindAnd
	bindNot
	bindCompare
	bindSum
	bindProduct
	bindAtom
)

type piece struct {
	text string
	bind int
	// alts are the alternatives of an OR.
	alts []string
}

// alternatives joins the pieces of an OR, each said once.
func alternatives(alts []string) piece {
	seen := map[string]bool{}
	kept := alts[:0]
	for _, alt := range alts {
		if !seen[alt] {
			seen[alt] = true
			kept = append(kept, alt)
		}
	}
	// The tests for a missing value come first: which of the alternatives
	// needed one does not show in a reading.
	slices.SortStableFunc(kept, func(a, b string) int {
		switch x, y := guard(a), guard(b); {
		case x && y:
			return strings.Compare(a, b)
		case x:
			return -1
		case y:
			return 1
		}
		return 0
	})
	if len(kept) == 1 {
		// Each comes bracketed as far as a NOT needs, so one alone needs no
		// more.
		return piece{text: kept[0], bind: bindNot}
	}
	return piece{text: strings.Join(kept, " OR "), bind: bindOr, alts: kept}
}

// guard reports an alternative that only asks for a missing value.
func guard(alt string) bool {
	return strings.HasPrefix(alt, "isnull(") && strings.Count(alt, "(") == 1 && strings.HasSuffix(alt, ")")
}

// at returns the text, in parentheses when it binds weaker than min.
func (x piece) at(min int) string {
	if x.bind < min {
		return "(" + x.text + ")"
	}
	return x.text
}

func atomic(text string) piece { return piece{text: text, bind: bindAtom} }

// condition writes e as the condition of where, if and case.
func (p *printer) condition(e plan.Expr) (string, *emit.Cannot) {
	x, no := p.test(plan.Simplify(e))
	return x.text, no
}

// test writes a boolean expression. SPL compares case-sensitively here and a
// comparison with a missing value is unknown.
func (p *printer) test(e plan.Expr) (piece, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.And:
		return p.conjunction(x.Items)
	case *plan.Or:
		var parts []string
		for _, item := range x.Items {
			t, no := p.test(item)
			if no != nil {
				return t, no
			}
			// An AND inside an OR is bracketed for the reader's sake; an
			// OR inside it needs no brackets.
			if t.bind == bindOr && len(t.alts) > 0 {
				parts = append(parts, t.alts...)
				continue
			}
			parts = append(parts, t.at(bindNot))
		}
		return alternatives(parts), nil
	case *plan.Not:
		return p.negation(x)
	case *plan.IsNull:
		v, no := p.value(x.X)
		return atomic("isnull(" + v.text + ")"), no
	case *plan.IsEmpty:
		v, no := p.value(x.X)
		return alternatives([]string{"isnull(" + v.text + ")", v.at(bindSum) + ` = ""`}), no
	case *plan.Cmp:
		return p.compare(x, false)
	case *plan.Match:
		return p.match(x)
	case *plan.In:
		return p.member(x)
	case *plan.Lit:
		if x.Kind == plan.Bool {
			return atomic(x.Text + "()"), nil
		}
	case *plan.Field:
		return piece{text: reference(x.Name) + ` = "true"`, bind: bindCompare}, nil
	case *plan.Call, *plan.OpaqueExpr:
		return p.value(x)
	case *plan.InQuery:
		if p.inside != nil {
			no := p.inside
			p.inside = nil
			return piece{}, no
		}
		return piece{}, emit.No(plan.NotMapped, "subsearch")
	}
	return piece{}, emit.No(plan.NotMapped, "condition")
}

// operands returns the values a test reads, literals left out.
func operands(e plan.Expr) []plan.Expr {
	var all []plan.Expr
	switch x := e.(type) {
	case *plan.Cmp:
		all = []plan.Expr{x.L, x.R}
	case *plan.Match:
		all = []plan.Expr{x.X, x.Pattern}
	case *plan.In:
		all = append([]plan.Expr{x.X}, x.Items...)
	default:
		all = []plan.Expr{e}
	}
	var out []plan.Expr
	for _, o := range all {
		switch o.(type) {
		case nil, *plan.Lit:
		default:
			out = append(out, o)
		}
	}
	return out
}

func allTotal(items []plan.Expr) bool {
	for _, item := range items {
		switch item.(type) {
		case *plan.AnyField, *plan.EventTime, *plan.OpaqueExpr:
		default:
			if !total(item) {
				return false
			}
		}
	}
	return true
}

// guarded returns the operand whose presence e requires: e is not(isnull(x)).
func guarded(e plan.Expr) (plan.Expr, bool) {
	if n, ok := e.(*plan.Not); ok && !n.Strict {
		if null, ok := n.X.(*plan.IsNull); ok {
			return null.X, true
		}
	}
	return nil, false
}

// conjunction writes the items of an AND. A plain negation of a computed
// value beside the guards for that value is SPL's own negation, which is
// false without the value, so the guards are not written.
func (p *printer) conjunction(items []plan.Expr) (piece, *emit.Cannot) {
	items = guardedOnce(items)
	guards := map[string]int{}
	for i, item := range items {
		if x, ok := guarded(item); ok {
			guards[plan.DumpExpr(x)] = i
		}
	}
	strict, dropped := map[int]bool{}, map[int]bool{}
	for i, item := range items {
		n, ok := item.(*plan.Not)
		if !ok || n.Strict {
			continue
		}
		read := operands(n.X)
		if len(read) == 0 || allTotal(read) {
			continue
		}
		covered := true
		for _, o := range read {
			_, ok := guards[plan.DumpExpr(o)]
			covered = covered && ok
		}
		if covered {
			strict[i] = true
			for _, o := range read {
				dropped[guards[plan.DumpExpr(o)]] = true
			}
		}
	}
	var parts []string
	for i, item := range items {
		if dropped[i] {
			continue
		}
		var t piece
		var no *emit.Cannot
		if strict[i] {
			t, no = p.unmet(item.(*plan.Not).X)
		} else {
			t, no = p.test(item)
		}
		if no != nil {
			return t, no
		}
		// A test that is itself a conjunction joins this one test by test.
		if t.bind == bindAnd && len(t.alts) > 0 {
			parts = append(parts, t.alts...)
			continue
		}
		parts = append(parts, t.at(bindAnd+boolInt(t.bind == bindOr)))
	}
	parts = onceEach(parts)
	if len(parts) == 1 {
		return piece{text: parts[0], bind: bindAtom}, nil
	}
	return piece{text: strings.Join(parts, " AND "), bind: bindAnd, alts: parts}, nil
}

// onceEach drops from a conjunction what a reading of it drops: a test written a
// second time, and the test that a field is there beside its comparison with a
// text, which only a field with a value passes.
func onceEach(parts []string) []string {
	var out []string
next:
	for _, part := range parts {
		name, asks := strings.CutPrefix(part, "isnotnull(")
		name = strings.TrimSuffix(name, ")")
		for _, other := range parts {
			if asks && strings.HasPrefix(other, name+` = "`) {
				continue next
			}
		}
		if !slices.Contains(out, part) {
			out = append(out, part)
		}
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// unmet writes where's negation of a test: true when the test is false, and
// unknown when a value is missing.
func (p *printer) unmet(e plan.Expr) (piece, *emit.Cannot) {
	if c, ok := e.(*plan.Cmp); ok && c.Op == plan.Eq {
		return p.compare(c, true)
	}
	if f, ok := e.(*plan.Field); ok {
		return piece{text: reference(f.Name) + ` != "true"`, bind: bindCompare}, nil
	}
	t, no := p.test(e)
	return piece{text: "NOT " + t.at(bindCompare), bind: bindNot}, no
}

func (p *printer) negation(n *plan.Not) (piece, *emit.Cannot) {
	switch x := n.X.(type) {
	case *plan.IsNull:
		v, no := p.value(x.X)
		return atomic("isnotnull(" + v.text + ")"), no
	case *plan.IsEmpty:
		v, no := p.value(x.X)
		return piece{text: v.at(bindSum) + ` != ""`, bind: bindCompare}, no
	case *plan.And, *plan.Or:
		if !n.Strict {
			return p.test(plan.NNF(n))
		}
		return piece{}, emit.No(plan.NotMapped, "negation")
	}
	if c, ok := n.X.(*plan.Call); ok && c.Fn == plan.FnArrayHas && !n.Strict {
		// A search that finds nothing has no value.
		t, no := p.condition(n.X)
		if rest, found := strings.CutPrefix(t, "isnotnull("); found && no == nil {
			return atomic("isnull(" + rest), nil
		}
	}
	read := operands(n.X)
	if !allTotal(read) {
		// if() takes an unknown test as false, so this is the plain negation.
		t, no := p.condition(n.X)
		if no != nil {
			return piece{}, no
		}
		out := piece{text: "if(" + t + ", 1, 0) = 0", bind: bindCompare}
		if !n.Strict {
			return out, nil
		}
		var parts []string
		for _, name := range plan.Reads(n.X) {
			parts = append(parts, "isnotnull("+reference(name)+")")
		}
		parts = append(parts, out.text)
		return piece{text: strings.Join(parts, " AND "), bind: bindAnd, alts: parts}, nil
	}
	t, no := p.unmet(n.X)
	if no != nil || n.Strict {
		return t, no
	}
	var parts []string
	for _, name := range plan.Reads(n.X) {
		if !p.present(name) {
			parts = append(parts, "isnull("+reference(name)+")")
		}
	}
	if len(parts) == 0 {
		return t, nil
	}
	if t.bind == bindOr && len(t.alts) > 0 {
		return alternatives(append(parts, t.alts...)), nil
	}
	return alternatives(append(parts, t.text)), nil
}

// folded writes an operand of a test that ignores case.
func (p *printer) folded(e plan.Expr) (piece, *emit.Cannot) {
	if l, ok := e.(*plan.Lit); ok && l.Kind == plan.String {
		return atomic(quote(strings.ToLower(l.Text))), nil
	}
	if c, ok := e.(*plan.Call); ok && c.Fn == plan.FnLower {
		return p.value(e)
	}
	v, no := p.value(e)
	return atomic("lower(" + v.text + ")"), no
}

func (p *printer) compare(c *plan.Cmp, negated bool) (piece, *emit.Cannot) {
	write := p.value
	if c.CI && c.Op == plan.Eq {
		write = p.folded
	}
	left, right := c.L, c.R
	if n, ok := p.elapsed(left, right); ok {
		right = n
	} else if n, ok := p.elapsed(right, left); ok {
		left = n
	}
	l, no := write(left)
	if no != nil {
		return l, no
	}
	r, no := write(right)
	if no != nil {
		return r, no
	}
	sign := "="
	switch {
	case c.Op != plan.Eq:
		sign = orderSigns[c.Op]
	case negated:
		sign = "!="
	}
	return piece{text: l.at(bindSum) + " " + sign + " " + r.at(bindSum), bind: bindCompare}, nil
}

// elapsed gives a timespan compared with the difference of two times as the
// number of seconds eval gets from subtracting them.
func (p *printer) elapsed(difference, span plan.Expr) (plan.Expr, bool) {
	sign := ""
	if l, lit := span.(*plan.Lit); lit && l.Kind == plan.Duration && strings.HasPrefix(l.Text, "-") {
		positive := *l
		positive.Text, sign, span = l.Text[1:], "-", &positive
	}
	n, ok := seconds(span)
	if l, lit := span.(*plan.Lit); lit && l.Kind == plan.Duration && zeroSpan.MatchString(l.Text) {
		n, ok = 0, true
	}
	if !ok || !p.subtracted(difference) {
		return nil, false
	}
	if p.foreign() {
		p.note(span.Pos(), "time-format", "The times are subtracted as epoch seconds, which a time held as text is not.")
	}
	return &plan.Lit{Span: span.Pos(), Kind: plan.Int, Text: sign + strconv.Itoa(n)}, true
}

var zeroSpan = regexp.MustCompile(`^0+[smhdw]$`)

// subtraction reports the difference of two values, or its size.
func subtraction(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Call:
		if x.Fn == "" && strings.EqualFold(x.Native, "dayofweek") {
			return true
		}
	}
	switch x := e.(type) {
	case *plan.Arith:
		_, span := x.R.(*plan.Lit)
		return x.Op == "-" && !span
	case *plan.Call:
		return x.Fn == plan.FnAbs && len(x.Args) == 1 && subtraction(x.Args[0])
	}
	return false
}

// subtracted reports the difference of two times, or a field an earlier step
// set to one.
func (p *printer) subtracted(e plan.Expr) bool {
	f, field := e.(*plan.Field)
	if !field {
		return subtraction(e)
	}
	for i := p.at - 1; i >= 0 && i < len(p.stages); i-- {
		if x, ok := p.stages[i].(*plan.Extend); ok {
			for _, set := range x.Sets {
				if set.Name == f.Name {
					return subtraction(set.Value)
				}
			}
		}
	}
	return false
}

// likeText writes wildcard tokens as a LIKE pattern. ok is false when the
// reader could not tell the literal backslashes apart.
func likeText(toks []plan.GlobTok) (string, bool) {
	var b strings.Builder
	for _, t := range toks {
		switch {
		case t.Any:
			b.WriteByte('%')
		case t.One:
			b.WriteByte('_')
		default:
			b.WriteString(strings.NewReplacer(`%`, `\%`, `_`, `\_`).Replace(t.Lit))
		}
	}
	read, ok := likePattern(b.String())
	return b.String(), ok && sameTokens(read, toks)
}

func sameTokens(a, b []plan.GlobTok) bool {
	join := func(toks []plan.GlobTok) string {
		var s strings.Builder
		for _, t := range toks {
			switch {
			case t.Any:
				s.WriteString("\x00*")
			case t.One:
				s.WriteString("\x00?")
			default:
				s.WriteString(t.Lit)
			}
		}
		return s.String()
	}
	return join(a) == join(b)
}

// globRegex writes wildcard tokens as an anchored regular expression.
func globRegex(toks []plan.GlobTok) string {
	var b strings.Builder
	b.WriteString("(?s)^")
	for _, t := range toks {
		switch {
		case t.Any:
			b.WriteString(".*")
		case t.One:
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(t.Lit))
		}
	}
	return b.String() + "$"
}

const notTerm = "[^0-9A-Za-z]"

// lucene are characters that only an EQL-style regular expression reads as
// operators.
const lucene = plan.LuceneOperators

func (p *printer) match(m *plan.Match) (piece, *emit.Cannot) {
	subject := m.X
	if _, anyField := subject.(*plan.AnyField); anyField {
		subject = plan.F(rawField)
	}
	if m.Kind == plan.CIDR {
		x, no := p.value(subject)
		if no != nil {
			return x, no
		}
		network, no := p.value(m.Pattern)
		return atomic("cidrmatch(" + network.text + ", " + x.text + ")"), no
	}
	regex := func(x piece, pattern string, ci bool) piece {
		if ci && !strings.HasPrefix(pattern, "(?i)") {
			pattern = "(?i)" + pattern
		}
		return atomic("match(" + x.text + ", " + quote(pattern) + ")")
	}
	x, no := p.value(subject)
	if no != nil {
		return x, no
	}
	lit, isLit := m.Pattern.(*plan.Lit)
	// Every text starts with, ends with and holds the empty one.
	if isLit && lit.Kind == plan.String && lit.Text == "" && (m.Kind == plan.Prefix || m.Kind == plan.Suffix || m.Kind == plan.Contains) {
		return atomic("isnotnull(" + x.text + ")"), nil
	}
	if around, ok := fieldPatterns[m.Kind]; ok && !isLit {
		return p.fieldMatch(x, m, around[0], around[1])
	}
	switch m.Kind {
	case plan.Regex:
		if !isLit {
			v, no := p.value(m.Pattern)
			if m.CI || m.Full {
				return v, emit.No(plan.NotMapped, "regex")
			}
			return atomic("match(" + x.text + ", " + v.text + ")"), no
		}
		pattern := lit.Text
		if m.Full {
			pattern = "^(?:" + pattern + ")$"
		}
		// The dot of an EQL expression also stands for a line break.
		if m.Flavor == plan.EQL && !strings.HasPrefix(pattern, "(?s)") {
			pattern = "(?s)" + pattern
		}
		if m.Flavor == plan.EQL && strings.ContainsAny(lit.Text, lucene) {
			p.note(m.Span, "regex-dialect", "The expression uses characters that SPL reads literally.")
		}
		return regex(x, pattern, m.CI), nil
	case plan.Term, plan.TermPrefix, plan.TermSuffix:
		if !isLit {
			return x, emit.No(plan.NotMapped, "term")
		}
		pattern := regexp.QuoteMeta(lit.Text)
		if m.Kind != plan.TermSuffix {
			pattern = "(^|" + notTerm + ")" + pattern
		}
		if m.Kind != plan.TermPrefix {
			pattern += "($|" + notTerm + ")"
		}
		return regex(x, pattern, m.CI), nil
	}
	toks, ok := tokens(m)
	if !ok {
		return x, emit.No(plan.NotMapped, "match")
	}
	pattern, ok := likeText(toks)
	if !ok {
		return regex(x, globRegex(toks), m.CI), nil
	}
	if m.CI {
		if x, no = p.folded(subject); no != nil {
			return x, no
		}
	}
	return atomic("like(" + x.text + ", " + quote(pattern) + ")"), nil
}

func (p *printer) member(x *plan.In) (piece, *emit.Cannot) {
	if len(x.Items) == 0 {
		return atomic("false()"), nil
	}
	write := p.value
	if x.CI {
		write = p.folded
	}
	v, no := write(x.X)
	if no != nil {
		return v, no
	}
	items := make([]string, len(x.Items))
	for i, item := range x.Items {
		t, no := write(item)
		if no != nil {
			return t, no
		}
		items[i] = t.text
	}
	return piece{text: v.at(bindSum) + " IN (" + strings.Join(items, ", ") + ")", bind: bindCompare}, nil
}

var arithBind = map[string]int{"+": bindSum, "-": bindSum, "*": bindProduct, "/": bindProduct, "%": bindProduct}

// value writes an expression that has a value.
func (p *printer) value(e plan.Expr) (piece, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.Field:
		return atomic(reference(x.Name)), nil
	case *plan.EventTime:
		return atomic(timeField), nil
	case *plan.AnyField:
		return atomic("_raw"), nil
	case *plan.Lit:
		return p.literal(x)
	case *plan.Arith:
		bind := arithBind[x.Op]
		if bind == 0 {
			return piece{}, emit.No(plan.NotMapped, "arithmetic")
		}
		// A difference of times is a number of seconds, so a timespan
		// divides it as the number of its seconds.
		if n, ok := seconds(x.R); ok && x.Op == "/" && p.subtracted(x.L) {
			return p.value(&plan.Arith{Span: x.Span, Op: "/", L: x.L, R: &plan.Lit{Span: x.Span, Kind: plan.Int, Text: strconv.Itoa(n)}})
		}
		if shifted, ok := shift(x); ok {
			x = shifted
		}
		// A number of spans is that many times the seconds of one.
		if n, ok := seconds(x.R); ok && x.Op == "*" {
			x = &plan.Arith{Span: x.Span, Op: x.Op, L: x.L, R: &plan.Lit{Span: x.Span, Kind: plan.Int, Text: strconv.Itoa(n)}}
		}
		if d, ok := x.R.(*plan.Lit); ok && d.Kind == plan.Duration {
			if !relativeUnit.MatchString(d.Text) || x.Op != "+" && x.Op != "-" {
				return piece{}, emit.No(plan.NotMapped, "duration")
			}
			base, no := p.value(x.L)
			return atomic("relative_time(" + base.text + ", " + quote(x.Op+d.Text) + ")"), no
		}
		if isConcat(x) {
			// eval joins two values with . when + would be read as that.
			return p.call(&plan.Call{Span: x.Span, Fn: plan.FnConcat, Args: []plan.Expr{x.L, x.R}})
		}
		l, no := p.value(x.L)
		if no != nil {
			return l, no
		}
		r, no := p.value(x.R)
		return piece{text: l.at(bind) + " " + x.Op + " " + r.at(bind+1), bind: bind}, no
	case *plan.Neg:
		v, no := p.value(x.X)
		text := v.at(bindAtom)
		if _, lit := x.X.(*plan.Lit); lit {
			text = "(" + text + ")"
		}
		return atomic("-" + text), no
	case *plan.Call:
		return p.call(x)
	case *plan.Index:
		return p.index(x)
	case *plan.OpaqueExpr:
		if x.Lang != plan.SPL {
			return piece{}, emit.No(x.Reason, x.What)
		}
		return atomic(x.Text), nil
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.Match, *plan.In, *plan.IsNull, *plan.IsEmpty:
		t, no := p.test(x)
		if no != nil || !p.foreign() {
			return t, no
		}
		// eval cannot assign a boolean.
		return atomic("if(" + t.text + `, "true", "false")`), nil
	case *plan.Star:
		return piece{}, emit.No(plan.NotMapped, "all-fields")
	case *plan.Scalar:
		return piece{}, emit.No(plan.NotMapped, "scalar")
	}
	return piece{}, emit.No(plan.NotMapped, "expression")
}

var timeText = regexp.MustCompile(`^([0-9]{4})(?:-([0-9]{1,2})-([0-9]{1,2})(?:[T ]([0-9]{1,2}):([0-9]{2})(?::([0-9]{2})(\.[0-9]+)?)?)?)?(Z)?$`)

// instant is a time literal taken apart. clock is "" for a date alone.
type instant struct{ year, month, day, clock, fraction, zone string }

func readInstant(text string) (instant, bool) {
	m := timeText.FindStringSubmatch(text)
	if m == nil {
		return instant{}, false
	}
	two := func(s, absent string) string {
		if s == "" {
			return absent
		}
		if len(s) == 1 {
			return "0" + s
		}
		return s
	}
	out := instant{year: m[1], month: two(m[2], "01"), day: two(m[3], "01"), zone: m[8], fraction: strings.TrimRight(m[7], "0")}
	if out.fraction == "." {
		out.fraction = ""
	}
	if m[4] != "" {
		out.clock = two(m[4], "") + ":" + m[5] + ":" + two(m[6], "00")
	}
	return out, true
}

func (p *printer) literal(l *plan.Lit) (piece, *emit.Cannot) {
	switch l.Kind {
	case plan.String:
		return atomic(quote(l.Text)), nil
	case plan.Int, plan.Float:
		if n, err := strconv.ParseUint(strings.TrimPrefix(l.Text, "0x"), 16, 63); err == nil && strings.HasPrefix(l.Text, "0x") {
			return atomic(strconv.FormatUint(n, 10)), nil
		}
		if text, ok := numberText(l); ok {
			return atomic(text), nil
		}
		return piece{}, emit.No(plan.NotMapped, "number")
	case plan.Bool:
		// A field holds numbers and strings only, so a truth value of
		// another language is its text. SPL's own is written as it was.
		if !p.foreign() {
			return atomic(l.Text + "()"), nil
		}
		return atomic(quote(l.Text)), nil
	case plan.Null:
		return atomic("null()"), nil
	case plan.Time:
		t, ok := readInstant(l.Text)
		if !ok {
			return piece{}, emit.No(plan.NotMapped, "time-literal")
		}
		text, format := t.year+"-"+t.month+"-"+t.day, "%Y-%m-%d"
		if t.clock != "" {
			text, format = text+"T"+t.clock, format+"T%H:%M:%S"
			if t.fraction != "" {
				text, format = text+t.fraction, format+".%N"
			}
		}
		if t.zone != "" {
			text, format = text+t.zone, format+"%Z"
		} else if p.foreign() {
			p.note(l.Span, "time-format", "SPL reads this time in the time zone of the user who searches.")
		}
		return atomic("strptime(" + quote(text) + ", " + quote(format) + ")"), nil
	case plan.Duration:
		// A timespan is the number of its seconds.
		if n, ok := secondsWritten(l); ok {
			if p.foreign() {
				p.note(l.Span, "time-format", "A timespan is written as its number of seconds.")
			}
			return atomic(strconv.Itoa(n)), nil
		}
	}
	return piece{}, emit.No(plan.NotMapped, "duration")
}

// jsonPath splits an index chain over parsed JSON, or over a field that
// holds JSON, into the input and the path.
func jsonPath(e plan.Expr) (input plan.Expr, path string, ok bool) {
	var parts []string
	named, attr := false, false
	joined := func() string { return strings.ReplaceAll(strings.Join(parts, "."), ".{", "{") }
	for {
		switch x := e.(type) {
		case *plan.Index:
			key, lit := x.Key.(*plan.Lit)
			switch {
			case lit && key.Kind == plan.String && plainKey(key.Text):
				parts, named = append([]string{key.Text}, parts...), true
			case lit && key.Kind == plan.String && strings.HasPrefix(key.Text, "@") && plainKey(key.Text[1:]):
				// An XML attribute is named with an @ symbol in an spath path.
				parts, named, attr = append([]string{"{" + key.Text + "}"}, parts...), true, true
			case lit && key.Kind == plan.Int && !strings.HasPrefix(key.Text, "-"):
				parts = append([]string{"{" + key.Text + "}"}, parts...)
			default:
				return nil, "", false
			}
			e = x.X
			continue
		case *plan.Call:
			if x.Fn == plan.FnParseJSON && len(x.Args) == 1 && named && (!attr || strings.EqualFold(x.Native, "spath")) {
				return x.Args[0], joined(), true
			}
		case *plan.Field:
			if named && !attr {
				return x, joined(), true
			}
		}
		return nil, "", false
	}
}

func (p *printer) index(x *plan.Index) (piece, *emit.Cannot) {
	// An exact extractor keeps its native spelling even for a plain literal
	// key, which jsonPath would otherwise normalize to json_extract.
	if parsed, ok := x.X.(*plan.Call); !p.foreign() && ok && parsed.Fn == plan.FnParseJSON && parsed.Native == "json_extract_exact" {
		return p.computedMember(x)
	}
	if c, ok := x.X.(*plan.Call); ok && kqlNamed(c, "split", 3) {
		if at, ok := intValue(x.Key); ok && at == 0 {
			v, _, no := p.kqlNative(c)
			return v, no
		}
	}
	if out, ok, no := p.xmlMember(x); ok {
		return out, no
	}
	if out, ok, no := p.literalMember(x); ok {
		return out, no
	}
	if out, ok, no := p.pathMember(x); ok {
		return out, no
	}
	if out, ok, no := p.urlMember(x); ok {
		return out, no
	}
	if input, path, ok := jsonPath(x); ok {
		if spathCall(x) {
			v, no := p.value(input)
			return atomic("spath(" + v.text + ", " + quote(path) + ")"), no
		}
		p.json(x.Span)
		v, no := p.value(input)
		return atomic("json_extract(" + v.text + ", " + quote(path) + ")"), no
	}
	// A member of one element of an array: take the element, then read it.
	if key, ok := x.Key.(*plan.Lit); ok && key.Kind == plan.String && plainKey(key.Text) {
		if at, ok := x.X.(*plan.Index); ok {
			if n, ok := at.Key.(*plan.Lit); ok && n.Kind == plan.Int && jsonText(at.X) {
				p.json(x.Span)
				v, no := p.value(at.X)
				return atomic("json_extract(" + v.text + ", " + quote("{"+n.Text+"}."+key.Text) + ")"), no
			}
		}
	}
	return p.computedMember(x)
}

// arrayItems is the function the items of an array of JSON text are taken out
// with. A reader records it on the parsed text it reads them from.
const arrayItems = "json_array_to_mv"

// stringMember handles the additional JSON bases that are safe only when the
// member is immediately converted to text. Kusto stringifies a missing or null
// member as empty text; SPL's tostring alone leaves it null.
func (p *printer) stringMember(c *plan.Call) (piece, bool, *emit.Cannot) {
	if c.Lang != plan.KQL || len(c.Args) != 1 {
		return piece{}, false, nil
	}
	x, ok := c.Args[0].(*plan.Index)
	if !ok || !stringMemberBase(x.X) {
		return piece{}, false, nil
	}
	key, stringKey, ok := stringMemberKey(x.Key)
	if !ok {
		return piece{}, false, nil
	}
	out, no := p.args([]plan.Expr{x.X, key})
	if no != nil {
		return piece{}, true, no
	}
	if stringKey {
		out[1] = stringOrEmpty(out[1])
	}
	p.json(x.Span)
	if stringKey {
		if _, literal := key.(*plan.Lit); !literal {
			p.note(x.Span, plan.NoteFunctionNuance, "SPL formats Boolean member keys as True/False; KQL uses true/false. Numeric, datetime, duration, array and object key formatting is not confirmed to match KQL.")
		}
	}
	if x.X.(*plan.Call).Fn == plan.FnCoalesce {
		p.note(x.Span, plan.NoteFunctionNuance, "SPL formats Boolean JSON members as True/False. Other non-string member conversion and formatting is not confirmed to match KQL.")
	}
	return atomic(stringOrEmpty("json_extract_exact(" + out[0] + ", " + out[1] + ")")), true, nil
}

func stringOrEmpty(value string) string { return "coalesce(tostring(" + value + "), \"\")" }

// stringMemberKey excludes composed text calls: their inner null-sensitive
// conversions are not repaired by wrapping only the final value. A field's
// literal member path has no computed key or call subtree to hide such a cast.
func stringMemberKey(e plan.Expr) (plan.Expr, bool, bool) {
	if isString(e) {
		return e, false, true
	}
	c, ok := e.(*plan.Call)
	if !ok || c.Lang != plan.KQL || c.Fn != plan.FnToString || len(c.Args) != 1 {
		return nil, false, false
	}
	value := c.Args[0]
	if literal, ok := value.(*plan.Lit); ok {
		return value, true, literal.Kind == plan.String || literal.Kind == plan.Null
	}
	for root := value; ; {
		switch x := root.(type) {
		case *plan.Field:
			return value, true, true
		case *plan.Index:
			if !isString(x.Key) {
				return nil, false, false
			}
			root = x.X
		default:
			return nil, false, false
		}
	}
}

// stringMemberBase deliberately excludes arbitrary dynamic values. A literal
// string/null bag cannot yield a Boolean or flatten a nested array, and the
// optional-column/null pair is exactly column_ifexists(name, dynamic(null)).
func stringMemberBase(e plan.Expr) bool {
	c, ok := e.(*plan.Call)
	if !ok {
		return false
	}
	switch c.Fn {
	case plan.FnBag:
		if len(c.Args) == 0 || len(c.Args)%2 != 0 {
			return false
		}
		seen := make(map[string]bool, len(c.Args)/2)
		for i := 0; i < len(c.Args); i += 2 {
			key, named := stringLit(c.Args[i])
			value, literal := c.Args[i+1].(*plan.Lit)
			if !named || seen[key] || !literal || value.Kind != plan.String && value.Kind != plan.Null {
				return false
			}
			seen[key] = true
		}
		return true
	case plan.FnCoalesce:
		if len(c.Args) == 2 {
			field, optional := c.Args[0].(*plan.Field)
			fallback, literal := c.Args[1].(*plan.Lit)
			return optional && field.Optional && literal && fallback.Kind == plan.Null
		}
	}
	return false
}

// computedMember writes a member whose key is a position or a value. An item
// by position is taken from a multivalue field, never from JSON text.
func (p *printer) computedMember(x *plan.Index) (piece, *emit.Cannot) {
	parsed, _ := x.X.(*plan.Call)
	if parsed != nil && parsed.Fn != plan.FnParseJSON {
		parsed = nil
	}
	items := func() ([]string, *emit.Cannot) { return p.args([]plan.Expr{x.X, x.Key}) }
	item := func(of []string) piece { return atomic("mvindex(" + of[0] + ", " + of[1] + ")") }
	// SPL text that took the items of JSON text out is written as it was.
	if parsed != nil && parsed.Native == arrayItems {
		out, no := items()
		if no != nil {
			return piece{}, no
		}
		out[0] = arrayItems + "(" + out[0] + ")"
		return item(out), nil
	}
	key, written := x.Key.(*plan.Lit)
	written = written && key.Kind == plan.Int
	position := written || position(x.Key) || p.kinds.of(x.Key) == numberKind
	// json_extract_exact read this key as a name.
	name := p.kinds.of(x.Key) == textKind || parsed != nil && parsed.Native == "json_extract_exact"
	// SPL reads a position of a multivalue field with mvindex, whatever the
	// key is.
	if position && !name || !p.foreign() && parsed == nil {
		out, no := items()
		if no != nil {
			return piece{}, no
		}
		switch {
		case parsed != nil && written && !strings.HasPrefix(key.Text, "-"):
			p.json(x.Span)
			return atomic("json_extract(" + out[0] + ", " + quote("{"+key.Text+"}") + ")"), nil
		case parsed != nil, p.foreign() && p.kinds.of(x.X) == jsonKind:
			p.json(x.Span)
			out[0] = arrayItems + "(" + out[0] + ")"
		case p.foreign() && p.kinds.of(x.X) != listKind && !isTruthList(p.kinds.of(x.X)):
			if _, column := x.X.(*plan.Field); column {
				p.note(x.Span, "assumed-definition", "The column was assumed to be a multivalue field: an item of JSON text is not read by position.")
			}
		}
		return item(out), nil
	}
	// A property that a value names is looked up by exactly that name. A value
	// of another language that may be a number is no name.
	if jsonText(x.X) && (name || !p.foreign()) {
		p.json(x.Span)
		out, no := items()
		if no != nil {
			return piece{}, no
		}
		return atomic("json_extract_exact(" + out[0] + ", " + out[1] + ")"), nil
	}
	return piece{}, emit.No(plan.NotMapped, "index")
}

func isString(e plan.Expr) bool {
	l, ok := e.(*plan.Lit)
	return ok && l.Kind == plan.String
}

// plainKey reports a member name an spath path can hold.
func plainKey(key string) bool { return key != "" && !strings.ContainsAny(key, ".{}@/*") }

// jsonText reports a value that holds JSON: a field or parsed text.
func jsonText(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Field:
		return true
	case *plan.Call:
		return x.Fn == plan.FnParseJSON
	}
	return false
}

// position reports a computed member key that is a position in a list: a
// member of an object is named by text.
func position(key plan.Expr) bool {
	switch x := key.(type) {
	case *plan.Arith:
		return true
	case *plan.Call:
		return x.Fn == plan.FnToInt || x.Fn == plan.FnArrayLen
	}
	return false
}
