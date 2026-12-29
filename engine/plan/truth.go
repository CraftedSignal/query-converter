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
// The same holds the other way round in an Or, and for empty text:
//
//	(or (isnull f) (not! (eq f 1)))        becomes  (not (eq f 1))
//	(or (isnull f) (eq f ""))              becomes  (isempty f)
//	(or (isnull f) (isempty f))            becomes  (isempty f)
//	(not! (eq f ""))                       becomes  (not (isempty f))
//	(and (not (isnull f)) (not (isempty f)))  becomes  (not (isempty f))
//
// The fold applies only to tests whose operands are plain fields and literals.
//
// Simplify first pushes every negation down to the tests (NNF), so that two
// spellings of one condition give one form: (not (and a b)) and
// (or (not a) (not b)) both come out as the second. A writer that prefers the
// first calls Regroup.
func Simplify(e Expr) Expr { return simplify(NNF(e)) }

func simplify(e Expr) Expr {
	switch x := e.(type) {
	case *Or:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = simplify(item)
		}
		flat, ok := OrOf(items...).(*Or)
		if !ok {
			return OrOf(items...)
		}
		return foldMissing(distinct(flat.Items))
	case *Not:
		c := *x
		c.X = simplify(x.X)
		return tidyNot(&c)
	case *And:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = simplify(item)
		}
		flat, ok := AndOf(items...).(*And)
		if !ok {
			return AndOf(items...)
		}
		items = strictAlone(distinct(flat.Items))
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
			if empty, ok := test.(*IsEmpty); ok && negated {
				// "Has text" already says that the field has a value.
				if f, ok := empty.X.(*Field); ok {
					if at, ok := presentAt[f.Name]; ok {
						drop[at] = true
					}
				}
				continue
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
				items[i] = tidyNot(&Not{Span: item.Pos(), X: test, Strict: true})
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

// Regroup is the writer's inverse of the negation push-down: an Or of two or
// more items that are all plain negations becomes one negation of their And,
// (or (not a) (not b)) → (not (and a b)), which most languages spell more
// readably. Everything else is returned as it is.
func Regroup(e Expr) Expr {
	switch x := e.(type) {
	case *And:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = Regroup(item)
		}
		return &And{Span: x.Span, Items: items}
	case *Or:
		items := make([]Expr, len(x.Items))
		negated := len(x.Items) > 1
		for i, item := range x.Items {
			items[i] = Regroup(item)
			if n, ok := items[i].(*Not); !ok || n.Strict {
				negated = false
			}
		}
		if !negated {
			return &Or{Span: x.Span, Items: items}
		}
		inner := make([]Expr, len(items))
		for i, item := range items {
			inner[i] = item.(*Not).X
		}
		return &Not{Span: x.Span, X: &And{Span: x.Span, Items: inner}}
	}
	return e
}

// emptyText reports whether c is `field == ""`.
func emptyText(c *Cmp) bool {
	if _, ok := c.L.(*Field); !ok || c.Op != Eq {
		return false
	}
	lit, ok := c.R.(*Lit)
	return ok && lit.Kind == String && lit.Text == ""
}

// tidyNot gives a negation its one form: a null test is never unknown, and
// "present and not empty text" is the negation of IsEmpty.
func tidyNot(n *Not) Expr {
	switch x := n.X.(type) {
	case *IsNull, *IsEmpty:
		if n.Strict {
			return &Not{Span: n.Span, X: n.X}
		}
	case *Cmp:
		if n.Strict && emptyText(x) {
			return &Not{Span: n.Span, X: &IsEmpty{Span: x.Span, X: x.L}}
		}
	}
	return n
}

// foldMissing is the Or side of the presence fold: "f is missing, or a test
// of f does not hold" is the plain negation of the test, and "f is missing
// or empty text" is IsEmpty.
//
// An alternative that holds without the field makes the strictness of
// another alternative moot: the Or holds without the field either way. Such
// a strict negation has one form, the plain one, so that a text which spells
// the missing field out reads back as the condition it was written from.
func foldMissing(items []Expr) Expr {
	missingAt := map[string]int{}
	// without holds the fields whose absence makes an item true.
	without := map[string]bool{}
	for i, item := range items {
		switch x := item.(type) {
		case *IsNull:
			if f, ok := x.X.(*Field); ok {
				missingAt[f.Name] = i
				without[f.Name] = true
			}
		case *Not:
			// An emptiness test holds without the field too, but it stays
			// beside a strict negation: that pair is how Kusto spells a
			// negation that holds for empty text, and it must read back.
			if fields, ok := plainOperands(x.X); ok && !x.Strict {
				for _, name := range fields {
					without[name] = true
				}
			}
		}
	}
	if len(without) == 0 {
		return OrOf(items...)
	}
	drop := map[int]bool{}
	for i, item := range items {
		if c, ok := item.(*Cmp); ok && emptyText(c) {
			if at, ok := missingAt[c.L.(*Field).Name]; ok {
				items[i] = &IsEmpty{Span: c.Span, X: c.L}
				drop[at] = true
			}
			continue
		}
		if empty, ok := item.(*IsEmpty); ok {
			// "Missing or empty" already covers a missing field.
			if f, ok := empty.X.(*Field); ok {
				if at, ok := missingAt[f.Name]; ok {
					drop[at] = true
				}
			}
			continue
		}
		n, ok := item.(*Not)
		if !ok {
			continue
		}
		fields, ok := plainOperands(n.X)
		if !ok || len(fields) == 0 {
			continue
		}
		if n.Strict {
			// Every field the test reads needs an item that holds without it.
			covered := true
			for _, name := range fields {
				covered = covered && without[name]
			}
			if !covered {
				continue
			}
			items[i] = &Not{Span: n.Span, X: n.X}
		}
		// A plain negation is already true when one of its fields is missing.
		for _, name := range fields {
			if at, ok := missingAt[name]; ok {
				drop[at] = true
			}
		}
	}
	var kept []Expr
	for i, item := range items {
		if !drop[i] {
			kept = append(kept, item)
		}
	}
	// A negation that lost its strictness may now be there twice.
	return OrOf(distinct(kept)...)
}

// strictAlone drops, from the items of an And, the plain negation of a test
// whose strict negation is an item too: the strict one holds only where the
// plain one does.
func strictAlone(items []Expr) []Expr {
	strict := map[string]bool{}
	for _, item := range items {
		if n, ok := item.(*Not); ok && n.Strict {
			strict[DumpExpr(n.X)] = true
		}
	}
	if len(strict) == 0 {
		return items
	}
	var out []Expr
	for _, item := range items {
		if n, ok := item.(*Not); ok && !n.Strict && strict[DumpExpr(n.X)] {
			continue
		}
		out = append(out, item)
	}
	return out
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
