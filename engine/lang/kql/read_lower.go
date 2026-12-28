package kql

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Functions of Kusto that say exactly what canonical ones say are read as
// those, so that the tests around them move the same way in every language.

// memberPath is a JSON path of names and positions, without wildcards.
var (
	memberPath = regexp.MustCompile(`^\$(\.[A-Za-z_]\w*|\[\d+\])+$`)
	simplePath = regexp.MustCompile(`^\$[A-Za-z_]\w*$`)
	pathStep   = regexp.MustCompile(`\.[A-Za-z_]\w*|\[\d+\]`)
)

// addedUnits are the units of datetime_add that have a fixed length.
var addedUnits = map[string]struct {
	n    int64
	unit string
}{"second": {1, "s"}, "minute": {1, "m"}, "hour": {1, "h"}, "day": {1, "d"}, "week": {7, "d"}}

const spanDay = "1d"

func span1(span plan.Span, text string) *plan.Lit {
	return &plan.Lit{Span: span, Kind: plan.Duration, Text: text}
}

// lower returns the plan of a call that has no canonical name of its own, or
// the call.
func (p *parser) lower(out *plan.Call) plan.Expr {
	if out.Fn != "" || p.r.lets[out.Native] != nil {
		return out
	}
	span, args := out.Span, out.Args
	call := func(fn, native string, args ...plan.Expr) *plan.Call {
		return &plan.Call{Span: span, Fn: fn, Native: native, Lang: plan.KQL, Args: args}
	}
	arith := func(op string, l, r plan.Expr) *plan.Arith {
		return &plan.Arith{Span: span, Op: op, L: l, R: r}
	}
	text := func(i int) (string, bool) {
		lit, ok := args[i].(*plan.Lit)
		if !ok || lit.Kind != plan.String {
			return "", false
		}
		return lit.Text, true
	}
	switch out.Native {
	case "parseurl": // the old name of parse_url
		out.Native = "parse_url"
	case "column_ifexists":
		if len(args) == 2 {
			if name, ok := text(0); ok && name != "" {
				return call(plan.FnCoalesce, out.Native, &plan.Field{Span: span, Name: name, Optional: true}, args[1])
			}
		}
	case "split":
		// The part at the position as a list, an empty list when there is
		// no such part: the slice of that one position.
		if len(args) == 3 {
			if lit, ok := args[2].(*plan.Lit); ok && lit.Kind == plan.Int && !strings.HasPrefix(lit.Text, "-") {
				return call(plan.FnArraySlice, "array_slice", call(plan.FnSplit, out.Native, args[0], args[1]), lit, lit)
			}
		}
	case "strcat_delim":
		if len(args) >= 3 {
			if _, ok := text(0); ok {
				pieces := []plan.Expr{args[1]}
				for _, a := range args[2:] {
					pieces = append(pieces, args[0], a)
				}
				return call(plan.FnConcat, "strcat", pieces...)
			}
		}
	case "datetime_add":
		if len(args) != 3 {
			break
		}
		name, _ := text(0)
		unit, ok := addedUnits[name]
		if !ok {
			break
		}
		if lit, ok := args[1].(*plan.Lit); ok && lit.Kind == plan.Int {
			n, err := strconv.ParseInt(lit.Text, 10, 32)
			if err != nil {
				break
			}
			op := "+"
			if n < 0 {
				op, n = "-", -n
			}
			return arith(op, args[2], span1(span, strconv.FormatInt(n*unit.n, 10)+unit.unit))
		}
		return arith("+", args[2], arith("*", args[1], span1(span, strconv.FormatInt(unit.n, 10)+unit.unit)))
	case "bin_at":
		if len(args) == 3 {
			return arith("+", call(plan.FnBin, "bin", arith("-", args[0], args[2]), args[1]), args[2])
		}
	case "dayofweek":
		if len(args) == 1 {
			return arith("*", call(plan.FnDayOfWeek, out.Native, args[0]), span1(span, spanDay))
		}
	case "extractjson", "extract_json":
		if len(args) != 2 && len(args) != 3 {
			break
		}
		path, ok := text(0)
		if !ok {
			break
		}
		if simplePath.MatchString(path) {
			// "$runId" is read as the documented "$.runId".
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "extractjson path %s is read as $.%s.", path, path[1:]))
			path = "$." + path[1:]
		}
		if !memberPath.MatchString(path) {
			break
		}
		// The result is text unless a type is named.
		typ := "string"
		if len(args) == 3 {
			of, ok := args[2].(*plan.Call)
			if !ok || of.Native != "typeof" || len(of.Args) != 1 {
				break
			}
			name, ok := of.Args[0].(*plan.Field)
			if !ok {
				break
			}
			typ = name.Name
		}
		convert := conversions[typ]
		if convert == "" {
			break
		}
		var value plan.Expr = call(plan.FnParseJSON, "parse_json", args[1])
		for _, step := range pathStep.FindAllString(path, -1) {
			key := &plan.Lit{Span: span, Kind: plan.String, Text: strings.TrimPrefix(step, ".")}
			if step[0] == '[' {
				key.Kind, key.Text = plan.Int, step[1:len(step)-1]
			}
			value = &plan.Index{Span: span, X: value, Key: key}
		}
		return call(convert, typ, value)
	}
	return out
}

// onlyPart reads the first value of the slice of one position, split(s, d,
// i)[0], as the value at that position.
func onlyPart(base, key plan.Expr) (*plan.Index, bool) {
	first, ok := key.(*plan.Lit)
	slice, isSlice := base.(*plan.Call)
	if !ok || !isSlice || first.Kind != plan.Int || first.Text != "0" || slice.Fn != plan.FnArraySlice || len(slice.Args) != 3 {
		return nil, false
	}
	at, ok := slice.Args[1].(*plan.Lit)
	if !ok || at.Kind != plan.Int || strings.HasPrefix(at.Text, "-") || plan.DumpExpr(at) != plan.DumpExpr(slice.Args[2]) {
		return nil, false
	}
	return &plan.Index{X: slice.Args[0], Key: at}, true
}

// dayNumber reads toint(dayofweek(t) / 1d), the day as a number, back as
// that number.
func dayNumber(out *plan.Call) plan.Expr {
	if out.Fn != plan.FnToInt || len(out.Args) != 1 {
		return out
	}
	quotient, ok := out.Args[0].(*plan.Arith)
	if !ok || quotient.Op != "/" || !isSpan1(quotient.R, spanDay) {
		return out
	}
	product, ok := quotient.L.(*plan.Arith)
	if !ok || product.Op != "*" || !isSpan1(product.R, spanDay) {
		return out
	}
	if day, ok := product.L.(*plan.Call); ok && day.Fn == plan.FnDayOfWeek {
		return day
	}
	return out
}

func isSpan1(e plan.Expr, text string) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Duration && lit.Text == text
}
