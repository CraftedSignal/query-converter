package plan

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// Loose names the details a comparison with Canon leaves out. A translation
// that carries a note has declared one such difference; its result is compared
// without that detail and with every other one.
type Loose struct {
	// Terms: a whole-term test and a test for the text at any place are one
	// test (note "term-match").
	Terms bool
	// Case: a test that ignores letter case and one that does not are one test
	// (note "case-sensitivity").
	Case bool
	// Missing: every field has a value (note "missing-values").
	Missing bool
	// Order: where rows without a sort key go, and whether the values a step
	// assigns see each other (notes "row-order" and "assignment-order").
	Order bool
	// Empty: a field without a value and a field with empty text are the
	// same. One of the two languages cannot tell them apart: a text field of
	// KQL is never missing, it is empty.
	Empty bool
}

// Canon renders what q means: two plans that are the same query by the rules
// of this package give the same text, whatever their language and whatever
// freedom a reader or writer has in spelling it. It is how a translation is
// checked against its source: the plan of the translated text, read by the
// target's own reader, must have the Canon of the plan it was written from.
//
// Not part of the text: the language, the data source (a name in one
// language is a placeholder in every other), comments and rule metadata, and
// steps kept for a reason that does not change results. Spellings that are
// made one:
//
//   - a binding and its value (InlineLets);
//   - the order of the items of And and Or, nesting, and the forms Simplify
//     makes one; two filters in a row and one filter with both tests;
//   - an Or of equality tests on one value and a list test, also negated;
//   - a comparison with the literal on the left;
//   - a wildcard pattern that says contains, starts with, ends with or equals,
//     and a regular expression that says no more than a wildcard pattern;
//   - a span of time in another unit;
//   - Top and Sort followed by Limit;
//   - assignments in one step or in several, where that is the same;
//   - Extract and one extract call per capture group; the two ways to name a
//     capture group; a time format in one piece or joined from pieces;
//   - an aggregation that drops the rows without a key, and one that keeps
//     them after a test that the keys have a value. A key without a value
//     and a key that is empty text are the same here: a language whose text
//     fields are never missing (KQL) can only say the second;
//   - the event time of the earliest row and the smallest event time; the
//     value of the earliest row and the value where the event time is
//     smallest; the same for the latest;
//   - a join that uses the first match only, and a join with a right side
//     that has one row per key;
//   - marks that change nothing (an optional field, the missing-key rule of an
//     aggregation whose keys all have a value).
//
// Equal texts mean the same query. Different texts are a difference to look
// at: the form does not know every equivalence.
func Canon(q *Query, loose Loose) string {
	c := canon{loose: loose}
	in := InlineLets(q).Query
	out := &Query{Root: c.pipeline(in.Root)}
	for _, let := range in.Lets {
		l := *let
		l.Value = c.expr(let.Value)
		l.Table = c.pipeline(let.Table)
		out.Lets = append(out.Lets, &l)
	}
	return Dump(out)
}

type canon struct{ loose Loose }

func (c *canon) pipeline(p *Pipeline) *Pipeline {
	if p == nil {
		return nil
	}
	out := &Pipeline{Source: c.source(p.Source)}
	for _, st := range p.Stages {
		for _, part := range c.stage(st) {
			out.Stages = c.add(out.Stages, part)
		}
	}
	return out
}

// source keeps what a data source says about the rows beyond its name.
func (c *canon) source(s *Source) *Source {
	if s == nil {
		return &Source{Kind: SourceNone}
	}
	switch s.Kind {
	case SourceUnion:
		out := &Source{Kind: SourceUnion}
		plain := true
		for _, sub := range s.Sub {
			sub = c.pipeline(sub)
			if len(sub.Stages) > 0 || sub.Source.Kind != SourceNone {
				plain = false
			}
			out.Sub = append(out.Sub, sub)
		}
		if plain {
			// Several named sets of rows and nothing else: a data source.
			return &Source{Kind: SourceNone}
		}
		return out
	case SourceLet:
		return &Source{Kind: SourceLet, Names: append([]string(nil), s.Names...), Args: c.list(s.Args)}
	case SourceOpaque:
		out := &Source{Kind: SourceOpaque}
		if s.Origin != nil {
			origin := *s.Origin
			origin.Span = Span{}
			out.Origin = &origin
		}
		return out
	}
	return &Source{Kind: SourceNone}
}

func (c *canon) list(in []Expr) []Expr {
	if in == nil {
		return nil
	}
	out := make([]Expr, len(in))
	for i, item := range in {
		out[i] = c.expr(item)
	}
	return out
}

// stage returns the canonical stages of one stage: none for a step that
// changes no result, two for a Top, one per assignment where an Extend can be
// split.
func (c *canon) stage(st Stage) []Stage {
	if o, ok := st.(*Opaque); ok && !o.Reason.Lossy() {
		return nil
	}
	st = MapStage(st, c.node)
	switch x := st.(type) {
	case *Filter:
		if value, ok := truth(x.Cond); ok && value {
			return nil
		}
	case *Extend:
		return c.assignments(x)
	case *Aggregate:
		if c.loose.Missing || len(x.Keys) == 0 {
			x.KeepMissing = false
		}
		for i := range x.Aggs {
			byTime(&x.Aggs[i])
		}
	case *Extract:
		return fields(x)
	case *Dedup:
		if c.loose.Missing {
			x.KeepMissing = false
		}
	case *Sort:
		x.Keys = c.sortKeys(x.Keys)
	case *Top:
		return []Stage{&Sort{Keys: c.sortKeys(x.Keys)}, &Limit{N: x.N}}
	case *Join:
		x.Right = c.pipeline(x.Right)
		if x.Right != nil {
			// The first match of every left row is the only match when the
			// right side has one row per key. A right row without a key
			// matches nothing, kept or not.
			keys := make([]Expr, len(x.Keys))
			for i, key := range x.Keys {
				keys[i] = F(key.Right)
			}
			once := &Dedup{Keys: keys}
			unique := false
			if n := len(x.Right.Stages); n > 0 {
				if d, ok := x.Right.Stages[n-1].(*Dedup); ok {
					same := *d
					same.KeepMissing = false
					if unique = DumpStage(&same) == DumpStage(once); unique {
						d.KeepMissing = false
					}
				}
			}
			if x.FirstMatch && !unique {
				x.Right.Stages = c.add(x.Right.Stages, once)
			}
			if x.FirstMatch || unique {
				x.FirstMatch = false
			}
		}
	case *Union:
		for i, branch := range x.Branches {
			x.Branches[i] = c.pipeline(branch)
		}
	case *Lookup:
		x.Right = c.pipeline(x.Right)
	}
	return []Stage{st}
}

func (c *canon) sortKeys(keys []SortKey) []SortKey {
	if !c.loose.Order {
		return keys
	}
	out := append([]SortKey(nil), keys...)
	for i := range out {
		out[i].Nulls = NullsDefault
	}
	return out
}

// assignments splits a step that sets several fields into one step per field
// where that changes nothing: no value reads a field the same step sets
// before it, or every value sees the ones before it anyway.
func (c *canon) assignments(x *Extend) []Stage {
	dependent, set := false, map[string]bool{}
	for _, s := range x.Sets {
		for _, name := range Reads(s.Value) {
			if set[name] {
				dependent = true
			}
		}
		set[s.Name] = true
	}
	if dependent && !x.Sequential && !c.loose.Order {
		x.Sequential = false
		return []Stage{x}
	}
	out := make([]Stage, len(x.Sets))
	for i, s := range x.Sets {
		out[i] = &Extend{Sets: []Assign{s}}
	}
	return out
}

// add appends a canonical stage: a filter joins the filter before it, and the
// missing-key mark of an aggregation goes when every key has a value.
func (c *canon) add(stages []Stage, st Stage) []Stage {
	switch x := st.(type) {
	case *Filter:
		if n := len(stages); n > 0 {
			if before, ok := stages[n-1].(*Filter); ok {
				both := c.logic(&And{Items: []Expr{before.Cond, x.Cond}})
				if value, ok := truth(both); ok && value {
					return stages[:n-1]
				}
				return append(stages[:n-1], &Filter{Cond: both})
			}
		}
	case *Aggregate:
		return c.aggregate(stages, x)
	case *Dedup:
		keep, stages := c.guarded(stages, x.Keys, x.KeepMissing)
		x.KeepMissing = keep
		return append(stages, x)
	}
	return append(stages, st)
}

// byTime writes "of the earliest row" and "of the latest row" as what they
// are by the time of the event.
func byTime(a *Agg) {
	smallest := a.Fn == AggEarliest || a.Fn == AggArgMin
	if (a.Fn == AggEarliest || a.Fn == AggLatest) && len(a.Args) == 1 {
		a.Args = []Expr{&EventTime{}, a.Args[0]}
		a.Fn = AggArgMax
		if smallest {
			a.Fn = AggArgMin
		}
	}
	if (a.Fn == AggArgMin || a.Fn == AggArgMax) && len(a.Args) == 2 {
		_, by := a.Args[0].(*EventTime)
		_, of := a.Args[1].(*EventTime)
		if by && of {
			a.Args = a.Args[:1]
			a.Fn = AggMax
			if smallest {
				a.Fn = AggMin
			}
		}
	}
}

// fields writes an Extract as one assignment per capture group, the form a
// language without such a step uses. It stays a step when a name is the field
// it reads: the second assignment would read the new value.
func fields(x *Extract) []Stage {
	read := Reads(x.From)
	for _, name := range x.Names {
		for _, r := range read {
			if r == name {
				return []Stage{x}
			}
		}
	}
	if len(x.Names) == 0 {
		return []Stage{x}
	}
	out := make([]Stage, len(x.Names))
	for i, name := range x.Names {
		group := &Lit{Kind: Int, Text: strconv.Itoa(i + 1)}
		out[i] = &Extend{Sets: []Assign{{Name: name, Value: &Call{Fn: FnExtract, Args: []Expr{x.From, Str(namedGroups(x.Regex)), group}}}}}
	}
	return out
}

// namedGroups writes the named capture groups of a regular expression in one
// of the two notations for them.
func namedGroups(regex string) string { return strings.ReplaceAll(regex, "(?P<", "(?<") }

// aggregate appends an aggregation. One that drops the rows without a key
// needs no test before it that the keys have a value, and one that keeps them
// drops them all the same after such a test: both become the first form.
func (c *canon) aggregate(stages []Stage, x *Aggregate) []Stage {
	if len(x.Keys) == 0 {
		return append(stages, x)
	}
	keys := make([]Expr, len(x.Keys))
	for i, key := range x.Keys {
		if keys[i] = key.Value; key.Value == nil {
			keys[i] = F(key.Name)
		}
	}
	x.KeepMissing, stages = c.guarded(stages, keys, x.KeepMissing)
	return append(stages, x)
}

// guarded settles the rows without a key before a step that groups by keys
// (an aggregation, one row per key). It returns whether the step still keeps
// such rows, and the stages before it without the tests that only say what
// the step does anyway: that a key has a value.
func (c *canon) guarded(stages []Stage, keys []Expr, keepMissing bool) (bool, []Stage) {
	if c.loose.Missing {
		keepMissing = false
	}
	isKey := map[string]bool{}
	for _, key := range keys {
		isKey[DumpExpr(key)] = true
	}
	n := len(stages)
	tested := map[string]bool{}
	var rest []Expr
	if n > 0 {
		if before, ok := stages[n-1].(*Filter); ok {
			for _, item := range conjuncts(before.Cond) {
				if v := c.guard(item); v != nil && isKey[DumpExpr(v)] {
					tested[DumpExpr(v)] = true
					continue
				}
				rest = append(rest, item)
			}
		}
	}
	if keepMissing {
		for _, key := range keys {
			if !tested[DumpExpr(key)] && !valuePresent(stages, n, key) {
				// The rows without this key are kept.
				return true, stages
			}
		}
	}
	if len(tested) > 0 {
		stages = stages[:n-1]
		if len(rest) > 0 {
			stages = append(stages, &Filter{Cond: AndOf(rest...)})
		}
	}
	return false, stages
}

// conjuncts returns the tests a canonical condition joins with "and".
func conjuncts(e Expr) []Expr {
	if and, ok := e.(*And); ok {
		return and.Items
	}
	return []Expr{e}
}

// guard returns the value a test requires and says nothing else about: "has a
// value" and "is not empty text".
func (c *canon) guard(e Expr) Expr {
	not, ok := e.(*Not)
	if !ok {
		return nil
	}
	switch x := not.X.(type) {
	case *IsNull:
		return x.X
	case *IsEmpty:
		return x.X
	case *Cmp:
		// "Is empty text" when every field has a value.
		if lit, ok := x.R.(*Lit); ok && c.loose.Missing && x.Op == Eq && lit.Kind == String && lit.Text == "" {
			return x.L
		}
	}
	return nil
}

func (c *canon) expr(e Expr) Expr { return Map(e, c.node) }

// node brings one node to its canonical form; Map has done so for everything
// inside it.
func (c *canon) node(e Expr) Expr {
	switch x := e.(type) {
	case *Field:
		x.Optional = false
	case *Lit:
		if x.Kind == Duration {
			x.Text = milliseconds(x.Text)
		}
		if x.Kind == Null && c.loose.Empty {
			return Str("")
		}
	case *Cmp:
		if c.loose.Case {
			x.CI = false
		}
		return ordered(x)
	case *Match:
		if c.loose.Case {
			x.CI = false
		}
		if c.loose.Terms {
			x.Kind = anyPlace(x.Kind)
		}
		if x.Kind == Regex {
			if lit, ok := x.Pattern.(*Lit); ok && lit.Kind == String {
				if tokens, ci, ok := wildcards(lit.Text, x.Full); ok {
					return c.pattern(&Match{Kind: Glob, X: x.X, Glob: tokens, CI: x.CI || ci})
				}
				x.Pattern = Str(namedGroups(lit.Text))
			}
		}
		if x.Kind == Glob {
			return c.pattern(x)
		}
	case *Call:
		switch x.Fn {
		case FnExtract:
			if len(x.Args) > 1 {
				if lit, ok := x.Args[1].(*Lit); ok && lit.Kind == String {
					x.Args[1] = Str(namedGroups(lit.Text))
				}
			}
		case FnConcat:
			return oneFormat(x)
		}
	case *In:
		if c.loose.Case {
			x.CI = false
		}
		x.Items = sorted(x.Items)
		if len(x.Items) == 1 {
			return &Cmp{Op: Eq, L: x.X, R: x.Items[0], CI: x.CI}
		}
	case *InQuery:
		if c.loose.Case {
			x.CI = false
		}
		if c.loose.Terms {
			x.Kind = anyPlace(x.Kind)
		}
		x.Sub = c.pipeline(x.Sub)
	case *Scalar:
		x.Sub = c.pipeline(x.Sub)
	case *IsNull:
		if c.loose.Missing {
			return boolean(false)
		}
		if c.loose.Empty {
			return &IsEmpty{X: x.X}
		}
	case *IsEmpty:
		if c.loose.Missing {
			return &Cmp{Op: Eq, L: x.X, R: Str("")}
		}
	case *Not:
		if c.loose.Missing {
			x.Strict = false
		}
		if x.Strict && c.loose.Empty {
			// "Every field it reads has a value" is "none of them is empty".
			items := []Expr{&Not{X: x.X}}
			for _, name := range Reads(x.X) {
				items = append(items, &Not{X: &IsEmpty{X: F(name)}})
			}
			return c.logic(&And{Items: items})
		}
		return c.logic(x)
	case *And, *Or:
		return c.logic(x)
	}
	return e
}

func anyPlace(kind MatchKind) MatchKind {
	switch kind {
	case Term:
		return Contains
	case TermPrefix:
		return Prefix
	case TermSuffix:
		return Suffix
	}
	return kind
}

// ordered puts the literal of a comparison on the right, and the sides of an
// equality in one order.
func ordered(x *Cmp) Expr {
	_, left := x.L.(*Lit)
	_, right := x.R.(*Lit)
	swap := left && !right
	if x.Op == Eq && left == right && DumpExpr(x.R) < DumpExpr(x.L) {
		swap = true
	}
	if !swap {
		return x
	}
	x.L, x.R = x.R, x.L
	switch x.Op {
	case Lt:
		x.Op = Gt
	case Le:
		x.Op = Ge
	case Gt:
		x.Op = Lt
	case Ge:
		x.Op = Le
	}
	return x
}

// pattern turns a wildcard pattern into the plain test it says, where it says
// one.
func (c *canon) pattern(x *Match) Expr {
	var tokens []GlobTok
	for _, tok := range x.Glob {
		n := len(tokens)
		switch {
		case tok.Any:
			if n > 0 && tokens[n-1].Any {
				continue
			}
		case tok.One:
		case tok.Lit == "":
			continue
		case n > 0 && !tokens[n-1].Any && !tokens[n-1].One:
			tokens[n-1].Lit += tok.Lit
			continue
		}
		tokens = append(tokens, tok)
	}
	plain := func(tok GlobTok) bool { return !tok.Any && !tok.One }
	test := func(kind MatchKind, text string) Expr {
		return &Match{Kind: kind, X: x.X, Pattern: Str(text), CI: x.CI}
	}
	switch {
	case len(tokens) == 0:
		return &Cmp{Op: Eq, L: x.X, R: Str(""), CI: x.CI}
	case len(tokens) == 1 && tokens[0].Any:
		// Any text, also none: the field has a value.
		if c.loose.Missing {
			return boolean(true)
		}
		return &Not{X: &IsNull{X: x.X}}
	case len(tokens) == 1 && plain(tokens[0]):
		return &Cmp{Op: Eq, L: x.X, R: Str(tokens[0].Lit), CI: x.CI}
	case len(tokens) == 2 && plain(tokens[0]) && tokens[1].Any:
		return test(Prefix, tokens[0].Lit)
	case len(tokens) == 2 && tokens[0].Any && plain(tokens[1]):
		return test(Suffix, tokens[1].Lit)
	case len(tokens) == 3 && tokens[0].Any && plain(tokens[1]) && tokens[2].Any:
		return test(Contains, tokens[1].Lit)
	}
	x.Glob = tokens
	return x
}

// wildcards reads a regular expression that says no more than a wildcard
// pattern does: anchored at both ends (or whole, a regular expression that
// must match the whole value), with nothing but literal text, "." and ".*",
// where the dot also stands for a line break. ci is set when the expression
// ignores letter case.
func wildcards(regex string, whole bool) (tokens []GlobTok, ci, ok bool) {
	dotAll := false
	if rest, found := strings.CutPrefix(regex, "(?"); found {
		flags, body, closed := strings.Cut(rest, ")")
		if !closed || flags == "" {
			return nil, false, false
		}
		for _, flag := range flags {
			switch flag {
			case 'i':
				ci = true
			case 's':
				dotAll = true
			default:
				return nil, false, false
			}
		}
		regex = body
	}
	start, end := strings.HasPrefix(regex, "^"), strings.HasSuffix(regex, "$") && !strings.HasSuffix(regex, `\$`)
	if !whole && !(start && end) {
		return nil, false, false
	}
	if start {
		regex = regex[1:]
	}
	if end {
		regex = regex[:len(regex)-1]
	}
	runes := []rune(regex)
	literal := func(r rune) {
		if n := len(tokens); n > 0 && !tokens[n-1].Any && !tokens[n-1].One {
			tokens[n-1].Lit += string(r)
			return
		}
		tokens = append(tokens, GlobTok{Lit: string(r)})
	}
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '\\':
			i++
			if i == len(runes) || runes[i] < 0x80 && (runes[i] == '_' || runes[i] >= '0' && runes[i] <= '9' || runes[i] >= 'a' && runes[i] <= 'z' || runes[i] >= 'A' && runes[i] <= 'Z') {
				return nil, false, false // a class or a special escape
			}
			literal(runes[i])
		case r == '.':
			if !dotAll {
				return nil, false, false
			}
			if i+1 < len(runes) && runes[i+1] == '*' {
				i++
				if i+1 < len(runes) && runes[i+1] == '?' {
					i++ // lazy or greedy, the same rows match
				}
				tokens = append(tokens, GlobTok{Any: true})
				continue
			}
			if i+1 < len(runes) && strings.ContainsRune("+?{", runes[i+1]) {
				return nil, false, false
			}
			tokens = append(tokens, GlobTok{One: true})
		case strings.ContainsRune(`[](){}|+*?^$`, r):
			return nil, false, false
		default:
			literal(r)
		}
	}
	return tokens, ci, true
}

// oneFormat joins a time written in pieces, concat(format_time(t, a), "T",
// format_time(t, b)), into one format_time(t, a + "T" + b).
func oneFormat(x *Call) Expr {
	var of Expr
	var format strings.Builder
	for _, arg := range x.Args {
		switch a := arg.(type) {
		case *Lit:
			if a.Kind != String || strings.Contains(a.Text, "%") {
				return x
			}
			format.WriteString(a.Text)
		case *Call:
			if a.Fn != FnFormatTime || len(a.Args) != 2 {
				return x
			}
			piece, ok := a.Args[1].(*Lit)
			if !ok || piece.Kind != String || of != nil && DumpExpr(of) != DumpExpr(a.Args[0]) {
				return x
			}
			of = a.Args[0]
			format.WriteString(piece.Text)
		default:
			return x
		}
	}
	if of == nil {
		return x
	}
	return &Call{Fn: FnFormatTime, Args: []Expr{of, Str(format.String())}}
}

// milliseconds writes a span of time in one unit, so that 60m and 1h are the
// same text. A text that is not a whole number of milliseconds stays.
func milliseconds(text string) string {
	units := []struct {
		suffix string
		factor float64
	}{{"ms", 1}, {"s", 1000}, {"m", 60_000}, {"h", 3_600_000}, {"d", 86_400_000}, {"w", 604_800_000}}
	for _, unit := range units {
		number, ok := strings.CutSuffix(text, unit.suffix)
		if !ok {
			continue
		}
		value, err := strconv.ParseFloat(number, 64)
		if err != nil {
			continue
		}
		value *= unit.factor
		if value != math.Trunc(value) || math.Abs(value) > 1e15 {
			return text
		}
		return strconv.FormatInt(int64(value), 10) + "ms"
	}
	return text
}

func boolean(value bool) *Lit { return &Lit{Kind: Bool, Text: strconv.FormatBool(value)} }

// truth returns the value of a literal true or false.
func truth(e Expr) (value, ok bool) {
	lit, isLit := e.(*Lit)
	if !isLit || lit.Kind != Bool {
		return false, false
	}
	return lit.Text == "true", true
}

// logic brings an And, Or or Not whose parts are canonical to canonical form.
func (c *canon) logic(e Expr) Expr { return inOrder(Simplify(settled(e))) }

// settled removes literal true and false from a condition.
func settled(e Expr) Expr {
	switch x := e.(type) {
	case *Not:
		if value, ok := truth(x.X); ok {
			return boolean(!value)
		}
	case *And:
		var items []Expr
		for _, item := range x.Items {
			value, ok := truth(item)
			switch {
			case ok && !value:
				return boolean(false)
			case !ok:
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return boolean(true)
		}
		return AndOf(items...)
	case *Or:
		var items []Expr
		for _, item := range x.Items {
			value, ok := truth(item)
			switch {
			case ok && value:
				return boolean(true)
			case !ok:
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return boolean(false)
		}
		return OrOf(items...)
	}
	return e
}

// inOrder sorts the items of every And and Or of a condition and makes the
// list tests they hold.
func inOrder(e Expr) Expr {
	switch x := e.(type) {
	case *And:
		return AndOf(arranged(x.Items, true)...)
	case *Or:
		return OrOf(arranged(x.Items, false)...)
	}
	return e
}

func arranged(in []Expr, and bool) []Expr {
	items := make([]Expr, len(in))
	for i, item := range in {
		items[i] = inOrder(item)
	}
	return sorted(listed(items, and))
}

// sorted returns the items in the order of their text, each once.
func sorted(in []Expr) []Expr {
	type keyed struct {
		key  string
		item Expr
	}
	all := make([]keyed, len(in))
	for i, item := range in {
		all[i] = keyed{DumpExpr(item), item}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].key < all[j].key })
	out := make([]Expr, 0, len(in))
	for i, k := range all {
		if i == 0 || k.key != all[i-1].key {
			out = append(out, k.item)
		}
	}
	return out
}

// listed joins the tests of one value against literals into one list test:
// in an Or the equalities and list tests, in an And their negations.
func listed(items []Expr, and bool) []Expr {
	type list struct {
		x          Expr
		ci, strict bool
		values     []Expr
		at         int
	}
	lists := map[string]*list{}
	var order []*list
	out := make([]Expr, 0, len(items))
	for _, item := range items {
		test, strict := item, false
		if and {
			not, ok := item.(*Not)
			if !ok {
				out = append(out, item)
				continue
			}
			test, strict = not.X, not.Strict
		}
		var x Expr
		var values []Expr
		var ci bool
		switch t := test.(type) {
		case *Cmp:
			if lit, ok := t.R.(*Lit); ok && t.Op == Eq && lit.Kind != Null {
				x, values, ci = t.L, []Expr{t.R}, t.CI
			}
		case *In:
			x, values, ci = t.X, t.Items, t.CI
		}
		if x == nil {
			out = append(out, item)
			continue
		}
		key := DumpExpr(x) + " " + strconv.FormatBool(ci) + strconv.FormatBool(strict)
		l := lists[key]
		if l == nil {
			l = &list{x: x, ci: ci, strict: strict, at: len(out)}
			lists[key] = l
			order = append(order, l)
			out = append(out, nil)
		}
		l.values = append(l.values, values...)
	}
	for _, l := range order {
		var test Expr
		if values := sorted(l.values); len(values) == 1 {
			test = &Cmp{Op: Eq, L: l.x, R: values[0], CI: l.ci}
		} else {
			test = &In{X: l.x, Items: values, CI: l.ci}
		}
		if and {
			test = &Not{X: test, Strict: l.strict}
		}
		out[l.at] = test
	}
	return out
}
