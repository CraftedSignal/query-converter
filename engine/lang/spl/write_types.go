package spl

// The model has no types, and a field of SPL holds text and numbers only. A
// truth value a query computes is written as the text "true" or "false", so
// every place that needs a number or a JSON Boolean has to know which values
// are truth values. This file tells that from the plan.

import (
	"maps"
	"path"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// kind is what a value is, where the plan tells.
type kind int

const (
	unknownKind kind = iota
	truthKind
	textKind
	numberKind
	// jsonKind is a value of parsed JSON text.
	jsonKind
	// xmlKind is parsed XML, written as the text it is parsed from, and
	// xmlPartKind what was read out of it.
	xmlKind
	xmlPartKind
	// listKind is a list, truthListKind a list of truth values.
	listKind
	truthListKind
	// maybeKind is a column that holds a truth value in the rows of one side
	// of a join, where the other side may have a column of the same name.
	maybeKind
	// maybeListKind is a list that may hold truth values.
	maybeListKind
)

func isTruth(k kind) bool { return k == truthKind || k == maybeKind }

func isTruthList(k kind) bool { return k == truthListKind || k == maybeListKind }

// either is the kind of a value that comes from one of two places. Where one
// of them may give a truth value the result may be one.
func either(a, b kind) kind {
	switch {
	case a == b:
		return a
	case isTruthList(a) || isTruthList(b):
		return maybeListKind
	case isTruth(a) || isTruth(b):
		return maybeKind
	}
	return unknownKind
}

// itemKind is the kind of one item of a list.
func itemKind(list kind) kind {
	switch list {
	case truthListKind:
		return truthKind
	case maybeListKind:
		return maybeKind
	}
	return unknownKind
}

// kinds holds what is known of the columns a query has computed.
type kinds struct {
	cols map[string]kind
	// open reports that the rows may have columns cols does not name.
	open bool
}

func someColumns() kinds { return kinds{cols: map[string]kind{}, open: true} }

func (k kinds) clone() kinds { return kinds{cols: maps.Clone(k.cols), open: k.open} }

var (
	textCalls = map[string]bool{plan.FnToString: true, plan.FnConcat: true, plan.FnLower: true,
		plan.FnUpper: true, plan.FnSubstr: true, plan.FnReplace: true, plan.FnTrim: true}
	truthCalls   = map[string]bool{plan.FnToBool: true, plan.FnHasAny: true, plan.FnHasAll: true}
	numberCalls  = map[string]bool{plan.FnToInt: true, plan.FnToNumber: true, plan.FnLen: true, plan.FnArrayLen: true}
	listCalls    = map[string]bool{plan.FnSplit: true, plan.FnArray: true, plan.FnArrayDistinct: true, plan.FnArraySort: true, plan.FnArrayConcat: true, plan.FnArraySlice: true}
	numericCalls = map[string]bool{plan.FnAbs: true, plan.FnRound: true, plan.FnFloor: true, plan.FnCeil: true,
		plan.FnSqrt: true, plan.FnPow: true, plan.FnExp: true, plan.FnLog10: true, plan.FnLog2: true}
	numericAggs = map[string]bool{plan.AggSum: true, plan.AggAvg: true, plan.AggPercentile: true,
		plan.AggMedian: true, plan.AggStdev: true, plan.AggVariance: true}
	countAggs = map[string]bool{plan.AggCount: true, plan.AggDCount: true}
	// pickingAggs give one of the values of their group.
	pickingAggs = map[string]bool{plan.AggMin: true, plan.AggMax: true, plan.AggFirst: true, plan.AggLast: true, plan.AggAny: true}
	listAggs    = map[string]bool{plan.AggList: true, plan.AggValues: true}
)

// of is the kind of a value over these columns.
func (k kinds) of(e plan.Expr) kind {
	switch x := e.(type) {
	case *plan.Lit:
		switch x.Kind {
		case plan.Bool:
			return truthKind
		case plan.String:
			return textKind
		case plan.Int, plan.Float:
			return numberKind
		}
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.Match, *plan.In, *plan.InQuery, *plan.IsNull, *plan.IsEmpty:
		return truthKind
	case *plan.Arith, *plan.Neg:
		return numberKind
	case *plan.Field:
		return k.cols[x.Name]
	case *plan.Index:
		switch from := k.of(x.X); from {
		case jsonKind:
			return jsonKind
		case xmlKind, xmlPartKind:
			return xmlPartKind
		default:
			return itemKind(from)
		}
	case *plan.Call:
		switch {
		case x.Fn == plan.FnParseJSON:
			return jsonKind
		case kqlNamed(x, "parse_xml", 1):
			return xmlKind
		case strings.EqualFold(x.Native, "todecimal"):
			return numberKind
		case truthCalls[x.Fn]:
			return truthKind
		case textCalls[x.Fn]:
			return textKind
		case numberCalls[x.Fn]:
			return numberKind
		case x.Fn == plan.FnArray:
			return k.listOf(x.Args)
		case x.Fn == plan.FnArrayConcat:
			return k.common(x.Args)
		case (x.Fn == plan.FnArraySlice || x.Fn == plan.FnArraySort || x.Fn == plan.FnArrayDistinct) && len(x.Args) > 0:
			// The items of the list are those of the list it is given.
			if of := k.of(x.Args[0]); isTruthList(of) {
				return of
			}
			return listKind
		case listCalls[x.Fn]:
			return listKind
		case x.Fn == plan.FnIf && len(x.Args) == 3:
			return k.common(x.Args[1:])
		case x.Fn == plan.FnCase && len(x.Args) > 1:
			var values []plan.Expr
			for i := 1; i < len(x.Args); i += 2 {
				values = append(values, x.Args[i])
			}
			if len(x.Args)%2 == 1 {
				values = append(values, x.Args[len(x.Args)-1])
			}
			return k.common(values)
		case x.Fn == plan.FnCoalesce:
			return k.common(x.Args)
		}
	}
	return unknownKind
}

// rowKey admits a stable scalar grouping expression using the original prefix
// facts. Checking the expression before coalesce preserves known container kinds.
func (k kinds) rowKey(e plan.Expr) bool {
	if !plan.RowExpression(e) {
		return false
	}
	switch k.of(e) {
	case listKind, truthListKind, maybeListKind, jsonKind:
		return false
	}
	return true
}

// common is the kind of a value that is one of the values. A null has the kind
// of the others.
func (k kinds) common(values []plan.Expr) kind {
	out, seen := unknownKind, false
	for _, v := range values {
		if l, ok := v.(*plan.Lit); ok && l.Kind == plan.Null {
			continue
		}
		one := k.of(v)
		if seen {
			one = either(out, one)
		}
		out, seen = one, true
	}
	return out
}

// listOf is the kind of a list of the values.
func (k kinds) listOf(items []plan.Expr) kind {
	switch of := k.common(items); {
	case of == truthKind:
		return truthListKind
	case of == maybeKind:
		return maybeListKind
	}
	return listKind
}

// kindsAfter follows the columns of a pipeline through its stages.
func kindsAfter(source *plan.Source, stages []plan.Stage) kinds {
	out := sourceKinds(source)
	for _, st := range stages {
		out = out.through(st)
	}
	return out
}

func columnKinds(p *plan.Pipeline) kinds {
	if p == nil {
		return someColumns()
	}
	return kindsAfter(p.Source, p.Stages)
}

// mvApplied follows the actual row-local lowering. The same prefix facts feed
// the child writer and describe the columns visible after the apply.
func (k kinds) mvApplied(x *plan.MvApply, visit func(plan.Stage, kinds) *emit.Cannot) (kinds, *emit.Cannot) {
	name := mvApplyName(x)
	if x.Sub == nil || name == "" {
		return someColumns(), nil
	}
	// through owns a clone, including the item assignment and expansion.
	out := k.through(&plan.Extend{Span: x.Span, Sets: []plan.Assign{{Span: x.Span, Name: name, Value: x.Value}}})
	out = out.through(&plan.Expand{Span: x.Span, Field: name})
	for _, child := range x.Sub.Stages {
		st := mvSubStage(child)
		if st == nil {
			continue
		}
		if visit != nil {
			if no := visit(st, out); no != nil {
				return out, no
			}
		}
		out = out.through(st)
	}
	return out, nil
}

func sourceKinds(source *plan.Source) kinds {
	if source == nil || len(source.Sub) == 0 {
		return someColumns()
	}
	sides := make([]kinds, len(source.Sub))
	for i, sub := range source.Sub {
		sides[i] = columnKinds(sub)
	}
	return together(sides)
}

// together is what is known of rows that come from several sides. Kusto gives
// a name two columns when the sides disagree on its type, so a side that does
// not name a column says nothing against the others.
func together(sides []kinds) kinds {
	out := kinds{cols: map[string]kind{}}
	for _, side := range sides {
		out.open = out.open || side.open
		for name, one := range side.cols {
			if known, ok := out.cols[name]; ok {
				one = either(known, one)
			}
			out.cols[name] = one
		}
	}
	return out
}

// joined is what is known after a join of the rows with those of right. A
// column of one side keeps the kind that side gives it; a semi or anti join
// takes no column from the other side.
func (k kinds) joined(right kinds, how plan.JoinKind) kinds {
	switch how {
	case plan.JoinLeftSemi, plan.JoinLeftAnti:
		return k
	case plan.JoinRightSemi, plan.JoinRightAnti:
		return right
	}
	out := k.clone()
	out.open = k.open || right.open
	for name, one := range right.cols {
		switch known, ok := k.cols[name]; {
		case ok:
			one = either(known, one)
		// The rows so far may have a column of this name that nothing
		// names: a truth value is then only possible.
		case k.open && one == truthKind:
			one = maybeKind
		case k.open && one == truthListKind:
			one = maybeListKind
		}
		out.cols[name] = one
	}
	return out
}

// through is what is known after one stage. Every stage of the plan has its
// rule here.
func (k kinds) through(st plan.Stage) kinds {
	out := k.clone()
	switch x := st.(type) {
	case *plan.Filter, *plan.Sort, *plan.Top, *plan.Limit, *plan.Dedup:
	case *plan.Extend:
		for _, set := range x.Sets {
			from := k
			if x.Sequential {
				from = out
			}
			out.cols[set.Name] = from.of(set.Value)
		}
	case *plan.Project:
		return k.projected(x)
	case *plan.Aggregate:
		return k.aggregated(x)
	case *plan.Join:
		return k.joined(columnKinds(x.Right), x.Kind)
	case *plan.Union:
		sides := []kinds{k}
		for _, branch := range x.Branches {
			sides = append(sides, columnKinds(branch))
		}
		return together(sides)
	case *plan.Lookup:
		right := columnKinds(x.Right)
		if x.Out == nil {
			if x.Right == nil {
				return out
			}
			return k.joined(right, plan.JoinLeftOuter)
		}
		taken := kinds{cols: map[string]kind{}}
		for _, col := range x.Out {
			from := col.Name
			if name, ok := fieldName(col.From); ok {
				from = name
			}
			taken.cols[col.Name] = right.cols[from]
		}
		for name, one := range taken.cols {
			if known, ok := k.cols[name]; ok {
				one = either(known, one)
			} else if k.open && one == truthKind {
				one = maybeKind
			}
			out.cols[name] = one
		}
	case *plan.Extract:
		for _, name := range x.Names {
			out.cols[name] = textKind
		}
	case *plan.Expand:
		if of := k.cols[x.Field]; isTruthList(of) || of == listKind {
			out.cols[x.Field] = itemKind(of)
		}
	case *plan.MvApply:
		result, _ := k.mvApplied(x, nil)
		return result
	default:
		// A sequence gives other rows, and an unread step may do anything.
		return someColumns()
	}
	return out
}

// matches reports whether a column name fits a column of a projection.
func matches(col plan.Col, name string) bool {
	if !col.Glob {
		return col.Name == name
	}
	ok, err := path.Match(col.Name, name)
	return err == nil && ok
}

func (k kinds) projected(x *plan.Project) kinds {
	out := k.clone()
	switch x.Mode {
	case plan.Keep:
		out = kinds{cols: map[string]kind{}}
		for _, col := range x.Cols {
			switch {
			case col.From != nil:
				out.cols[col.Name] = k.of(col.From)
			case col.Glob:
				out.open = k.open
				for name, one := range k.cols {
					if matches(col, name) {
						out.cols[name] = one
					}
				}
			default:
				out.cols[col.Name] = k.cols[col.Name]
			}
		}
	case plan.Drop:
		for _, col := range x.Cols {
			for name := range k.cols {
				if matches(col, name) {
					delete(out.cols, name)
				}
			}
		}
	case plan.Rename:
		for _, col := range x.Cols {
			if old, ok := fieldName(col.From); ok {
				delete(out.cols, old)
			}
		}
		for _, col := range x.Cols {
			out.cols[col.Name] = k.of(col.From)
		}
	}
	return out
}

func (k kinds) aggregated(x *plan.Aggregate) kinds {
	out := k.clone()
	if x.Scope == plan.PerGroup {
		out = kinds{cols: map[string]kind{}}
		// An aggregation that keeps a whole row keeps its columns.
		for _, agg := range x.Aggs {
			if (agg.Fn == plan.AggArgMax || agg.Fn == plan.AggArgMin) && len(agg.Args) == 2 {
				if _, all := agg.Args[1].(*plan.Star); all {
					out = k.clone()
				}
			}
		}
	}
	for _, key := range x.Keys {
		if key.Value != nil {
			out.cols[key.Name] = k.of(key.Value)
		} else {
			out.cols[key.Name] = k.cols[key.Name]
		}
	}
	rowProjection := plan.RowProjection
	if x.Scope == plan.PerGroup {
		rowProjection = plan.RowProjectionShape
	}
	for _, agg := range x.Aggs {
		if projection, ok := rowProjection(agg, x.Keys); ok {
			for _, col := range projection.Cols[len(x.Keys):] {
				out.cols[col.Name] = k.of(col.From)
			}
			continue
		}
		one := unknownKind
		var first plan.Expr
		if len(agg.Args) > 0 {
			first = agg.Args[0]
		}
		switch {
		case countAggs[agg.Fn] || numericAggs[agg.Fn]:
			one = numberKind
		case pickingAggs[agg.Fn] && len(agg.Args) == 1:
			one = k.of(first)
		case (agg.Fn == plan.AggArgMax || agg.Fn == plan.AggArgMin) && len(agg.Args) > 1:
			one = k.of(first)
			for _, arg := range agg.Args[1:] {
				if name, ok := fieldName(arg); ok {
					out.cols[name] = k.cols[name]
				}
			}
		case listAggs[agg.Fn] && first != nil:
			one = k.listOf([]plan.Expr{first})
		}
		out.cols[agg.Name] = one
	}
	return out
}

// isCondition reports a truth value that is a condition, as opposed to one a
// column or a function holds.
func isCondition(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.Match, *plan.In, *plan.InQuery, *plan.IsNull, *plan.IsEmpty:
		return true
	case *plan.Call:
		return x.Fn == plan.FnHasAny || x.Fn == plan.FnHasAll
	}
	return false
}

// choose builds what a truth value stands for where its text will not do:
// whenTrue and whenFalse. A condition is one or the other; a column that holds
// a truth value can be without one, and then stays so. otherwise, when set, is
// what a value stands for that is neither.
func choose(e, whenTrue, whenFalse, otherwise plan.Expr) plan.Expr {
	at := e.Pos()
	if l, ok := e.(*plan.Lit); ok && l.Kind == plan.Bool {
		if l.Text == "true" {
			return whenTrue
		}
		return whenFalse
	}
	if isCondition(e) {
		return &plan.Call{Span: at, Fn: plan.FnIf, Args: []plan.Expr{e, whenTrue, whenFalse}}
	}
	is := func(text string) plan.Expr { return &plan.Cmp{Span: at, Op: plan.Eq, L: e, R: plan.Str(text)} }
	args := []plan.Expr{is("true"), whenTrue, is("false"), whenFalse}
	if otherwise != nil {
		args = append(args, &plan.Lit{Span: at, Kind: plan.Bool, Text: "true"}, otherwise)
	}
	return &plan.Call{Span: at, Fn: plan.FnCase, Args: append(args, &plan.Lit{Span: at, Kind: plan.Null})}
}

// asNumber is the number of a truth value: Kusto's true is 1, false 0. Any
// other value is returned as it is. conversion is what turns a value into the
// number where it may be no truth value.
func (k kinds) asNumber(e, conversion plan.Expr) (plan.Expr, bool) {
	one := func(text string) plan.Expr { return &plan.Lit{Span: e.Pos(), Kind: plan.Int, Text: text} }
	switch k.of(e) {
	case truthKind:
		return choose(e, one("1"), one("0"), nil), true
	case maybeKind:
		if conversion == nil {
			conversion = &plan.Call{Span: e.Pos(), Fn: plan.FnToNumber, Args: []plan.Expr{e}}
		}
		return choose(e, one("1"), one("0"), conversion), true
	}
	return e, false
}

// eitherNote is said where a column that may or may not hold a truth value is
// read as a number. The source gives no number for a text that is none: "If
// the conversion is successful, the result is an integer. Otherwise, the result
// is null" (the toint page).
const eitherNote = `A column that may hold a truth value is read with the text "true" as 1 and "false" as 0; a text column of the source holding these words gives no number there.`

// textNote is said where a query takes the text of a truth value.
const textNote = `The text of a truth value was assumed to be "true" or "false".`

// typedValues rewrites the expressions of a stage for the places that need a
// number.
type typedValues struct {
	p       *printer
	k       kinds
	changed bool
	// subs holds the sub-queries of the stage, which stay as they are: their
	// own stages are typed when they are written.
	subs map[plan.Span]*plan.Pipeline
}

func (t *typedValues) number(e *plan.Expr) {
	if t.k.of(*e) == maybeKind {
		t.p.note((*e).Pos(), "assumed-definition", eitherNote)
	}
	if out, ok := t.k.asNumber(*e, nil); ok {
		*e, t.changed = out, true
	}
}

// text notes a truth value, proven or possible, that is turned into text.
func (t *typedValues) text(at plan.Span, e plan.Expr) {
	if of := t.k.of(e); isTruth(of) || isTruthList(of) {
		t.p.note(at, "assumed-definition", textNote)
	}
}

func (t *typedValues) node(e plan.Expr) plan.Expr {
	refused := func() plan.Expr {
		t.changed = true
		return &plan.OpaqueExpr{Span: e.Pos(), Lang: t.p.lang, Reason: plan.NoEquivalent, What: "bool-number"}
	}
	// No page says that a truth value compares with a number. A column that
	// may be either is compared as the number it stands for.
	compare := func(a, b *plan.Expr) (mixed bool) {
		if t.k.of(*b) != numberKind {
			return false
		}
		if t.k.of(*a) == maybeKind {
			t.number(a)
		}
		return t.k.of(*a) == truthKind
	}
	switch x := e.(type) {
	case *plan.InQuery:
		x.Sub = t.subs[x.Span]
	case *plan.Arith:
		t.number(&x.L)
		t.number(&x.R)
	case *plan.Neg:
		t.number(&x.X)
	case *plan.Cmp:
		if compare(&x.L, &x.R) || compare(&x.R, &x.L) {
			return refused()
		}
	case *plan.In:
		for i := range x.Items {
			if compare(&x.X, &x.Items[i]) || compare(&x.Items[i], &x.X) {
				return refused()
			}
		}
	case *plan.Call:
		switch {
		case (x.Fn == plan.FnToInt || x.Fn == plan.FnToNumber || strings.EqualFold(x.Native, "todecimal")) && len(x.Args) == 1:
			// The number of a truth value needs no conversion.
			if t.k.of(x.Args[0]) == maybeKind {
				t.p.note(x.Span, "assumed-definition", eitherNote)
			}
			if out, ok := t.k.asNumber(x.Args[0], x); ok {
				t.changed = true
				return out
			}
		case numericCalls[x.Fn]:
			for i := range x.Args {
				t.number(&x.Args[i])
			}
		case textCalls[x.Fn] || x.Fn == plan.FnArrayJoin || strings.EqualFold(x.Native, "strcat_delim"):
			for _, arg := range x.Args {
				t.text(x.Span, arg)
			}
		}
	case *plan.Match:
		t.text(x.Span, x.X)
	}
	return e
}

// typed writes a stage of another language with its truth values as numbers
// where numbers are needed. It is the one place that does: every stage is
// passed through it before any of its expressions is written. A stage that
// needs no change is returned as it is.
func (p *printer) typed(st plan.Stage) plan.Stage {
	if !p.foreign() {
		return st
	}
	t := &typedValues{p: p, k: p.kinds, subs: map[plan.Span]*plan.Pipeline{}}
	for _, e := range plan.StageExprs(st) {
		plan.Walk(e, func(n plan.Expr) {
			if q, ok := n.(*plan.InQuery); ok {
				t.subs[q.Span] = q.Sub
			}
		})
	}
	rewrite := func(e plan.Expr) plan.Expr { return plan.Map(e, t.node) }
	var out plan.Stage
	switch x := st.(type) {
	// Their expressions are in their sub-queries.
	case *plan.Join, *plan.Union:
		return st
	case *plan.MvApply:
		// Only the item value reads the outer row. The child pipeline is
		// typed later with its own prefix, including any shadowed columns.
		c := *x
		c.Value = rewrite(c.Value)
		out = &c
	case *plan.Extend:
		// With an order, a value reads the columns set before it.
		c := *x
		c.Sets = append([]plan.Assign(nil), x.Sets...)
		seen := p.kinds.clone()
		for i := range c.Sets {
			if x.Sequential {
				t.k = seen
			}
			one := t.k.of(c.Sets[i].Value)
			c.Sets[i].Value = rewrite(c.Sets[i].Value)
			seen.cols[c.Sets[i].Name] = one
		}
		out = &c
	case *plan.Lookup:
		c := *x
		c.Out = append([]plan.Col(nil), x.Out...)
		for i := range c.Out {
			if c.Out[i].From != nil {
				c.Out[i].From = rewrite(c.Out[i].From)
			}
		}
		out = &c
	default:
		out = plan.MapStage(st, t.node)
	}
	if a, ok := out.(*plan.Aggregate); ok {
		for i := range a.Aggs {
			if numericAggs[a.Aggs[i].Fn] && len(a.Aggs[i].Args) > 0 {
				t.number(&a.Aggs[i].Args[0])
			}
		}
	}
	if !t.changed {
		return st
	}
	return out
}

// jsonValue writes a value inside a JSON builder, where a truth value is a
// Boolean and not its text.
func (p *printer) jsonValue(e plan.Expr) (piece, *emit.Cannot) {
	if l, ok := e.(*plan.Lit); ok && l.Kind == plan.Bool {
		return atomic(l.Text + "()"), nil
	}
	if c, ok := e.(*plan.Call); ok && p.holdsTruth(c) {
		switch c.Fn {
		case plan.FnArray:
			parts := make([]string, len(c.Args))
			for i, item := range c.Args {
				v, no := p.jsonValue(item)
				if no != nil {
					return v, no
				}
				parts[i] = v.text
			}
			return atomic("json_array(" + strings.Join(parts, ", ") + ")"), nil
		case plan.FnIf, plan.FnCase, plan.FnCoalesce:
			// The values the call gives are JSON values themselves; its
			// conditions are written as they are.
			wrapped := *c
			wrapped.Args = append([]plan.Expr(nil), c.Args...)
			for i, arg := range wrapped.Args {
				if !isValue(c, i) {
					continue
				}
				if l, ok := arg.(*plan.Lit); ok && l.Kind == plan.Null {
					continue
				}
				v, no := p.jsonValue(arg)
				if no != nil {
					return v, no
				}
				wrapped.Args[i] = &plan.OpaqueExpr{Span: arg.Pos(), Lang: plan.SPL, Text: v.text}
			}
			return p.value(&wrapped)
		}
	}
	if p.foreign() && isTruth(p.kinds.of(e)) {
		native := func(text string) plan.Expr { return &plan.OpaqueExpr{Span: e.Pos(), Lang: plan.SPL, Text: text} }
		var otherwise plan.Expr
		if p.kinds.of(e) == maybeKind {
			p.note(e.Pos(), "assumed-definition", eitherNote)
			otherwise = e
		}
		return p.value(choose(e, native("true()"), native("false()"), otherwise))
	}
	return p.value(e)
}

// isValue reports whether argument i of a conditional call is one of the
// values it gives, and not a condition.
func isValue(c *plan.Call, i int) bool {
	switch c.Fn {
	case plan.FnIf:
		return i > 0
	case plan.FnCase:
		return i%2 == 1 || i == len(c.Args)-1
	}
	return true
}

// holdsTruth reports a list or a conditional with a truth value among what it
// gives, at any depth.
func (p *printer) holdsTruth(c *plan.Call) bool {
	switch c.Fn {
	case plan.FnArray, plan.FnIf, plan.FnCase, plan.FnCoalesce:
	default:
		return false
	}
	for i, item := range c.Args {
		if !isValue(c, i) {
			continue
		}
		if l, ok := item.(*plan.Lit); ok && l.Kind == plan.Bool {
			return true
		}
		if p.foreign() && p.kinds.of(item) == truthKind {
			return true
		}
		if sub, ok := item.(*plan.Call); ok && p.holdsTruth(sub) {
			return true
		}
	}
	return false
}
