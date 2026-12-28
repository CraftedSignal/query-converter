package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// total reports whether e has a value exactly when every field it reads has
// one, so that "the fields are present" says when a test of it is known.
func total(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Field, *plan.Lit, nil:
		return true
	case *plan.Call:
		switch x.Fn {
		case plan.FnLower, plan.FnUpper, plan.FnLen, plan.FnConcat, plan.FnReplaceRe, plan.FnToString, plan.FnTrim, plan.FnLTrim, plan.FnRTrim:
			for _, a := range x.Args {
				if !total(a) {
					return false
				}
			}
			return true
		}
	}
	return false
}

// uncased is the operand under lower and upper, which have a value exactly
// when it has one.
func uncased(e plan.Expr) plan.Expr {
	for {
		c, ok := e.(*plan.Call)
		if !ok || len(c.Args) != 1 || (c.Fn != plan.FnLower && c.Fn != plan.FnUpper) {
			return e
		}
		e = c.Args[0]
	}
}

// known is the truth of a test whose result is unknown when an operand has no
// value.
func known(test plan.Expr, span plan.Span, operands ...plan.Expr) plan.Truth {
	var guards []plan.Expr
	all := true
	for _, o := range operands {
		all = all && total(o)
	}
	if all {
		return plan.Truth{T: test, F: &plan.Not{Span: span, X: test, Strict: true}}
	}
	for _, o := range operands {
		if _, lit := o.(*plan.Lit); !lit {
			guards = append(guards, &plan.Not{Span: span, X: &plan.IsNull{Span: span, X: uncased(o)}})
		}
	}
	return plan.Truth{T: test, F: plan.AndOf(append(guards, plan.NotOf(test))...)}
}

var mirrored = map[plan.CmpOp]plan.CmpOp{plan.Eq: plan.Eq, plan.Lt: plan.Gt, plan.Gt: plan.Lt, plan.Le: plan.Ge, plan.Ge: plan.Le}

// truth lowers a node used as a condition. SPL compares case-sensitively here
// and a comparison with a missing value is unknown.
func (r *reader) truth(n *node) plan.Truth {
	span := n.span()
	switch n.op {
	case "and":
		return plan.TAnd(r.truth(n.kids[0]), r.truth(n.kids[1]))
	case "or":
		return plan.TOr(r.truth(n.kids[0]), r.truth(n.kids[1]))
	case "xor":
		a, b := r.truth(n.kids[0]), r.truth(n.kids[1])
		return plan.TOr(plan.TAnd(a, plan.TNot(b)), plan.TAnd(plan.TNot(a), b))
	case "not":
		return plan.TNot(r.truth(n.kids[0]))
	case "cmp":
		left, right := r.value(n.kids[0]), r.value(n.kids[1])
		op, negated := plan.Eq, false
		switch n.name {
		case "!=":
			negated = true
		case "<":
			op = plan.Lt
		case "<=":
			op = plan.Le
		case ">":
			op = plan.Gt
		case ">=":
			op = plan.Ge
		}
		if _, lit := left.(*plan.Lit); lit {
			if _, both := right.(*plan.Lit); !both {
				left, right, op = right, left, mirrored[op]
			}
		}
		t := known(&plan.Cmp{Span: span, Op: op, L: left, R: right}, span, left, right)
		if negated {
			return plan.TNot(t)
		}
		return t
	case "like":
		return r.like(n, n.kids[0], n.kids[1])
	case "in":
		return r.in(n, n.kids[0], n.kids[1:])
	case "macro", "sub":
		return plan.Known(r.value(n))
	case "call":
		name := strings.ToLower(n.name)
		if (name == "true" || name == "false") && len(n.kids) == 0 {
			return plan.Known(r.value(n))
		}
		if !testArity(name, len(n.kids)) {
			break
		}
		switch name {
		case "isnull", "isnotnull":
			x := r.value(n.kids[0])
			test := plan.TNot(plan.Known(&plan.IsNull{Span: span, X: x}))
			if has, ok, _ := found(x); ok {
				test = plan.Known(has)
			}
			if name == "isnull" {
				return plan.TNot(test)
			}
			return test
		case "like":
			return r.like(n, n.kids[0], n.kids[1])
		case "match":
			x, re := r.value(n.kids[0]), r.value(n.kids[1])
			if test, value, ok := valueMatch(x, re, span); ok {
				return known(test, span, x, value)
			}
			return known(&plan.Match{Span: span, Kind: plan.Regex, X: x, Pattern: re, Flavor: plan.SPL}, span, x, re)
		case "cidrmatch":
			network, x := r.value(n.kids[0]), r.value(n.kids[1])
			return known(&plan.Match{Span: span, Kind: plan.CIDR, X: x, Pattern: network}, span, x, network)
		case "in":
			return r.in(n, n.kids[0], n.kids[1:])
		}
	case "num", "str":
		return plan.Known(r.value(n))
	}
	x := r.value(n)
	if _, ok := x.(*plan.OpaqueExpr); ok {
		return plan.Known(x)
	}
	return known(x, span, x)
}

func (r *reader) in(n, subject *node, items []*node) plan.Truth {
	x := r.value(subject)
	values := make([]plan.Expr, len(items))
	for i, item := range items {
		values[i] = r.value(item)
	}
	return known(&plan.In{Span: n.span(), X: x, Items: values}, n.span(), append([]plan.Expr{x}, values...)...)
}

// like reads a LIKE pattern: % any characters, _ one character.
func (r *reader) like(n, subject, operand *node) plan.Truth {
	span := n.span()
	x := r.value(subject)
	// A test of the lower-case value ignores letter case.
	ci := false
	if c, ok := x.(*plan.Call); ok && c.Fn == plan.FnLower && len(c.Args) == 1 {
		x, ci = c.Args[0], true
	}
	kept := plan.Known(&plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: r.text[span.Start:span.End], Reason: plan.NotMapped, What: "like"})
	if operand.op != "str" {
		return kept
	}
	toks, ok := likePattern(operand.name)
	if !ok {
		return kept
	}
	if strings.Contains(operand.name, `\\`) {
		r.q.Notes = append(r.q.Notes, plan.Notef(span, "function-nuance", "Splunk's like page does not say whether a double backslash is one backslash or two; it is read as two."))
	}
	at := operand.span()
	var test plan.Expr
	kind, text := shape(toks)
	for _, t := range toks {
		if t.One {
			kind = plan.Glob
		}
	}
	switch {
	case len(toks) == 1 && toks[0].Any:
		return known(&plan.Not{Span: span, X: &plan.IsNull{Span: span, X: x}}, span, x)
	case kind == "":
		test = &plan.Cmp{Span: span, Op: plan.Eq, L: x, R: &plan.Lit{Span: at, Kind: plan.String, Text: text}, CI: ci}
	case kind == plan.Glob:
		test = &plan.Match{Span: span, Kind: plan.Glob, X: x, Glob: toks, CI: ci}
	default:
		test = &plan.Match{Span: span, Kind: kind, X: x, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: text}, CI: ci}
	}
	return known(test, span, x)
}

// likePattern decodes a LIKE pattern. A backslash before % or _ makes it
// literal; before another character it is a character of the value. A double
// backslash has two readings, so it is refused.
func likePattern(s string) ([]plan.GlobTok, bool) {
	var out []plan.GlobTok
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, plan.GlobTok{Lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && (s[i+1] == '%' || s[i+1] == '_'):
			i++
			lit.WriteByte(s[i])
		case c == '\\' && i+1 < len(s) && s[i+1] == '\\':
			// Splunk's like page names % and _ as wildcards and does not say
			// whether a backslash escapes itself; two backslashes are read as
			// two characters of the value.
			lit.WriteString(`\\`)
			i++
		case c == '%':
			flush()
			if n := len(out); n == 0 || !out[n-1].Any {
				out = append(out, plan.GlobTok{Any: true})
			}
		case c == '_':
			flush()
			out = append(out, plan.GlobTok{One: true})
		default:
			lit.WriteByte(c)
		}
	}
	flush()
	return out, true
}

// value lowers a node used as a value.
func (r *reader) value(n *node) plan.Expr {
	span := n.span()
	switch n.op {
	case "field":
		return &plan.Field{Span: span, Name: n.name}
	case "str":
		return &plan.Lit{Span: span, Kind: plan.String, Text: n.name}
	case "num":
		kind := plan.Int
		if strings.Contains(n.name, ".") {
			kind = plan.Float
		}
		return &plan.Lit{Span: span, Kind: kind, Text: n.name}
	case "neg":
		x := r.value(n.kids[0])
		if l, ok := x.(*plan.Lit); ok && (l.Kind == plan.Int || l.Kind == plan.Float) && !strings.HasPrefix(l.Text, "-") {
			return &plan.Lit{Span: span, Kind: l.Kind, Text: "-" + l.Text}
		}
		return &plan.Neg{Span: span, X: x}
	case "macro":
		return &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: n.name, Reason: plan.External, What: "macro:" + macroName(strings.Trim(n.name, "`"))}
	case "sub":
		if n.sub.kind == tSub {
			out := r.subsearch(n.sub)
			if q, ok := out.(*plan.InQuery); ok {
				q.Span = span
				if len(n.kids) > 0 {
					q.X = r.value(n.kids[0])
				}
				return q
			}
		}
		return &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: r.text[span.Start:span.End], Reason: plan.NotMapped, What: "subsearch"}
	case ".", "+":
		left, right := r.value(n.kids[0]), r.value(n.kids[1])
		// + joins only two strings, so a string literal on a side decides it.
		if n.op == "+" && !textual(left) && !textual(right) {
			return &plan.Arith{Span: span, Op: "+", L: left, R: right}
		}
		var args []plan.Expr
		for _, x := range []plan.Expr{left, right} {
			if c, ok := x.(*plan.Call); ok && c.Fn == plan.FnConcat {
				args = append(args, c.Args...)
				continue
			}
			args = append(args, x)
		}
		return call(plan.FnConcat, ".", span, args...)
	case "-", "*", "/", "%":
		a := &plan.Arith{Span: span, Op: n.op, L: r.value(n.kids[0]), R: r.value(n.kids[1])}
		if out, ok := multipleBelow(a); ok {
			return out
		}
		if out, ok := pieces(a); ok {
			return out
		}
		if randomFraction(a) {
			return call(plan.FnRand, "random", span)
		}
		return a
	case "call":
		return r.function(n)
	}
	return plan.Simplify(r.truth(n).T)
}

// randomRange is the count of the whole numbers random() gives.
const randomRange = "2147483648"

// randomFraction reports random() scaled to a number from 0 to below 1.
func randomFraction(a *plan.Arith) bool {
	c, random := a.L.(*plan.Call)
	l, written := a.R.(*plan.Lit)
	return a.Op == "/" && random && c.Fn == "" && len(c.Args) == 0 && strings.EqualFold(c.Native, "random") && written && l.Text == randomRange
}

func textual(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Lit:
		return x.Kind == plan.String
	case *plan.Call:
		return x.Fn == plan.FnConcat
	}
	return false
}
