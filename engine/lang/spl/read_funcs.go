package spl

import (
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type signature struct {
	fn       string
	min, max int // max -1: any number
}

// functions whose arguments and result are those of the canonical function.
var functions = map[string]signature{
	"lower": {plan.FnLower, 1, 1}, "upper": {plan.FnUpper, 1, 1}, "len": {plan.FnLen, 1, 1},
	"replace": {plan.FnReplaceRe, 3, 3}, "split": {plan.FnSplit, 2, 2},
	"trim": {plan.FnTrim, 1, 1}, "ltrim": {plan.FnLTrim, 1, 1}, "rtrim": {plan.FnRTrim, 1, 1},
	"tostring": {plan.FnToString, 1, 1}, "tonumber": {plan.FnToNumber, 1, 1},
	"coalesce": {plan.FnCoalesce, 1, -1}, "urldecode": {plan.FnURLDecode, 1, 1},
	"abs": {plan.FnAbs, 1, 1}, "round": {plan.FnRound, 1, 2}, "floor": {plan.FnFloor, 1, 1},
	"ceil": {plan.FnCeil, 1, 1}, "ceiling": {plan.FnCeil, 1, 1}, "sqrt": {plan.FnSqrt, 1, 1},
	"pow": {plan.FnPow, 2, 2}, "exp": {plan.FnExp, 1, 1}, "ln": {plan.FnLn, 1, 1},
	"min": {plan.FnMinOf, 1, -1}, "max": {plan.FnMaxOf, 1, -1},
	"strftime": {plan.FnFormatTime, 2, 2}, "strptime": {plan.FnParseTime, 2, 2}, "now": {plan.FnNow, 0, 0},
	"mvcount": {plan.FnArrayLen, 1, 1}, "mvjoin": {plan.FnArrayJoin, 2, 2}, "mvdedup": {plan.FnArrayDistinct, 1, 1},
	"mvsort": {plan.FnArraySort, 1, 1}, "mvappend": {plan.FnArrayConcat, 1, -1},
	"md5": {plan.FnMD5, 1, 1}, "sha1": {plan.FnSHA1, 1, 1}, "sha256": {plan.FnSHA256, 1, 1}, "sha512": {plan.FnSHA512, 1, 1},
}

func intValue(e plan.Expr) (int, bool) {
	l, ok := e.(*plan.Lit)
	if !ok || l.Kind != plan.Int {
		return 0, false
	}
	n, err := strconv.Atoi(l.Text)
	return n, err == nil
}

// testArity reports whether a test function has the arguments that make it a
// test; truth and function rely on the same answer, or they would call each
// other without end.
func testArity(name string, n int) bool {
	switch name {
	case "isnull", "isnotnull":
		return n == 1
	case "in":
		return n > 1
	}
	return n == 2
}

// function lowers a function call. A function with no exact canonical form
// keeps its own name.
func (r *reader) function(n *node) plan.Expr {
	span := n.span()
	name := strings.ToLower(n.name)
	switch name {
	case "isnull", "isnotnull", "like", "match", "cidrmatch", "in":
		if testArity(name, len(n.kids)) {
			return plan.Simplify(r.truth(n).T)
		}
	case "if":
		if len(n.kids) == 3 {
			return call(plan.FnIf, n.name, span, plan.Simplify(r.truth(n.kids[0]).T), r.value(n.kids[1]), r.value(n.kids[2]))
		}
	case "case":
		if len(n.kids) >= 2 && len(n.kids)%2 == 0 {
			var args []plan.Expr
			var fallback plan.Expr = &plan.Lit{Kind: plan.Null}
			for i := 0; i < len(n.kids); i += 2 {
				value := r.value(n.kids[i+1])
				if i+2 == len(n.kids) && always(n.kids[i]) {
					fallback = value
					break
				}
				args = append(args, plan.Simplify(r.truth(n.kids[i]).T), value)
			}
			return call(plan.FnCase, n.name, span, append(args, fallback)...)
		}
	}
	args := make([]plan.Expr, len(n.kids))
	for i, k := range n.kids {
		args[i] = r.value(k)
	}
	switch name {
	case "true", "false":
		if len(args) == 0 {
			return &plan.Lit{Span: span, Kind: plan.Bool, Text: name}
		}
	case "null":
		if len(args) == 0 {
			return &plan.Lit{Span: span, Kind: plan.Null}
		}
	case "substr":
		// SPL counts from 1; the model from 0.
		if len(args) == 2 || len(args) == 3 {
			if start, ok := intValue(args[1]); ok && start > 0 {
				args[1] = &plan.Lit{Span: args[1].Pos(), Kind: plan.Int, Text: strconv.Itoa(start - 1)}
				return call(plan.FnSubstr, n.name, span, args...)
			}
		}
	case "json_extract_exact":
		if len(args) == 2 {
			if key, ok := args[1].(*plan.Lit); ok && key.Kind == plan.String {
				object := call(plan.FnParseJSON, n.name, span, args[0])
				return &plan.Index{Span: span, X: object, Key: key}
			}
		}
	case "mvindex":
		if len(args) == 2 || len(args) == 3 {
			start, ok := intValue(args[1])
			if ok && start >= 0 {
				if len(args) == 2 {
					return &plan.Index{Span: span, X: args[0], Key: args[1]}
				}
				if end, ok := intValue(args[2]); ok && end >= 0 {
					return call(plan.FnArraySlice, n.name, span, args...)
				}
			}
		}
	case "log":
		if len(args) == 1 {
			return call(plan.FnLog10, n.name, span, args...)
		}
		if len(args) == 2 {
			switch base, _ := intValue(args[1]); base {
			case 10:
				return call(plan.FnLog10, n.name, span, args[0])
			case 2:
				return call(plan.FnLog2, n.name, span, args[0])
			}
		}
	case "relative_time":
		if len(args) == 2 {
			if spec, ok := args[1].(*plan.Lit); ok && spec.Kind == plan.String {
				if out, ok := relativeTime(spec.Text, args[0], span); ok {
					return out
				}
			}
		}
	default:
		if s, ok := functions[name]; ok && len(args) >= s.min && (s.max < 0 || len(args) <= s.max) {
			return call(s.fn, n.name, span, args...)
		}
	}
	return call("", n.name, span, args...)
}

// always reports a case condition that every row meets: true() or 1==1.
func always(n *node) bool {
	if n.op == "call" {
		return strings.EqualFold(n.name, "true") && len(n.kids) == 0
	}
	return n.op == "cmp" && (n.name == "=" || n.name == "==") && n.kids[0].op == "num" && n.kids[1].op == "num" && n.kids[0].name == n.kids[1].name
}
