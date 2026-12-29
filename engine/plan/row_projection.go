package plan

import "strings"

// RowProjection names every member of an explicitly aliased extremal tuple.
// The selector and returned expressions all read the selected input row. An
// incomplete alias list needs the source's default-name binder; a wildcard
// needs its schema. Neither can be inferred here.
func RowProjection(a Agg, keys []Key) (*Project, bool) {
	projection, ok := RowProjectionShape(a, keys)
	if !ok {
		return nil, false
	}
	for i, key := range keys {
		// Grouping expressions read the input together. The row-selection
		// spelling assigns keys before selecting; it cannot overwrite an
		// input another key still reads.
		if key.Value != nil && DumpExpr(key.Value) != DumpExpr(named(key.Name)) {
			for j, other := range keys {
				if i != j {
					for _, read := range Reads(other.Value) {
						if Under(read, key.Name) {
							return nil, false
						}
					}
				}
			}
		}
	}
	return projection, true
}

// RowProjectionShape proves the complete tuple's output shape and aliases.
// Real keys still own output names; their assignment order is a lowering concern.
// It does not prove that assigning keys in place preserves their original inputs.
func RowProjectionShape(a Agg, keys []Key) (*Project, bool) {
	if a.Fn != AggArgMax && a.Fn != AggArgMin || len(a.Args) < 2 || len(a.Names) != len(a.Args) || a.Name != a.Names[0] {
		return nil, false
	}
	seen := map[string]bool{}
	out := &Project{Span: a.Span, Mode: Keep}
	for _, key := range keys {
		seen[key.Name] = true
		out.Cols = append(out.Cols, Col{Span: key.Span, Name: key.Name})
	}
	for i, arg := range a.Args {
		name := a.Names[i]
		if name == "" || strings.Contains(name, "*") || seen[name] {
			return nil, false
		}
		if !RowExpression(arg) {
			return nil, false
		}
		seen[name] = true
		out.Cols = append(out.Cols, Col{Span: arg.Pos(), Name: name, From: arg})
	}
	return out, true
}

// RowExpression reports a deterministic expression of the original input row.
// A wildcard, opaque expression or unknown/volatile call needs another owner.
func RowExpression(arg Expr) bool {
	plain := true
	Walk(arg, func(e Expr) {
		switch x := e.(type) {
		case *Star, *OpaqueExpr:
			plain = false
		case *Call:
			plain = plain && x.Fn != "" && x.Fn != FnRand
		}
	})
	return plain
}
