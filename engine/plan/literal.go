package plan

import "strconv"

// LiteralValue reports whether e is a literal scalar, array or property bag
// that can stand inside KQL dynamic(). Runtime expressions are not literals.
func LiteralValue(e Expr) bool {
	switch x := e.(type) {
	case *Lit:
		return x.Kind == String || x.Kind == Int || x.Kind == Float || x.Kind == Bool || x.Kind == Null
	case *Call:
		if x.Fn != FnArray && (x.Fn != FnBag || len(x.Args)%2 != 0) {
			return false
		}
		for i, a := range x.Args {
			if x.Fn == FnBag && i%2 == 0 {
				key, ok := a.(*Lit)
				if !ok || key.Kind != String {
					return false
				}
			}
			if !LiteralValue(a) {
				return false
			}
		}
		return true
	}
	return false
}

// LiteralArrayLength resolves a KQL array_length call whose argument is a
// literal value, including one exposed by binding substitution. KQL counts
// top-level members including null and nested values; a non-array yields null.
// Other source languages keep their own native array/multivalue semantics.
func LiteralArrayLength(e Expr) Expr {
	call, ok := e.(*Call)
	if !ok || call.Lang != KQL || call.Fn != FnArrayLen || len(call.Args) != 1 || !LiteralValue(call.Args[0]) {
		return e
	}
	if array, ok := call.Args[0].(*Call); ok && array.Fn == FnArray {
		return &Lit{Span: call.Span, Kind: Int, Text: strconv.Itoa(len(array.Args))}
	}
	return &Lit{Span: call.Span, Kind: Null}
}
