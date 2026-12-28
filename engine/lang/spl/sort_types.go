package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// sortOperand keeps native collation separate from the value being sorted.
// Only its operand may be materialized as an eval helper.
func sortOperand(e plan.Expr) (plan.Expr, string) {
	if c, ok := e.(*plan.Call); ok && c.Fn == "" && c.Lang == plan.SPL && len(c.Args) == 1 {
		switch name := strings.ToLower(c.Native); name {
		case "auto", "str", "num", "ip":
			return c.Args[0], name
		}
	}
	return e, ""
}

func sortCall(name string, value plan.Expr) *plan.Call {
	return &plan.Call{Span: value.Pos(), Native: name, Lang: plan.SPL, Args: []plan.Expr{value}}
}

// A lexical wrapper is redundant only when the expression independently gives
// text. Automatic sorting of that text remains explicit: numeric-looking text
// is not ordered lexically by SPL's automatic collation.
func readSortTypes(source *plan.Source, stages []plan.Stage) []plan.Stage {
	out := append([]plan.Stage(nil), stages...)
	k := sourceKinds(source)
	for i, st := range out {
		keys := func(in []plan.SortKey) []plan.SortKey {
			result := append([]plan.SortKey(nil), in...)
			for j, key := range result {
				operand, wrapper := sortOperand(key.Value)
				if k.of(operand) == textKind {
					switch wrapper {
					case "str":
						key.Value = operand
					case "":
						key.Value = sortCall("auto", operand)
					}
				}
				result[j] = key
			}
			return result
		}
		switch x := st.(type) {
		case *plan.Sort:
			c := *x
			c.Keys = keys(x.Keys)
			out[i] = &c
		case *plan.Top:
			c := *x
			c.Keys = keys(x.Keys)
			out[i] = &c
		}
		k = k.through(out[i])
	}
	return out
}
