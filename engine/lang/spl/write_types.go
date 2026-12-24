package spl

// The model has no types, and a field of SPL holds text and numbers only. A
// truth value a query computes is written as the text "true" or "false", so
// every place that needs a number or a JSON Boolean has to know which values
// are truth values. This file tells that from the plan.

import (
	"maps"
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
)

// kinds holds what is known of the columns a query has computed.
type kinds map[string]kind

var (
	textCalls = map[string]bool{plan.FnToString: true, plan.FnConcat: true, plan.FnLower: true,
		plan.FnUpper: true, plan.FnSubstr: true, plan.FnReplace: true, plan.FnTrim: true}
	truthCalls   = map[string]bool{plan.FnToBool: true, plan.FnHasAny: true, plan.FnHasAll: true}
	numberCalls  = map[string]bool{plan.FnToInt: true, plan.FnToNumber: true, plan.FnLen: true, plan.FnArrayLen: true}
	numericCalls = map[string]bool{plan.FnAbs: true, plan.FnRound: true, plan.FnFloor: true, plan.FnCeil: true,
		plan.FnSqrt: true, plan.FnPow: true, plan.FnExp: true, plan.FnLog10: true, plan.FnLog2: true}
	numericAggs = map[string]bool{plan.AggSum: true, plan.AggAvg: true, plan.AggPercentile: true,
		plan.AggMedian: true, plan.AggStdev: true, plan.AggVariance: true}
	countAggs = map[string]bool{plan.AggCount: true, plan.AggDCount: true}
	// pickingAggs give one of the values of their group.
	pickingAggs = map[string]bool{plan.AggMin: true, plan.AggMax: true, plan.AggFirst: true, plan.AggLast: true, plan.AggAny: true}
)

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
		return k[x.Name]
	case *plan.Call:
		switch {
		case strings.EqualFold(x.Native, "todecimal"):
			return numberKind
		case truthCalls[x.Fn]:
			return truthKind
		case textCalls[x.Fn]:
			return textKind
		case numberCalls[x.Fn]:
			return numberKind
		case x.Fn == plan.FnIf && len(x.Args) == 3:
			return k.common(x.Args[1:])
		case x.Fn == plan.FnCase:
			var values []plan.Expr
			for i := 1; i < len(x.Args); i += 2 {
				values = append(values, x.Args[i])
			}
			return k.common(append(values, x.Args[len(x.Args)-1]))
		case x.Fn == plan.FnCoalesce:
			return k.common(x.Args)
		}
	}
	return unknownKind
}

// common is the kind all the values have. A null has the kind of the others.
func (k kinds) common(values []plan.Expr) kind {
	out := unknownKind
	for _, v := range values {
		if l, ok := v.(*plan.Lit); ok && l.Kind == plan.Null {
			continue
		}
		one := k.of(v)
		if one == unknownKind || out != unknownKind && one != out {
			return unknownKind
		}
		out = one
	}
	return out
}

// kindsAfter follows the columns of a pipeline through its stages.
func kindsAfter(source *plan.Source, stages []plan.Stage) kinds {
	out := kinds{}
	if source != nil {
		for _, sub := range source.Sub {
			out.add(columnKinds(sub))
		}
	}
	for _, st := range stages {
		out = out.through(st)
	}
	return out
}

func columnKinds(p *plan.Pipeline) kinds {
	if p == nil {
		return kinds{}
	}
	return kindsAfter(p.Source, p.Stages)
}

// add takes the columns that rows from elsewhere bring.
func (k kinds) add(others kinds) {
	for name, one := range others {
		if _, known := k[name]; !known {
			k[name] = one
		}
	}
}

func (k kinds) through(st plan.Stage) kinds {
	out := maps.Clone(k)
	switch x := st.(type) {
	case *plan.Extend:
		for _, set := range x.Sets {
			from := k
			if x.Sequential {
				from = out
			}
			out[set.Name] = from.of(set.Value)
		}
	case *plan.Extract:
		for _, name := range x.Names {
			out[name] = textKind
		}
	case *plan.Expand:
		delete(out, x.Field)
	case *plan.Project:
		if x.Mode == plan.Keep {
			out = kinds{}
		}
		for _, col := range x.Cols {
			switch {
			case x.Mode == plan.Drop:
				delete(out, col.Name)
			case col.From != nil:
				out[col.Name] = k.of(col.From)
			case x.Mode == plan.Keep:
				out[col.Name] = k[col.Name]
			}
		}
	case *plan.Aggregate:
		if x.Scope == plan.PerGroup {
			out = kinds{}
		}
		for _, key := range x.Keys {
			if key.Value != nil {
				out[key.Name] = k.of(key.Value)
			} else {
				out[key.Name] = k[key.Name]
			}
		}
		for _, agg := range x.Aggs {
			switch {
			case countAggs[agg.Fn] || numericAggs[agg.Fn]:
				out[agg.Name] = numberKind
			case pickingAggs[agg.Fn] && len(agg.Args) == 1:
				out[agg.Name] = k.of(agg.Args[0])
			default:
				delete(out, agg.Name)
			}
		}
	case *plan.Join:
		out.add(columnKinds(x.Right))
	case *plan.Lookup:
		out.add(columnKinds(x.Right))
	}
	return out
}

// isCondition reports a truth value that is a condition, as opposed to one a column
// or a function holds.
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
// a truth value can be without one, and then stays so.
func choose(e plan.Expr, whenTrue, whenFalse plan.Expr) plan.Expr {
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
	return &plan.Call{Span: at, Fn: plan.FnCase, Args: []plan.Expr{
		is("true"), whenTrue, is("false"), whenFalse, &plan.Lit{Span: at, Kind: plan.Null}}}
}

// asNumber is the number of a truth value: Kusto's true is 1, false 0. Any
// other value is returned as it is.
func (k kinds) asNumber(e plan.Expr) (plan.Expr, bool) {
	if k.of(e) != truthKind {
		return e, false
	}
	one := func(text string) plan.Expr { return &plan.Lit{Span: e.Pos(), Kind: plan.Int, Text: text} }
	return choose(e, one("1"), one("0")), true
}

// textNote is said where a query takes the text of a truth value.
const textNote = `The text of a truth value was assumed to be "true" or "false".`

// typedValues rewrites one expression for the places that need a number.
type typedValues struct {
	p       *printer
	k       kinds
	changed bool
}

func (t *typedValues) number(e *plan.Expr) {
	if out, ok := t.k.asNumber(*e); ok {
		*e, t.changed = out, true
	}
}

func (t *typedValues) node(e plan.Expr) plan.Expr {
	// No page says that a truth value compares with a number.
	mixed := func(a, b plan.Expr) bool { return t.k.of(a) == truthKind && t.k.of(b) == numberKind }
	refused := func() plan.Expr {
		t.changed = true
		return &plan.OpaqueExpr{Span: e.Pos(), Lang: t.p.lang, Reason: plan.NoEquivalent, What: "bool-number"}
	}
	switch x := e.(type) {
	case *plan.Arith:
		t.number(&x.L)
		t.number(&x.R)
	case *plan.Neg:
		t.number(&x.X)
	case *plan.Cmp:
		if mixed(x.L, x.R) || mixed(x.R, x.L) {
			return refused()
		}
	case *plan.In:
		for _, item := range x.Items {
			if mixed(x.X, item) || mixed(item, x.X) {
				return refused()
			}
		}
	case *plan.Call:
		switch {
		case (x.Fn == plan.FnToInt || x.Fn == plan.FnToNumber || strings.EqualFold(x.Native, "todecimal")) && len(x.Args) == 1:
			// The number of a truth value needs no conversion.
			if out, ok := t.k.asNumber(x.Args[0]); ok {
				t.changed = true
				return out
			}
		case numericCalls[x.Fn]:
			for i := range x.Args {
				t.number(&x.Args[i])
			}
		case x.Fn == plan.FnToString || x.Fn == plan.FnConcat || strings.EqualFold(x.Native, "strcat_delim"):
			for _, arg := range x.Args {
				if t.k.of(arg) == truthKind {
					t.p.note(x.Span, "assumed-definition", textNote)
				}
			}
		}
	}
	return e
}

// typed writes a stage of another language with its truth values as numbers
// where numbers are needed. A stage that needs no change is returned as it is.
func (p *printer) typed(st plan.Stage) plan.Stage {
	if !p.foreign() {
		return st
	}
	t := &typedValues{p: p, k: p.kinds}
	rewrite := func(e plan.Expr) plan.Expr { return plan.Map(e, t.node) }
	var out plan.Stage
	switch x := st.(type) {
	case *plan.Filter:
		c := *x
		c.Cond = rewrite(x.Cond)
		out = &c
	case *plan.Extend:
		c := *x
		c.Sets = append([]plan.Assign(nil), x.Sets...)
		seen := maps.Clone(p.kinds)
		for i := range c.Sets {
			if x.Sequential {
				t.k = seen
			}
			seen[c.Sets[i].Name] = t.k.of(c.Sets[i].Value)
			c.Sets[i].Value = rewrite(c.Sets[i].Value)
		}
		out = &c
	case *plan.Aggregate:
		c := *x
		c.Keys = append([]plan.Key(nil), x.Keys...)
		for i := range c.Keys {
			if c.Keys[i].Value != nil {
				c.Keys[i].Value = rewrite(c.Keys[i].Value)
			}
		}
		c.Aggs = append([]plan.Agg(nil), x.Aggs...)
		for i := range c.Aggs {
			agg := &c.Aggs[i]
			agg.Args = append([]plan.Expr(nil), agg.Args...)
			for j := range agg.Args {
				agg.Args[j] = rewrite(agg.Args[j])
			}
			if numericAggs[agg.Fn] && len(agg.Args) > 0 {
				t.number(&agg.Args[0])
			}
			if agg.Cond != nil {
				agg.Cond = rewrite(agg.Cond)
			}
		}
		out = &c
	default:
		return st
	}
	if !t.changed {
		return st
	}
	return out
}

// jsonValue writes a value inside a JSON builder, where a truth value is a
// Boolean and not its text.
func (p *printer) jsonValue(e plan.Expr) (piece, *emit.Cannot) {
	if p.foreign() && p.kinds.of(e) == truthKind {
		native := func(text string) plan.Expr { return &plan.OpaqueExpr{Span: e.Pos(), Lang: plan.SPL, Text: text} }
		return p.value(choose(e, native("true()"), native("false()")))
	}
	if c, ok := e.(*plan.Call); ok && c.Fn == plan.FnArray && p.holdsTruth(c) {
		parts := make([]string, len(c.Args))
		for i, item := range c.Args {
			v, no := p.jsonValue(item)
			if no != nil {
				return v, no
			}
			parts[i] = v.text
		}
		return atomic("json_array(" + strings.Join(parts, ", ") + ")"), nil
	}
	return p.value(e)
}

// holdsTruth reports a list with a truth value among its members, at any
// depth.
func (p *printer) holdsTruth(c *plan.Call) bool {
	for _, item := range c.Args {
		if p.kinds.of(item) == truthKind {
			return true
		}
		if sub, ok := item.(*plan.Call); ok && sub.Fn == plan.FnArray && p.holdsTruth(sub) {
			return true
		}
	}
	return false
}
