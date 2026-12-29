package plan

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A language without computed columns still tests what a computed column
// holds: the test is a test of the computation. PutInPlace writes it that
// way, so that a writer with no words for the step that makes the column has
// words for the test after it.

// PutInPlace rewrites the root pipeline of q for a language that cannot write
// the steps lost names (steps that only compute, name, list or drop columns).
// A test after such a step reads what the columns hold instead of the
// columns, and stands before the step. The rows are the same either way: the
// step gives each row its columns from that row alone, so a test of a column
// is a test of what the column is computed from.
//
// A run is a row of lost steps and tests; any other step that changes the
// rows ends it, and no test moves further than the first lost step of its
// run. A test stays where it is when stays names it, or when it reads a
// column whose value is not the row's own (Derived), a column that the steps
// removed, a member of a made column under a dotted name, every column at
// once, or a sub-query. moved lists the tests that were rewritten, by their
// place in the source.
func PutInPlace(q *Query, lost func(group []Stage) bool, stays func(test Span) bool) (out *Query, moved []Span) {
	if q == nil || q.Root == nil {
		return q, nil
	}
	var stages []Stage
	var run *columns // nil outside a run
	start := 0       // where the open run starts in stages
	for _, group := range Groups(q.Root.Stages) {
		if makesColumns(group) && lost(group) {
			if run == nil {
				run, start = newColumns(), len(stages)
			}
			for _, st := range group {
				if !run.apply(st) {
					// A step that cannot be followed ends the run.
					run = nil
					break
				}
			}
			stages = append(stages, group...)
			continue
		}
		if o, ok := group[0].(*Opaque); ok && len(group) == 1 && !o.Reason.Lossy() {
			// Text that changes no row (a comment, a chart) is in no test's way.
			stages = append(stages, group...)
			continue
		}
		f, isFilter := group[0].(*Filter)
		if run == nil || !isFilter || len(group) != 1 {
			run = nil
			stages = append(stages, group...)
			continue
		}
		cond, put, ok := run.inPlace(f.Cond)
		if !ok || !put || stays(f.Span) {
			stages = append(stages, f)
			continue
		}
		test := &Filter{Span: f.Span, Cond: PlainTests(cond)}
		stages = append(stages[:start], append([]Stage{test}, stages[start:]...)...)
		start++
		moved = append(moved, f.Span)
	}
	if len(moved) == 0 {
		return q, nil
	}
	root := *q.Root
	root.Stages = stages
	copied := *q
	copied.Root = &root
	return &copied, moved
}

// Untouched reports whether st reads the same rows with and without the
// steps of group before it: group only makes columns, and every column st
// reads is after them the field it was before them.
func Untouched(group []Stage, st Stage) bool {
	c := newColumns()
	for _, g := range group {
		if !c.apply(g) {
			return false
		}
	}
	for _, name := range StageReads(st) {
		if _, changed, ok := c.read(name); !ok || changed {
			return false
		}
	}
	for _, e := range StageExprs(st) {
		if readsEvery(e) && !c.same() {
			return false
		}
	}
	return true
}

// makesColumns reports whether the stages of one source step only compute,
// name, list or drop columns.
func makesColumns(group []Stage) bool {
	for _, st := range group {
		switch st.(type) {
		case *Extend, *Project:
		default:
			return false
		}
	}
	return len(group) > 0
}

// columns is what a row of steps that only make columns has done to the
// columns of a row, said in the fields the row had before the first of them.
type columns struct {
	// held is what a name reads now: a value, or nil when that cannot be
	// said (the value is not the row's own, or the name is gone).
	held map[string]Expr
	// own lists the fields that are left after a list of columns. It is nil
	// while every field is.
	own map[string]bool
}

func newColumns() *columns { return &columns{held: map[string]Expr{}} }

func (c *columns) clone() *columns {
	return &columns{held: maps.Clone(c.held), own: maps.Clone(c.own)}
}

// same reports whether the row has the columns it had, each as it was.
func (c *columns) same() bool { return len(c.held) == 0 && c.own == nil }

// read returns what name reads now. changed is false for a field that is as
// it was. ok is false when what it reads cannot be said.
func (c *columns) read(name string) (value Expr, changed, ok bool) {
	if v, has := c.held[name]; has {
		return v, true, v != nil
	}
	for column := range c.held {
		// A member of a made column, or the whole that a made column is a
		// member of.
		if Under(name, column) || Under(column, name) {
			return nil, false, false
		}
	}
	if c.own == nil {
		return nil, false, true
	}
	for field := range c.own {
		if Under(name, field) {
			return nil, false, true
		}
	}
	return nil, false, false
}

// value returns e with what its columns hold in their place, or nil when the
// result is not the row's own.
func (c *columns) value(e Expr) Expr {
	v, _, ok := c.inPlace(e)
	if !ok || !derived(v) {
		return nil
	}
	return v
}

// inPlace returns e with every read of a column that is no longer the field
// it was replaced by what the column holds. put reports whether a read was
// replaced. ok is false when e cannot be written that way.
//
// A column that holds a test (a truth value) is put in place only where e
// asks it to hold. Anywhere else (its opposite, a comparison with a truth
// value, an argument) the question is "what is the column", and for a row
// with a missing value the source language answers that by a rule only its
// reader knows: the test may be false there, or have no value. For the same
// reason the strict opposite of a column takes only a field in its place.
func (c *columns) inPlace(e Expr) (out Expr, put, ok bool) {
	if e == nil || len(exprPipelines(e)) > 0 {
		return e, false, false
	}
	if readsEvery(e) && !c.same() {
		// Every column at once: the made ones too, and none of the removed.
		return e, false, false
	}
	ok = true
	Walk(e, func(n Expr) {
		not, isNot := n.(*Not)
		if !isNot || !not.Strict {
			return
		}
		name, isField := fieldName(not.X)
		if !isField {
			return
		}
		if v, changed, _ := c.read(name); changed {
			if _, asItIs := fieldName(v); !asItIs {
				ok = false
			}
		}
	})
	if !ok {
		return e, false, false
	}
	value := func(n Expr) Expr {
		name, isField := fieldName(n)
		if !isField {
			return n
		}
		v, changed, can := c.read(name)
		switch {
		case !can, changed && truthValue(v):
			ok = false
		case changed:
			put = true
			return At(v, n.Pos())
		}
		return n
	}
	var holds func(e Expr) Expr // e stands where a test must hold
	holds = func(e Expr) Expr {
		switch x := e.(type) {
		case *And:
			and := *x
			and.Items = make([]Expr, len(x.Items))
			for i, item := range x.Items {
				and.Items[i] = holds(item)
			}
			return &and
		case *Or:
			or := *x
			or.Items = make([]Expr, len(x.Items))
			for i, item := range x.Items {
				or.Items[i] = holds(item)
			}
			return &or
		}
		if name, isField := fieldName(e); isField {
			if v, changed, can := c.read(name); can && changed && truthValue(v) {
				put = true
				return At(v, e.Pos())
			}
		}
		return Map(e, value)
	}
	out = holds(e)
	return out, put, ok
}

// truthValue reports whether a column holds a test: true or false, by the
// source language's rule for a value that is missing.
func truthValue(v Expr) bool {
	if call, ok := v.(*Call); ok {
		return call.Fn == FnHasAny || call.Fn == FnHasAll
	}
	return tested(v)
}

// apply takes the columns through one step. It returns false for a step it
// cannot follow: one that is no step of columns, or names them by a pattern.
func (c *columns) apply(st Stage) bool {
	switch x := st.(type) {
	case *Extend:
		before := c
		if !x.Sequential {
			before = c.clone()
		}
		for _, set := range x.Sets {
			c.held[set.Name] = before.value(set.Value)
		}
		return true
	case *Project:
		for _, col := range x.Cols {
			if col.Glob {
				return false
			}
		}
		switch x.Mode {
		case Keep:
			// Only these columns are left.
			kept := &columns{held: map[string]Expr{}, own: map[string]bool{}}
			for _, col := range x.Cols {
				if col.From != nil {
					kept.held[col.Name] = c.value(col.From)
					continue
				}
				switch v, changed, ok := c.read(col.Name); {
				case !ok:
					kept.held[col.Name] = nil
				case changed:
					kept.held[col.Name] = v
				default:
					kept.own[col.Name] = true
				}
			}
			*c = *kept
		case Rename:
			before := c.clone()
			named := map[string]bool{}
			for _, col := range x.Cols {
				named[col.Name] = true
			}
			for _, col := range x.Cols {
				old, isField := fieldName(col.From)
				if !isField {
					return false
				}
				c.held[col.Name] = before.value(col.From)
				if !named[old] {
					c.held[old] = nil // the old name is gone
				}
			}
		case Drop:
			for _, col := range x.Cols {
				c.held[col.Name] = nil
			}
		case Reorder:
		default:
			return false
		}
		return true
	}
	return false
}

// readsEvery reports whether e reads every column at once (a search of the
// whole event).
func readsEvery(e Expr) bool {
	every := false
	Walk(e, func(n Expr) {
		switch n.(type) {
		case *AnyField, *Star:
			every = true
		}
	})
	return every
}

// Derived reports whether every value a step computes can be had from the
// fields of its own row alone, by functions the plan knows: it is the row's
// own (derived) and needs nothing from outside the row, such as the moment
// the query runs or a database of addresses.
func Derived(st Stage) bool {
	for _, e := range StageExprs(st) {
		if !derived(e) || fromOutside(e) {
			return false
		}
	}
	return true
}

// outside lists the functions whose value needs more than their arguments.
var outside = map[string]bool{FnNow: true, FnAgo: true, FnGeoCountry: true, FnRand: true}

func fromOutside(e Expr) bool {
	found := false
	Walk(e, func(n Expr) {
		if call, ok := n.(*Call); ok && outside[call.Fn] {
			found = true
		}
	})
	return found
}

// derived reports whether a value is the row's own: it comes from the fields
// of the row by functions the plan knows, with no random number, no function
// of the source language, no text that nobody read and no sub-query. Such a
// value is the same wherever its step stands among the tests around it.
func derived(e Expr) bool {
	if e == nil {
		return true
	}
	if len(exprPipelines(e)) > 0 {
		return false
	}
	own := true
	Walk(e, func(n Expr) {
		switch x := n.(type) {
		case *Call:
			own = own && x.Fn != "" && x.Fn != FnRand
		case *OpaqueExpr, *AnyField, *Star:
			own = false
		}
	})
	return own
}

// PlainTests gives every text test in e its plain form. Every reader gets
// this from Finish, and so does a test that is written anew from the parts of
// a query (PutInPlace, InlineLets).
//
// A test of the lower-case (or upper-case) value against text in that case is
// a test of the value that ignores letter case, and a test that ignores
// letter case reads the value whatever its case. The texts stay as written.
func PlainTests(e Expr) Expr {
	return Map(e, plainTest)
}

func plainTestsMeter(e Expr, m *finishMeter) Expr {
	return mapExpr(e, func(n Expr) Expr { return plainTestMeter(n, m) }, m)
}

func plainTest(n Expr) Expr {
	return plainTestMeter(n, nil)
}

func plainTestMeter(n Expr, m *finishMeter) Expr {
	if t, ok := textTestOfMeter(n, m); ok {
		*t.value, *t.ci = plainCaseMeter(*t.value, *t.ci, t.texts, m)
	}
	return n
}

// WithoutTextConversion returns q with the conversion to text left out of
// the text tests of its root pipeline, for a language that has no words for
// the conversion (ConvertsToText). A text test reads its value as text, so
// the conversion around the value says nothing more: "tostring(v) contains
// t" is "v contains t".
//
// A comparison of the whole value keeps the conversion when the text could
// be that of a value that is no text (plainlyText): of such a value the test
// without the conversion asks another question.
func WithoutTextConversion(q *Query) *Query {
	if q == nil || q.Root == nil {
		return q
	}
	c := *q
	c.Root = MapPipeline(q.Root, valueTest)
	return &c
}

func valueTest(n Expr) Expr {
	switch x := n.(type) {
	case *Match:
		x.X = readAsText(x.X)
	case *IsEmpty:
		x.X = readAsText(x.X)
	}
	if t, ok := textTestOf(n); ok {
		*t.value = textAsRead(*t.value, t.texts, t.whole)
		*t.value, *t.ci = plainCase(*t.value, *t.ci, t.texts)
		*t.value = textAsRead(*t.value, t.texts, t.whole)
	}
	return n
}

// textTest is one test of a value against texts.
type textTest struct {
	value *Expr
	ci    *bool
	texts []string
	// whole says that the test compares the whole value with a text.
	whole bool
}

// textTestOf returns the parts of n when n tests a value against literal
// texts.
func textTestOf(n Expr) (textTest, bool) {
	return textTestOfMeter(n, nil)
}

func textTestOfMeter(n Expr, m *finishMeter) (textTest, bool) {
	switch x := n.(type) {
	case *Cmp:
		if lit, ok := x.R.(*Lit); ok && x.Op == Eq && lit.Kind == String {
			if m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			return textTest{value: &x.L, ci: &x.CI, texts: []string{lit.Text}, whole: true}, true
		}
	case *Match:
		switch x.Kind {
		case Glob:
			if m != nil {
				m.reserve(NativeCost{Slots: len(x.Glob)})
			}
			texts := make([]string, len(x.Glob))
			for i, tok := range x.Glob {
				if m != nil {
					m.visit(len(tok.Lit) + 1)
				}
				texts[i] = tok.Lit
			}
			return textTest{value: &x.X, ci: &x.CI, texts: texts}, true
		case Contains, Prefix, Suffix, Term, TermPrefix, TermSuffix:
			if lit, ok := x.Pattern.(*Lit); ok && lit.Kind == String {
				if m != nil {
					m.reserve(NativeCost{Slots: 1})
				}
				return textTest{value: &x.X, ci: &x.CI, texts: []string{lit.Text}}, true
			}
		}
	case *In:
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Items)})
		}
		texts := make([]string, 0, len(x.Items))
		for _, item := range x.Items {
			if m != nil {
				m.visit(1)
			}
			lit, ok := item.(*Lit)
			if !ok || lit.Kind != String {
				return textTest{}, false
			}
			texts = append(texts, lit.Text)
		}
		return textTest{value: &x.X, ci: &x.CI, texts: texts, whole: true}, true
	}
	return textTest{}, false
}

// textAsRead is the value of a test against texts as the test reads it:
// without a conversion to text, unless the test compares the whole value
// with a text that is not plainly text.
func textAsRead(value Expr, texts []string, whole bool) Expr {
	if whole && slices.ContainsFunc(texts, func(text string) bool { return !plainlyText(text) }) {
		return value
	}
	return readAsText(value)
}

// The ways a date and time, a day and a time span are written as text.
const (
	textOfDay  = "2006-01-02"
	textOfSpan = `^-?(\d+\.)?\d{1,2}:\d{2}:\d{2}(\.\d+)?$`
)

var (
	textsOfTime = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", textOfDay}
	spanText    = regexp.MustCompile(textOfSpan)
)

// plainlyText reports whether text cannot be how a value that is no text is
// written: a number, a truth value, a date or time, a time span, a list, an
// object, the word for no value, or nothing (the text of no value is empty
// text).
func plainlyText(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || text[0] == '[' || text[0] == '{' {
		return false
	}
	switch strings.ToLower(text) {
	case "null", "true", "false":
		return false
	}
	if _, err := strconv.ParseFloat(text, 64); err == nil {
		return false
	}
	for _, layout := range textsOfTime {
		if _, err := time.Parse(layout, text); err == nil {
			return false
		}
	}
	return !spanText.MatchString(text)
}

// plainCase is the rule of letter case for one test of value against texts.
func plainCase(value Expr, ci bool, texts []string) (Expr, bool) {
	return plainCaseMeter(value, ci, texts, nil)
}

func plainCaseMeter(value Expr, ci bool, texts []string, m *finishMeter) (Expr, bool) {
	call, ok := value.(*Call)
	if !ok || len(call.Args) != 1 || (call.Fn != FnLower && call.Fn != FnUpper) {
		return value, ci
	}
	if ci {
		// Without letter case, the case of the value does not matter either.
		return call.Args[0], true
	}
	fold := strings.ToLower
	if call.Fn == FnUpper {
		fold = strings.ToUpper
	}
	for _, text := range texts {
		if m != nil {
			m.visit(satAdd(satMul(4, len(text)), 1))
			// Case folding may create a temporary string. Admit its logical
			// slot and conservative input-sized byte bound before calling Go's
			// existing fold operation.
			m.reserve(NativeCost{Slots: 1, Bytes: satMul(4, len(text))})
		}
		if fold(text) != text {
			return value, false
		}
	}
	return call.Args[0], true
}
