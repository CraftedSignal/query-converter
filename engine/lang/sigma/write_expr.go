package sigma

import (
	"net"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const nullValue = "null"

// atom is one "field|modifiers: values" of a selection. A keyword entry has
// no field.
type atom struct {
	field, mods string
	values      []string // YAML scalars
	spans       []plan.Span
	all         bool // every value, not any
	eq          bool // every value is an equality: a list of them reads as "in"
	list        bool // the values came as one list
}

func (e atom) keyword() bool { return e.field == "" }

func (e atom) same(other atom) bool { return e.field == other.field && e.mods == other.mods }

// joins says whether two single tests may share one list.
func (e atom) joins(other atom) bool {
	return e.same(other) && !e.all && !other.all && !e.list && !other.list &&
		!(len(e.values) == 1 && e.values[0] == nullValue) && other.values[0] != nullValue
}

// node is a condition: "and", "or", "not" or a selection.
type node struct {
	op      string
	kids    []*node
	entries []atom // a selection
	name    string
}

const (
	opAnd = "and"
	opOr  = "or"
	opNot = "not"
)

// timeField is what the source query calls the time of the event. Sigma has no
// name of its own for it, so that name is written like any field name; without
// one a name that means the event time cannot be said.
type timeField string

// spell returns the key for a field name of the plan.
func (t timeField) spell(name string) (string, *emit.Cannot) {
	if name == plan.TimeName {
		if name = string(t); name == "" {
			return "", no(whatEventTime)
		}
	}
	if name == "" || strings.Contains(name, "|") || !utf8.ValidString(name) {
		return "", no("field-name")
	}
	return name, nil
}

// builder turns a condition of the plan into selections.
type builder struct {
	time timeField
	w    *emit.Writer // nil while only checking
	span plan.Span
	// negated: the test being written stands under a negation.
	negated bool
}

func buildCondition(cond plan.Expr, span plan.Span, t timeField, w *emit.Writer) (*node, *emit.Cannot) {
	b := &builder{time: t, w: w, span: span}
	return b.build(plan.Regroup(tidy(b.lengthsOfMissing(textsApart(b.stored(cond))))))
}

func (b *builder) note(code, message string) {
	if b.w != nil {
		b.w.Note(b.span, code, "%s", message)
	}
}

func (b *builder) build(e plan.Expr) (*node, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.And:
		return b.and(x.Items)
	case *plan.Or:
		return b.or(x.Items)
	case *plan.Not:
		if x.Strict {
			// A length test holds only for a value, as its opposite does.
			if cmp, ok := opposite(x.X); ok {
				return b.build(cmp)
			}
			return b.and([]plan.Expr{x})
		}
		if _, ok := x.X.(*plan.IsEmpty); ok {
			return b.and([]plan.Expr{x})
		}
		if present, ok := emptyContains(x.X); ok {
			return b.build(&plan.IsNull{Span: x.Span, X: present})
		}
		b.negated = !b.negated
		inner, c := b.build(x.X)
		b.negated = !b.negated
		if c != nil {
			return nil, c
		}
		return &node{op: opNot, kids: []*node{inner}}, nil
	case *plan.IsEmpty:
		return b.or([]plan.Expr{x})
	}
	if present, ok := emptyContains(e); ok {
		return b.build(&plan.Not{Span: e.Pos(), X: &plan.IsNull{Span: e.Pos(), X: present}})
	}
	ent, c := b.leaf(e)
	if c != nil {
		return nil, c
	}
	return &node{entries: []atom{ent}}, nil
}

// emptyContains reports a test for the empty text anywhere in a field, which
// holds for every value: Sigma reads it as "has a value".
func emptyContains(e plan.Expr) (plan.Expr, bool) {
	m, ok := e.(*plan.Match)
	if !ok {
		return nil, false
	}
	if _, field := m.X.(*plan.Field); !field {
		return nil, false
	}
	switch m.Kind {
	case plan.Contains, plan.Prefix, plan.Suffix:
		lit, ok := m.Pattern.(*plan.Lit)
		return m.X, ok && lit.Kind == plan.String && lit.Text == ""
	case plan.Glob:
		for _, t := range m.Glob {
			if !t.Any {
				return nil, false
			}
		}
		return m.X, len(m.Glob) > 0
	}
	return nil, false
}

// withPresence writes the negations that have no single form: "has a value
// and not the test". The test for a value of a field stands once, right before
// the first negated test of that field, which is where reading the text back
// puts it; a test without such a negation keeps its place.
func withPresence(items []plan.Expr) []plan.Expr {
	// A test beside them that already needs a value of the field makes "has a
	// value" say nothing: reading back drops it.
	required := requiredFields(items)
	items = slices.DeleteFunc(slices.Clone(items), func(it plan.Expr) bool {
		x, ok := emptyContains(it)
		if !ok {
			return false
		}
		field, ok := x.(*plan.Field)
		return ok && required[field.Name]
	})
	explicit := map[string]bool{}
	for _, it := range items {
		if name, ok := guarded(it); ok {
			explicit[name] = true
		}
	}
	// Reading back joins "has a value" with the negation of one test when every
	// field of the test has one.
	joined := map[string]bool{}
	for _, it := range items {
		n, ok := it.(*plan.Not)
		if !ok {
			continue
		}
		if empty, ok := n.X.(*plan.IsEmpty); ok {
			// Written as two negations, one of them "has a value".
			for _, name := range plan.Reads(empty.X) {
				joined[name] = true
			}
			continue
		}
		if !oneTest(n.X) {
			continue
		}
		reads := plan.Reads(n.X)
		if !n.Strict && slices.ContainsFunc(reads, func(name string) bool { return !explicit[name] }) {
			continue
		}
		for _, name := range reads {
			joined[name] = true
		}
	}
	written := map[string]bool{}
	var out []plan.Expr
	guard := func(e plan.Expr) {
		for _, name := range plan.Reads(e) {
			// Reading back keeps "has a value" only beside a negation of plain
			// operands: that of a length drops it where a test needs one.
			if required[name] && !plainTest(e) {
				continue
			}
			if !written[name] && (joined[name] || !explicit[name]) {
				written[name] = true
				out = append(out, &plan.Not{X: &plan.IsNull{X: plan.F(name)}})
			}
		}
	}
	for _, it := range items {
		if name, ok := guarded(it); ok && joined[name] {
			continue
		}
		n, ok := it.(*plan.Not)
		if !ok {
			out = append(out, it)
			continue
		}
		if empty, ok := n.X.(*plan.IsEmpty); ok {
			guard(empty.X)
			out = append(out, &plan.Not{Span: n.Span, X: &plan.Cmp{Span: empty.Span, Op: plan.Eq, L: empty.X, R: plan.Str(""), CI: true}})
			continue
		}
		if n.Strict {
			guard(n.X)
			n = &plan.Not{Span: n.Span, X: n.X}
		} else if oneTest(n.X) && !slices.ContainsFunc(plan.Reads(n.X), func(name string) bool { return !joined[name] }) {
			guard(n.X)
		}
		out = append(out, n)
	}
	return out
}

// requiredFields names the fields that a test among items holds only with a
// value of: a test of fields and literals that is not negated.
func requiredFields(items []plan.Expr) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		if _, ok := emptyContains(it); ok {
			continue
		}
		if oneTest(it) && plainTest(it) {
			for _, name := range plan.Reads(it) {
				out[name] = true
			}
		}
	}
	return out
}

func plainTest(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Cmp:
		return plainValue(x.L) && plainValue(x.R)
	case *plan.Match:
		return plainValue(x.X) && plainValue(x.Pattern)
	case *plan.In:
		return plainValue(x.X) && !slices.ContainsFunc(x.Items, func(item plan.Expr) bool { return !plainValue(item) })
	}
	return plainValue(e)
}

func plainValue(x plan.Expr) bool {
	switch x.(type) {
	case nil, *plan.Field, *plan.Lit:
		return true
	}
	return false
}

// oneTest says whether a negated expression is a single test of values.
func oneTest(e plan.Expr) bool {
	switch e.(type) {
	case *plan.Cmp, *plan.Match, *plan.In:
		return true
	}
	return false
}

// guarded returns the field of a "has a value" test.
func guarded(e plan.Expr) (string, bool) {
	n, ok := e.(*plan.Not)
	if !ok {
		return "", false
	}
	null, ok := n.X.(*plan.IsNull)
	if !ok {
		return "", false
	}
	field, ok := null.X.(*plan.Field)
	if !ok {
		return "", false
	}
	return field.Name, true
}

// and writes the items in order. Tests that follow each other share a
// selection as long as their keys differ.
func (b *builder) and(items []plan.Expr) (*node, *emit.Cannot) {
	var out []*node
	var open *node
	for _, it := range withPresence(opposites(items)) {
		n, c := b.build(it)
		if c != nil {
			return nil, c
		}
		switch {
		case n.op == "" && len(n.entries) == 1:
			ent := n.entries[0]
			if open != nil && ent.keyword() == open.entries[0].keyword() && (!ent.keyword() || ent.same(open.entries[0])) && addEntry(open, ent) {
				continue
			}
			open = n
		default:
			open = nil
			// Neighbouring negations of one test are one list.
			if last := len(out) - 1; last >= 0 && mergeNot(out[last], n) {
				continue
			}
		}
		out = append(out, n)
	}
	if len(out) == 1 {
		return out[0], nil
	}
	return &node{op: opAnd, kids: out}, nil
}

// addEntry adds a test to a selection: under a new key, or, next to the same
// key, as one more value that all must match.
func addEntry(sel *node, ent atom) bool {
	for i, have := range sel.entries {
		if !have.same(ent) {
			continue
		}
		if len(ent.values) == 1 && !ent.all && (len(have.values) == 1 || have.all) && slices.Contains(have.values, ent.values[0]) {
			// Said once already: it must not be listed twice.
			return true
		}
		single := len(have.values) == 1 || have.all
		if i != len(sel.entries)-1 || !single || have.list || ent.list || len(ent.values) != 1 || ent.all || ent.values[0] == nullValue || have.values[0] == nullValue {
			return false
		}
		sel.entries[i].all = true
		sel.entries[i].values = append(have.values, ent.values...)
		sel.entries[i].spans = append(have.spans, ent.spans...)
		return true
	}
	sel.entries = append(sel.entries, ent)
	return true
}

func negatedEntry(n *node) (*atom, bool) {
	if n.op != opNot || n.kids[0].op != "" || len(n.kids[0].entries) != 1 {
		return nil, false
	}
	return &n.kids[0].entries[0], true
}

// mergeNot joins "not a" and "not b" of one key into "not [a, b]". Equal
// values stay apart: their list would read as "not in".
func mergeNot(into, n *node) bool {
	a, ok := negatedEntry(into)
	if !ok {
		return false
	}
	c, ok := negatedEntry(n)
	if !ok || !a.same(*c) || a.all || c.all || c.list || a.eq || c.eq || c.values[0] == nullValue || a.values[0] == nullValue {
		return false
	}
	a.values = once(append(a.values, c.values...))
	a.spans = append(a.spans, c.spans...)
	return true
}

// or writes the alternatives. Neighbouring tests of one key are one list,
// unless all are equalities, which a list would turn into "in".
func (b *builder) or(items []plan.Expr) (*node, *emit.Cannot) {
	var flat []plan.Expr
	for _, it := range items {
		if empty, ok := it.(*plan.IsEmpty); ok {
			// The missing half has no text of its own.
			flat = append(flat, &plan.IsNull{X: empty.X},
				&plan.Cmp{Span: empty.Span, Op: plan.Eq, L: empty.X, R: plan.Str(""), CI: true})
			continue
		}
		flat = append(flat, it)
	}
	var nodes []*node
	for _, it := range flat {
		n, c := b.build(it)
		if c != nil {
			return nil, c
		}
		nodes = append(nodes, n)
	}
	single := func(n *node) bool { return n.op == "" && len(n.entries) == 1 }
	var out []*node
	for i := 0; i < len(nodes); {
		j := i + 1
		if single(nodes[i]) {
			allEq := nodes[i].entries[0].eq
			for j < len(nodes) && single(nodes[j]) && nodes[i].entries[0].joins(nodes[j].entries[0]) {
				allEq = allEq && nodes[j].entries[0].eq
				j++
			}
			if j > i+1 && !allEq {
				ent := nodes[i].entries[0]
				for _, n := range nodes[i+1 : j] {
					ent.values = append(ent.values[:len(ent.values):len(ent.values)], n.entries[0].values...)
					ent.spans = append(ent.spans, n.entries[0].spans...)
				}
				ent.eq = false
				ent.values = once(ent.values)
				out = append(out, &node{entries: []atom{ent}})
				i = j
				continue
			}
			j = i + 1
		}
		out = append(out, nodes[i])
		i = j
	}
	if len(out) == 1 {
		return out[0], nil
	}
	return &node{op: opOr, kids: out}, nil
}

// fieldName returns the key part of a field.
func (b *builder) fieldName(e plan.Expr) (string, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.Field:
		return b.time.spell(x.Name)
	case *plan.Call:
		return "", no("fn:" + x.Native)
	case *plan.EventTime:
		return b.time.spell(plan.TimeName)
	case *plan.OpaqueExpr:
		return "", emit.No(x.Reason, x.What)
	case *plan.Index:
		// A member of the JSON of a stored field is that field (ruling R44).
		if b.w == nil {
			// Only whether the step is taken: writing it decides for good.
			if ofStoredJSON(x) {
				return placeholderMember, nil
			}
		} else if field, ok := b.w.StoredMember(x); ok {
			return b.time.spell(field.Name)
		}
	}
	return "", no("computed-value")
}

func scalar(lit *plan.Lit) (string, *emit.Cannot) {
	switch lit.Kind {
	case plan.String:
		if !utf8.ValidString(lit.Text) {
			return "", no("binary-value")
		}
		text, ok := sigmaText(literal(lit.Text))
		if !ok {
			return "", no("binary-value")
		}
		return quote(text), nil
	case plan.Int:
		if wholeNumber.MatchString(lit.Text) {
			return withoutZeros(lit.Text), nil
		}
	case plan.Float:
		if decimalFloat.MatchString(lit.Text) && strings.ContainsAny(lit.Text, ".eE") {
			return yamlFloat(lit.Text), nil
		}
	case plan.Bool:
		return lit.Text, nil
	case plan.Time:
		// The comparison modifiers take numbers only.
		return "", no("time-comparison")
	}
	return "", unruled("literal")
}

func cased(ci bool) string {
	if ci {
		return ""
	}
	return "|cased"
}

var compareWords = map[plan.CmpOp]string{plan.Lt: "|lt", plan.Le: "|lte", plan.Gt: "|gt", plan.Ge: "|gte"}

var positionWords = map[plan.MatchKind]string{plan.Contains: "|contains", plan.Prefix: "|startswith", plan.Suffix: "|endswith"}

// leaf writes one test.
func (b *builder) leaf(e plan.Expr) (atom, *emit.Cannot) {
	one := func(field, mods, value string) (atom, *emit.Cannot) {
		return atom{field: field, mods: mods, values: []string{value}, spans: []plan.Span{e.Pos()}}, nil
	}
	fail := func(c *emit.Cannot) (atom, *emit.Cannot) { return atom{}, c }
	switch x := e.(type) {
	case *plan.IsNull:
		field, c := b.fieldName(x.X)
		if c != nil {
			return fail(c)
		}
		return one(field, "", nullValue)
	case *plan.Cmp:
		if isEventTime(x.L) || isEventTime(x.R) {
			return fail(no(whatTimeWindow))
		}
		if ent, ok, c := b.length(x); ok {
			return ent, c
		}
		field, c := b.fieldName(x.L)
		if c != nil {
			return fail(c)
		}
		mods := compareWords[x.Op]
		switch other := x.R.(type) {
		case *plan.Field, *plan.Index:
			name, c := b.fieldName(other)
			if c != nil {
				return fail(c)
			}
			text, _ := sigmaText(literal(name))
			if x.Op == plan.Eq {
				return one(field, "|fieldref"+cased(x.CI), quote(text))
			}
			return one(field, mods+"|fieldref", quote(text))
		}
		lit, ok := x.R.(*plan.Lit)
		if !ok {
			if _, c := b.fieldName(x.R); c != nil {
				return fail(c)
			}
			return fail(no("computed-value"))
		}
		value, c := scalar(lit)
		if c != nil {
			return fail(c)
		}
		if x.Op == plan.Eq {
			// The case of empty text is nothing to compare.
			if lit.Kind == plan.String && lit.Text != "" {
				mods = cased(x.CI)
			}
			ent, c := one(field, mods, value)
			ent.eq = true
			return ent, c
		}
		if mods == "" || lit.Kind != plan.Int && lit.Kind != plan.Float {
			return fail(no("text-comparison"))
		}
		return one(field, mods, value)
	case *plan.In:
		if isEventTime(x.X) {
			return fail(no(whatTimeWindow))
		}
		field, c := b.fieldName(x.X)
		if c != nil {
			return fail(c)
		}
		ent := atom{field: field, eq: true, list: true}
		text := false
		for _, it := range x.Items {
			lit, ok := it.(*plan.Lit)
			if !ok {
				return fail(no("computed-value"))
			}
			value, c := scalar(lit)
			if c != nil {
				return fail(c)
			}
			text = text || lit.Kind == plan.String && lit.Text != ""
			ent.values = append(ent.values, value)
			ent.spans = append(ent.spans, lit.Span)
		}
		if len(ent.values) == 0 {
			return fail(unruled("empty-list"))
		}
		if text {
			ent.mods = cased(x.CI)
		}
		ent.values = once(ent.values)
		ent.list = len(ent.values) > 1
		return ent, nil
	case *plan.Match:
		return b.match(x)
	case *plan.Lit:
		// A search identifier tests fields or text, never nothing.
		if x.Kind == plan.Bool {
			return fail(no("constant-test"))
		}
		return fail(unruled("expression"))
	case *plan.InQuery:
		return fail(no("subquery"))
	case *plan.OpaqueExpr:
		return fail(emit.No(x.Reason, x.What))
	case *plan.Call:
		return fail(no("fn:" + x.Native))
	case *plan.Field:
		// A field used as a test holds where it is true.
		name, c := b.fieldName(x)
		if c != nil {
			return fail(c)
		}
		return one(name, "", "true")
	}
	return fail(unruled("expression"))
}

// always says whether a test is written as true.
func always(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Bool && lit.Text == "true"
}

func (b *builder) match(x *plan.Match) (atom, *emit.Cannot) {
	fail := func(c *emit.Cannot) (atom, *emit.Cannot) { return atom{}, c }
	keyword := false
	field := ""
	if _, ok := x.X.(*plan.AnyField); ok {
		keyword = true
	} else {
		name, c := b.fieldName(x.X)
		if c != nil {
			return fail(c)
		}
		field = name
	}
	done := func(mods, value string) (atom, *emit.Cannot) {
		return atom{field: field, mods: mods, values: []string{value}, spans: []plan.Span{x.Span}}, nil
	}
	if x.Kind == plan.Glob {
		var pieces []piece
		for _, t := range x.Glob {
			switch {
			case t.Any:
				pieces = append(pieces, piece{wild: '*'})
			case t.One:
				pieces = append(pieces, piece{wild: '?'})
			default:
				pieces = append(pieces, piece{lit: t.Lit})
			}
		}
		if keyword && (len(x.Glob) == 0 || !x.Glob[0].Any || !x.Glob[len(x.Glob)-1].Any) {
			return fail(no("keyword-pattern"))
		}
		text, ok := sigmaText(pieces)
		if !ok {
			return fail(no("binary-value"))
		}
		if keyword && !x.CI {
			return fail(unruled("cased-keyword-pattern"))
		}
		return done(cased(x.CI), quote(text))
	}
	kind := x.Kind
	switch kind {
	case plan.Term, plan.TermPrefix, plan.TermSuffix:
		b.note(noteTerm, "Sigma has no whole-term test: the term is matched as a substring.")
		kind = plan.Contains
	}
	lit, ok := x.Pattern.(*plan.Lit)
	if !ok {
		other, isField := x.Pattern.(*plan.Field)
		word := positionWords[kind]
		if !isField || word == "" || keyword {
			return fail(no("computed-value"))
		}
		name, c := b.fieldName(other)
		if c != nil {
			return fail(c)
		}
		text, _ := sigmaText(literal(name))
		return done("|fieldref"+word+cased(x.CI), quote(text))
	}
	if lit.Kind != plan.String || !utf8.ValidString(lit.Text) {
		return fail(no("binary-value"))
	}
	regex := func(pattern string, dotAll bool) (atom, *emit.Cannot) {
		mods := "|re"
		if x.CI {
			mods = "|re|i"
		}
		if dotAll {
			mods += "|s"
		}
		return done(mods, quote(pattern))
	}
	switch kind {
	case plan.Contains, plan.Prefix, plan.Suffix:
		if keyword {
			if kind != plan.Contains {
				return fail(no("keyword-position"))
			}
			if !x.CI {
				return regex(regexp.QuoteMeta(lit.Text), false)
			}
		}
		text, ok := sigmaText(literal(lit.Text))
		if !ok {
			return fail(no("binary-value"))
		}
		if keyword {
			return done("", quote(text))
		}
		return done(positionWords[kind]+cased(x.CI), quote(text))
	case plan.Regex:
		if x.Flavor == plan.EQL && strings.ContainsAny(lit.Text, plan.LuceneOperators) {
			b.note(noteDialect, "The regular expression uses characters that EQL and Sigma read differently.")
		}
		return regex(sigmaRegex(lit.Text, x.Full, x.Flavor == plan.EQL))
	case plan.CIDR:
		block := lit.Text
		if ip := net.ParseIP(block); ip != nil {
			// One address is the block of its full length.
			if strings.Contains(block, ":") {
				block += "/128"
			} else {
				block += "/32"
			}
		}
		if _, _, err := net.ParseCIDR(block); err != nil || keyword {
			return fail(unruled("cidr"))
		}
		return done("|cidr", quote(block))
	}
	return fail(unruled("match:" + string(x.Kind)))
}

// once drops repeated values: a list reads each value once.
func once(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// tidy drops "has a value" beside "has text", which says it already. Reading
// the written text back gives only the second.
func tidy(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		hasText := map[string]bool{}
		for _, it := range x.Items {
			if n, ok := it.(*plan.Not); ok {
				if empty, ok := n.X.(*plan.IsEmpty); ok {
					hasText[plan.DumpExpr(empty.X)] = true
				}
			}
		}
		var items []plan.Expr
		for _, it := range x.Items {
			if n, ok := it.(*plan.Not); ok {
				if null, ok := n.X.(*plan.IsNull); ok && hasText[plan.DumpExpr(null.X)] {
					continue
				}
			}
			items = append(items, tidy(it))
		}
		return plan.AndOf(items...)
	case *plan.Or:
		items := make([]plan.Expr, len(x.Items))
		for i, it := range x.Items {
			items[i] = tidy(it)
		}
		return plan.OrOf(items...)
	case *plan.Not:
		// "has a value and is not one of the empty text" is "has text", which
		// is how it reads back.
		if in, ok := x.X.(*plan.In); ok && x.Strict && len(in.Items) == 1 {
			if lit, ok := in.Items[0].(*plan.Lit); ok && lit.Kind == plan.String && lit.Text == "" {
				return &plan.Not{Span: x.Span, X: &plan.IsEmpty{Span: in.Span, X: in.X}}
			}
		}
	}
	return e
}

func isEventTime(e plan.Expr) bool {
	_, ok := e.(*plan.EventTime)
	return ok
}

const dotAllFlag = "(?s)"

// sigmaRegex spells a pattern for "|re", which looks for a match anywhere.
// dotAll says that the dot of the source also stands for a line break; then
// the result has the "s" flag, and ".*" at an end of a whole-value pattern is
// the same as leaving that end open.
func sigmaRegex(pattern string, full, dotAll bool) (string, bool) {
	if strings.HasPrefix(pattern, dotAllFlag) {
		pattern, dotAll = pattern[len(dotAllFlag):], true
	}
	openStart, openEnd := false, false
	if full && dotAll && !hasAlternatives(pattern) {
		body := pattern
		for strings.HasPrefix(body, ".*") {
			body, openStart = strings.TrimPrefix(body[2:], "?"), true
		}
		for strings.HasSuffix(body, ".*") && !escaped(body, len(body)-2) {
			body, openEnd = body[:len(body)-2], true
		}
		// What is left must be a pattern of its own.
		if _, err := syntax.Parse(body, syntax.Perl); body != "" && err == nil {
			pattern = body
		} else {
			openStart, openEnd = false, false
		}
	}
	if full {
		switch {
		case !openStart && !openEnd:
			pattern = "^(?:" + pattern + ")$"
		case !openStart:
			pattern = "^(?:" + pattern + ")"
		case !openEnd:
			pattern = "(?:" + pattern + ")$"
		}
	}
	return pattern, dotAll && hasDot(pattern)
}

// escaped reports whether the byte at i follows an odd number of backslashes.
func escaped(s string, i int) bool {
	n := 0
	for i > n && s[i-n-1] == '\\' {
		n++
	}
	return n%2 == 1
}

// scan calls f for every character of a pattern that is neither escaped nor
// inside a class, with the depth of its group.
func scan(pattern string, f func(c byte, depth int)) {
	depth, class := 0, false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
			// A "]" that comes first belongs to the class.
			if i+1 < len(pattern) && pattern[i+1] == '^' {
				i++
			}
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				i++
			}
		default:
			if c == '(' {
				depth++
			}
			f(c, depth)
			if c == ')' {
				depth--
			}
		}
	}
}

// hasAlternatives reports a "|" outside every group.
func hasAlternatives(pattern string) bool {
	found := false
	scan(pattern, func(c byte, depth int) { found = found || c == '|' && depth == 0 })
	return found
}

func hasDot(pattern string) bool {
	found := false
	scan(pattern, func(c byte, _ int) { found = found || c == '.' })
	return found
}

// length writes a test of how long a value is. ok is false when x is none.
func (b *builder) length(x *plan.Cmp) (ent atom, ok bool, c *emit.Cannot) {
	call, ok := x.L.(*plan.Call)
	if !ok || call.Fn != plan.FnLen || len(call.Args) != 1 {
		return atom{}, false, nil
	}
	lit, ok := x.R.(*plan.Lit)
	if !ok || lit.Kind != plan.Int {
		return atom{}, false, nil
	}
	n, err := strconv.Atoi(lit.Text)
	pattern, fits := lengthRegex(x.Op, n)
	if err != nil || !fits {
		return atom{}, false, nil
	}
	field, c := b.fieldName(call.Args[0])
	if c != nil {
		return atom{}, true, c
	}
	if x.Op != plan.Gt && x.Op != plan.Ge {
		does := "passes this length test"
		if b.negated {
			does = "fails the rule, which negates this length test"
		}
		b.note(noteDialect, "Where \"$\" also matches before a final line break (PCRE, Python), a value with one more line break "+does+".")
	}
	return atom{field: field, mods: "|re|s", values: []string{quote(pattern)}, spans: []plan.Span{x.Span}}, true, nil
}

// opposite is the length test that holds where x is false for a value.
func opposite(x plan.Expr) (*plan.Cmp, bool) {
	cmp, ok := x.(*plan.Cmp)
	if !ok {
		return nil, false
	}
	call, ok := cmp.L.(*plan.Call)
	if !ok || call.Fn != plan.FnLen {
		return nil, false
	}
	ops := map[plan.CmpOp]plan.CmpOp{plan.Gt: plan.Le, plan.Le: plan.Gt, plan.Ge: plan.Lt, plan.Lt: plan.Ge}
	op, ok := ops[cmp.Op]
	if !ok {
		return nil, false
	}
	out := *cmp
	out.Op = op
	return &out, true
}

// opposites writes a strict negation of a length test as the opposite test.
func opposites(items []plan.Expr) []plan.Expr {
	out := slices.Clone(items)
	for i, it := range out {
		if not, ok := it.(*plan.Not); ok && not.Strict {
			if cmp, ok := opposite(not.X); ok {
				out[i] = cmp
			}
		}
	}
	return out
}

// placeholderMember stands for the name of a member while a step is only
// checked.
const placeholderMember = "member"

// ofStoredJSON says whether x reads a member of the JSON text of a field.
func ofStoredJSON(x *plan.Index) bool {
	if inner, ok := x.X.(*plan.Index); ok {
		return ofStoredJSON(inner)
	}
	call, ok := x.X.(*plan.Call)
	if !ok || call.Fn != plan.FnParseJSON || len(call.Args) != 1 {
		return false
	}
	_, field := call.Args[0].(*plan.Field)
	return field
}

// stored gives the members of the JSON of stored fields as those fields, so
// that what is said about a field a test reads is said about the member.
func (b *builder) stored(e plan.Expr) plan.Expr {
	all := func(items []plan.Expr) []plan.Expr {
		out := make([]plan.Expr, len(items))
		for i, item := range items {
			out[i] = b.stored(item)
		}
		return out
	}
	switch x := e.(type) {
	case *plan.Index:
		if b.w != nil {
			if field, ok := b.w.StoredMember(x); ok {
				return field
			}
		}
	case *plan.And:
		c := *x
		c.Items = all(x.Items)
		return &c
	case *plan.Or:
		c := *x
		c.Items = all(x.Items)
		return &c
	case *plan.Not:
		c := *x
		c.X = b.stored(x.X)
		return &c
	case *plan.Cmp:
		c := *x
		c.L, c.R = b.stored(x.L), b.stored(x.R)
		return &c
	case *plan.Match:
		c := *x
		c.X = b.stored(x.X)
		return &c
	case *plan.In:
		c := *x
		c.X, c.Items = b.stored(x.X), all(x.Items)
		return &c
	case *plan.IsNull:
		c := *x
		c.X = b.stored(x.X)
		return &c
	case *plan.IsEmpty:
		c := *x
		c.X = b.stored(x.X)
		return &c
	case *plan.Call:
		c := *x
		c.Args = all(x.Args)
		return &c
	}
	return e
}

// lengthsOfMissing adds "or the field is missing" to each Kusto length test
// that holds for length 0: there a field without a value is empty text.
func (b *builder) lengthsOfMissing(e plan.Expr) plan.Expr {
	changed, relaxed := false, false
	// made holds each "missing or" built here, by the test it was built of.
	made := map[plan.Expr]*plan.Cmp{}
	out := plan.Map(e, func(x plan.Expr) plan.Expr {
		switch t := x.(type) {
		case *plan.Cmp:
			field, holds, ok := kustoLength(t)
			if !ok || !holds {
				return t
			}
			changed = true
			or := &plan.Or{Span: t.Span, Items: []plan.Expr{&plan.IsNull{Span: t.Span, X: field}, t}}
			made[or] = t
			return or
		case *plan.Not:
			// "not at most n" is "more than n", which has an exact pattern.
			if test := made[t.X]; test != nil {
				if cmp, ok := opposite(test); ok {
					if _, holds, _ := kustoLength(cmp); !holds {
						if _, fits := lengthRegex(cmp.Op, atoi(cmp.R)); fits {
							return cmp
						}
					}
				}
			}
			// Kusto's negation holds for a missing field as for empty text.
			if t.Strict && readsKustoLength(t.X) {
				changed, relaxed = true, true
				t.Strict = false
			}
		}
		return x
	})
	if !changed {
		return e
	}
	// Only a rule that holds for a missing field where the plan's test does
	// not is told so: "not below n" drops the alternative again.
	kept := false
	plan.Walk(out, func(x plan.Expr) {
		_, ok := made[x]
		kept = kept || ok
	})
	if kept || relaxed {
		b.note(noteMissing, "In KQL a field without a value is empty text, of length 0: the rule treats an event without the field so.")
	}
	return plan.Simplify(out)
}

// kustoLength reads a comparison of the length of a field as KQL computes it.
// holdsAtZero says that it is true of length 0.
func kustoLength(x *plan.Cmp) (field *plan.Field, holdsAtZero, ok bool) {
	call, isCall := x.L.(*plan.Call)
	lit, isLit := x.R.(*plan.Lit)
	if !isCall || !isLit || call.Fn != plan.FnLen || call.Lang != plan.KQL || len(call.Args) != 1 || lit.Kind != plan.Int {
		return nil, false, false
	}
	field, ok = call.Args[0].(*plan.Field)
	n, err := strconv.Atoi(lit.Text)
	if !ok || err != nil {
		return nil, false, false
	}
	holds := map[plan.CmpOp]bool{plan.Eq: n == 0, plan.Lt: n > 0, plan.Le: n >= 0, plan.Gt: n < 0, plan.Ge: n <= 0}
	return field, holds[x.Op], true
}

func readsKustoLength(e plan.Expr) bool {
	found := false
	plan.Walk(e, func(x plan.Expr) {
		if cmp, ok := x.(*plan.Cmp); ok {
			_, _, ok = kustoLength(cmp)
			found = found || ok
		}
	})
	return found
}

// atoi is the number of an integer literal, or -1.
func atoi(e plan.Expr) int {
	if lit, ok := e.(*plan.Lit); ok {
		if n, err := strconv.Atoi(lit.Text); err == nil {
			return n
		}
	}
	return -1
}

// textsApart writes a case-sensitive list of texts and other values as two
// lists: "cased" takes text only, and the reference loader rejects a number
// under it.
func textsApart(e plan.Expr) plan.Expr {
	changed := false
	out := plan.Map(e, func(x plan.Expr) plan.Expr {
		in, ok := x.(*plan.In)
		if !ok || in.CI {
			return x
		}
		var texts, others []plan.Expr
		for _, item := range in.Items {
			if lit, ok := item.(*plan.Lit); ok && lit.Kind == plan.String && lit.Text != "" {
				texts = append(texts, item)
			} else {
				others = append(others, item)
			}
		}
		if len(texts) == 0 || len(others) == 0 {
			return x
		}
		changed = true
		part := func(items []plan.Expr) plan.Expr {
			if len(items) == 1 {
				return &plan.Cmp{Span: in.Span, Op: plan.Eq, L: in.X, R: items[0]}
			}
			return &plan.In{Span: in.Span, X: in.X, Items: items}
		}
		return &plan.Or{Span: in.Span, Items: []plan.Expr{part(others), part(texts)}}
	})
	if !changed {
		return e
	}
	return plan.Simplify(out)
}
