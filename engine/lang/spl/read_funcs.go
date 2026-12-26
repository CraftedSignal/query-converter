package spl

import (
	"slices"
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
	"sin": {plan.FnSin, 1, 1}, "cos": {plan.FnCos, 1, 1}, "tan": {plan.FnTan, 1, 1},
	"asin": {plan.FnAsin, 1, 1}, "acos": {plan.FnAcos, 1, 1}, "atan": {plan.FnAtan, 1, 1},
	"atan2": {plan.FnAtan2, 2, 2}, "pi": {plan.FnPi, 0, 0},
	"bit_and": {plan.FnBitAnd, 2, 2}, "bit_or": {plan.FnBitOr, 2, 2}, "bit_xor": {plan.FnBitXor, 2, 2},
	"bit_not": {plan.FnBitNot, 1, 1}, "bit_shift_left": {plan.FnShiftLeft, 2, 2}, "bit_shift_right": {plan.FnShiftRight, 2, 2},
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
	if name == "coalesce" {
		if out, ok := r.timeOfText(n); ok {
			return out
		}
	}
	switch name {
	case "isnull", "isnotnull", "like", "match", "cidrmatch", "in":
		if testArity(name, len(n.kids)) {
			return plan.Simplify(r.truth(n).T)
		}
	case "if":
		if len(n.kids) == 3 {
			if out, ok := r.capture(n); ok {
				return out
			}
			args := []plan.Expr{plan.Simplify(r.truth(n.kids[0]).T), r.value(n.kids[1]), r.value(n.kids[2])}
			if out, ok := truncated(args, span); ok {
				return out
			}
			if out, ok := timeBetween(args, span); ok {
				return out
			}
			return call(plan.FnIf, n.name, span, args...)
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
	switch {
	case name == "json_object" && len(args)%2 == 0:
		return call(plan.FnBag, n.name, span, args...)
	case name == "strptime" && len(args) == 2:
		if out, ok := momentOf(args, span); ok {
			return out
		}
	}
	// The number strftime writes for a part of a time is that part.
	if part, ok := timePart(args, span, n.name); name == "tonumber" && ok {
		return part
	}
	if name == "mvappend" && len(args) > 0 && !slices.ContainsFunc(args, notLiteral) {
		return call(plan.FnArray, n.name, span, args...)
	}
	if name == "json_array" {
		return call(plan.FnArray, n.name, span, args...)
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
	case "printf":
		if pieces, ok := printfPieces(args, span); ok {
			return call(plan.FnConcat, n.name, span, pieces...)
		}
	case "substr":
		// SPL counts from 1; the model from 0.
		if len(args) == 2 || len(args) == 3 {
			if start, ok := intValue(args[1]); !ok || start > 0 {
				args[1] = fromZero(args[1])
				return call(plan.FnSubstr, n.name, span, args...)
			}
		}
	case "json_extract_exact":
		// With one key, it is the member of exactly that name, written or
		// given by a value.
		if len(args) == 2 {
			if key := args[1]; notLiteral(key) || isString(key) {
				object := call(plan.FnParseJSON, n.name, span, args[0])
				return &plan.Index{Span: span, X: object, Key: key}
			}
		}
	case "json_extract", "spath":
		if len(args) == 2 {
			if path, ok := stringLit(args[1]); ok {
				if out, ok := jsonMembers(call(plan.FnParseJSON, n.name, span, args[0]), path, span); ok {
					return out
				}
			}
		}
	case "mvindex":
		// Both SPL and the model count a negative position from the end.
		if len(args) == 2 {
			if _, text := stringLit(args[1]); !text {
				x := args[0]
				// An item of an array of JSON text is that item of the
				// parsed text, which says how it was taken.
				if c, ok := x.(*plan.Call); ok && c.Fn == "" && strings.EqualFold(c.Native, "json_array_to_mv") && len(c.Args) == 1 {
					// The keys of an object, taken out of the array
					// json_keys gives, are a list already.
					if keys, ok := c.Args[0].(*plan.Call); ok && keys.Fn == "" && strings.EqualFold(keys.Native, "json_keys") && len(keys.Args) == 1 {
						x = call(plan.FnBagKeys, strings.ToLower(keys.Native), c.Span, keys.Args[0])
					} else {
						x = call(plan.FnParseJSON, strings.ToLower(c.Native), c.Span, c.Args[0])
					}
				}
				return &plan.Index{Span: span, X: x, Key: args[1]}
			}
		}
		if len(args) == 3 {
			return call(plan.FnArraySlice, n.name, span, args...)
		}
	case "mvfind":
		if len(args) == 2 {
			if !anchoredLiteral(args[1]) {
				r.q.Notes = append(r.q.Notes, plan.Notef(span, "function-nuance", "mvfind matches a regular expression; the plan holds the value as it is."))
			}
			return call(plan.FnArrayIndexOf, n.name, span, args...)
		}
	case "mvfilter":
		// "filters a multivalue field based on an arbitrary Boolean expression";
		// the predicate "can reference ONLY ONE field at a time"
		// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/evaluation-functions/multivalue-eval-functions).
		if len(args) == 1 {
			fields := plan.Reads(args[0])
			if len(fields) == 1 {
				return call(plan.FnMvfilter, n.name, span, &plan.Field{Span: span, Name: fields[0]}, args[0])
			}
		}
	case "mvzip":
		// "combines the values in two multivalue fields"; the delimiter is
		// optional and defaults to a comma.
		if len(args) == 2 || len(args) == 3 {
			if len(args) == 2 {
				args = append(args, &plan.Lit{Span: span, Kind: plan.String, Text: ","})
			}
			return call(plan.FnMvzip, n.name, span, args...)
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

// fromZero gives a position counted from 1 as one counted from 0.
func fromZero(start plan.Expr) plan.Expr {
	if n, ok := intValue(start); ok {
		return &plan.Lit{Span: start.Pos(), Kind: plan.Int, Text: strconv.Itoa(n - 1)}
	}
	if sum, ok := start.(*plan.Arith); ok && sum.Op == "+" {
		if n, ok := intValue(sum.R); ok && n == 1 {
			return sum.L
		}
	}
	return &plan.Arith{Span: start.Pos(), Op: "-", L: start, R: &plan.Lit{Span: start.Pos(), Kind: plan.Int, Text: "1"}}
}

// notLiteral reports a member of a list that is not written out: it may be a
// list itself, which SPL joins in.
func notLiteral(e plan.Expr) bool {
	_, ok := e.(*plan.Lit)
	return !ok
}

// printfPieces gives the pieces a format with no other verb than %s joins.
func printfPieces(args []plan.Expr, span plan.Span) ([]plan.Expr, bool) {
	if len(args) == 0 {
		return nil, false
	}
	format, ok := stringLit(args[0])
	if !ok {
		return nil, false
	}
	parts := strings.Split(format, "%s")
	if len(parts) != len(args) || len(parts) < 2 {
		return nil, false
	}
	var pieces []plan.Expr
	for i, part := range parts {
		if strings.Contains(strings.ReplaceAll(part, "%%", ""), "%") {
			return nil, false
		}
		if part != "" {
			pieces = append(pieces, &plan.Lit{Span: span, Kind: plan.String, Text: strings.ReplaceAll(part, "%%", "%")})
		}
		if i+1 < len(args) {
			pieces = append(pieces, args[i+1])
		}
	}
	return pieces, true
}

// readTimeParts are the functions strftime writes the number of.
var readTimeParts = map[string]string{
	"%H": plan.FnHourOfDay, "%w": plan.FnDayOfWeek, "%d": plan.FnDayOfMonth, "%m": plan.FnMonthOfYear, "%Y": plan.FnYearOf,
}

func timePart(args []plan.Expr, span plan.Span, name string) (plan.Expr, bool) {
	if len(args) != 1 {
		return nil, false
	}
	written, ok := args[0].(*plan.Call)
	if !ok || written.Fn != plan.FnFormatTime || len(written.Args) != 2 {
		return nil, false
	}
	format, ok := stringLit(written.Args[1])
	if fn := readTimeParts[format]; ok && fn != "" {
		return call(fn, name, span, written.Args[0]), true
	}
	return nil, false
}
