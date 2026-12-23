package plan

// Truth is a source condition under three-valued logic, split into the two
// tests the model uses: T is true exactly when the source condition is true,
// F exactly when it is false. When the source condition is unknown (null),
// both are false.
//
// A reader builds a Truth bottom-up for a boolean expression and puts
// Simplify(truth.T) into the Filter. Examples:
//
//	KQL  x != "a"       TNot(Known(eq))    T = (not (eq x "a"))    kept when x is missing
//	EQL  x != "a"       TNot(Strict(eq))   T = (not! (eq x "a"))   dropped when x is missing
//	KQL  not(x < 5)     TNot(Strict(lt))   T = (not! (lt x 5))
//	SPL  NOT x=1        TNot(Known(eq))    a search term is never unknown
//	SPL  x!=1 (search)  Known(Not!(eq))    the field must exist
type Truth struct{ T, F Expr }

// Known wraps a test that is never unknown in the source language: it is
// false exactly when it is not true.
func Known(t Expr) Truth { return Truth{T: t, F: NotOf(t)} }

// Strict wraps a test that is unknown when one of its operands has no value:
// it is false only when all operands have a value and the test does not hold.
func Strict(t Expr) Truth { return Truth{T: t, F: &Not{X: t, Strict: true}} }

// TNot is the three-valued negation.
func TNot(a Truth) Truth { return Truth{T: a.F, F: a.T} }

// TAnd is the three-valued conjunction: true when all are true, false when
// one is false.
func TAnd(items ...Truth) Truth {
	ts, fs := make([]Expr, len(items)), make([]Expr, len(items))
	for i, item := range items {
		ts[i], fs[i] = item.T, item.F
	}
	return Truth{T: AndOf(ts...), F: OrOf(fs...)}
}

// TOr is the three-valued disjunction: true when one is true, false when all
// are false.
func TOr(items ...Truth) Truth {
	ts, fs := make([]Expr, len(items)), make([]Expr, len(items))
	for i, item := range items {
		ts[i], fs[i] = item.T, item.F
	}
	return Truth{T: OrOf(ts...), F: AndOf(fs...)}
}

// plainOperands reports the fields a test reads when all its operands are
// plain fields and literals. ok is false for anything else (calls, arithmetic,
// sub-queries), where "has a value" is not the same as "the field is present".
func plainOperands(e Expr) (fields []string, ok bool) {
	plain := func(items ...Expr) bool {
		for _, item := range items {
			switch x := item.(type) {
			case *Field:
				fields = append(fields, x.Name)
			case *Lit, nil:
			default:
				return false
			}
		}
		return true
	}
	switch x := e.(type) {
	case *Cmp:
		return fields, plain(x.L, x.R)
	case *Match:
		return fields, plain(x.X, x.Pattern)
	case *In:
		return fields, plain(append([]Expr{x.X}, x.Items...)...)
	}
	return nil, false
}

// present returns the tests "f has a value" for every field e reads.
func present(e Expr) []Expr {
	var out []Expr
	for _, name := range Reads(e) {
		out = append(out, &Not{X: &IsNull{X: F(name)}})
	}
	return out
}

// NNF pushes negations down to the tests. In the result a Not wraps only a
// test (Cmp, Match, In, InQuery, IsNull, IsEmpty) or a value used as a
// boolean (Field, Call, OpaqueExpr); And and Or are flattened.
func NNF(e Expr) Expr {
	switch x := e.(type) {
	case *And:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = NNF(item)
		}
		return AndOf(items...)
	case *Or:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = NNF(item)
		}
		return OrOf(items...)
	case *Not:
		switch inner := x.X.(type) {
		case *And, *Or:
			var items []Expr
			if a, ok := inner.(*And); ok {
				items = a.Items
			} else {
				items = inner.(*Or).Items
			}
			negated := make([]Expr, len(items))
			for i, item := range items {
				negated[i] = NNF(&Not{X: item})
			}
			var out Expr
			if _, ok := inner.(*And); ok {
				out = OrOf(negated...)
			} else {
				out = AndOf(negated...)
			}
			if x.Strict {
				return AndOf(append(present(inner), out)...)
			}
			return out
		case *Not:
			if !inner.Strict {
				if x.Strict {
					// present and not(not X) = present and X; a positive
					// test is false on a missing operand anyway.
					return AndOf(append(present(inner.X), NNF(inner.X))...)
				}
				return NNF(inner.X)
			}
			// not(present and not X) = missing or X
			var missing []Expr
			for _, name := range Reads(inner.X) {
				missing = append(missing, &IsNull{X: F(name)})
			}
			positive := NNF(inner.X)
			if x.Strict {
				return positive
			}
			return OrOf(append(missing, positive)...)
		}
	}
	return e
}

// Simplify tidies a condition without changing its meaning: it flattens
// nested And and Or, drops repeated items, and folds an "is present" test
// into the test beside it:
//
//	(and (not (isnull f)) (eq f 1))        becomes  (eq f 1)
//	(and (not (isnull f)) (not (eq f 1)))  becomes  (not! (eq f 1))
//
// The fold applies only to tests whose operands are plain fields and literals.
func Simplify(e Expr) Expr {
	switch x := e.(type) {
	case *Or:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = Simplify(item)
		}
		return OrOf(distinct(items)...)
	case *Not:
		c := *x
		c.X = Simplify(x.X)
		return &c
	case *And:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = Simplify(item)
		}
		flat, ok := AndOf(items...).(*And)
		if !ok {
			return AndOf(items...)
		}
		items = distinct(flat.Items)
		// Which fields have an explicit "is present" item?
		presentAt := map[string]int{}
		for i, item := range items {
			if n, ok := item.(*Not); ok && !n.Strict {
				if null, ok := n.X.(*IsNull); ok {
					if f, ok := null.X.(*Field); ok {
						presentAt[f.Name] = i
					}
				}
			}
		}
		if len(presentAt) == 0 {
			return AndOf(items...)
		}
		drop := map[int]bool{}
		for i, item := range items {
			test, negated := item, false
			if n, ok := item.(*Not); ok {
				if n.Strict {
					continue
				}
				test, negated = n.X, true
			}
			fields, ok := plainOperands(test)
			if !ok || len(fields) == 0 {
				continue
			}
			if !negated {
				// A positive test already requires its fields.
				for _, name := range fields {
					if at, ok := presentAt[name]; ok {
						drop[at] = true
					}
				}
				continue
			}
			covered := true
			for _, name := range fields {
				if _, ok := presentAt[name]; !ok {
					covered = false
				}
			}
			if covered {
				items[i] = &Not{Span: item.Pos(), X: test, Strict: true}
				for _, name := range fields {
					drop[presentAt[name]] = true
				}
			}
		}
		var kept []Expr
		for i, item := range items {
			if !drop[i] {
				kept = append(kept, item)
			}
		}
		return AndOf(kept...)
	}
	return e
}

func distinct(items []Expr) []Expr {
	seen := map[string]bool{}
	var out []Expr
	for _, item := range items {
		key := DumpExpr(item)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, item)
	}
	return out
}
