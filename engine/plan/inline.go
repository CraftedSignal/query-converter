package plan

// Inlined is the result of InlineLets.
type Inlined struct {
	// Query is a copy in which the uses of bindings are replaced by their
	// values. Its Lets holds only the bindings that are still referred to
	// because a use could not be replaced; a writer carries those together
	// with every step for which UsesLet is true.
	Query *Query
	// Unused are the bindings the query does not refer to, directly or through
	// another binding. They change no result.
	Unused []*Let
}

// InlineLets replaces the uses of let bindings by their values, for a writer
// whose language has no bindings:
//
//   - a scalar binding replaces the field reference of that name;
//   - a scalar function binding replaces the call, with arguments substituted;
//   - a tabular binding (or tabular function) replaces a source of that name:
//     its source and stages come first, then the stages of the pipeline;
//   - "x in (Name)" becomes a list test when Name is bound to a literal list
//     and a sub-query test when Name is tabular; has_any and has_all over a
//     literal list become Or and And of term tests.
//
// A binding is left alone when it could not be read, when a step defines a
// field of the same name, or when it has a tabular parameter.
func InlineLets(q *Query) Inlined {
	in := inliner{lets: map[string]*Let{}, shadowed: map[string]bool{}}
	in.collectDefined(q.Root)
	for _, let := range q.Lets {
		if let.Table != nil {
			in.collectDefined(let.Table)
		}
	}
	for name := range in.defined {
		in.shadowed[name] = true
	}

	// What is put in place is new: its tests get the plain form that the
	// tests a reader made have (Finish), as a lower-case value against a
	// bound list of lower-case texts.
	placed := func(e Expr) Expr {
		out := in.expr(e)
		if out != e {
			return PlainTests(out)
		}
		return plainTest(out)
	}
	out := *q
	out.Lets = nil
	var all []*Let
	inlinable := map[*Let]bool{}
	for _, let := range q.Lets {
		c := *let
		c.Value = Map(let.Value, placed)
		if let.Table != nil {
			c.Table = MapPipeline(in.splice(let.Table), placed)
		}
		all = append(all, &c)
		if c.Opaque == nil && !in.shadowed[c.Name] && !tabularParam(c.Params) {
			// A name bound again: what follows reads this binding.
			in.lets[c.Name], inlinable[&c] = &c, true
		}
	}
	out.Root = MapPipeline(in.splice(q.Root), placed)

	// A binding stays only while something still refers to it.
	used := map[string]bool{}
	markUses(out.Root, used)
	for i := len(all) - 1; i >= 0; i-- {
		let := all[i]
		if !used[let.Name] {
			continue
		}
		// A kept binding keeps the bindings it refers to.
		Walk(let.Value, func(n Expr) { markExpr(n, used) })
		if let.Table != nil {
			markUses(let.Table, used)
		}
	}
	// A value that was put in place is in the output only when the query
	// reaches the binding: directly, or through a binding it reaches.
	reached := map[string]bool{}
	markUses(q.Root, reached)
	for i := len(q.Lets) - 1; i >= 0; i-- {
		let := q.Lets[i]
		if !reached[let.Name] {
			continue
		}
		Walk(let.Value, func(n Expr) { markExpr(n, reached) })
		if let.Table != nil {
			markUses(let.Table, reached)
		}
	}
	result := Inlined{Query: &out}
	for _, let := range all {
		switch {
		case used[let.Name]:
			out.Lets = append(out.Lets, let)
		case !inlinable[let] || !in.replaced[let] || !reached[let.Name]:
			result.Unused = append(result.Unused, let)
		}
	}
	return result
}

// UsesLet reports whether a stage refers to one of the named bindings, as a
// field, a call or the source of a sub-query, at any depth.
func UsesLet(st Stage, names map[string]bool) bool {
	if len(names) == 0 {
		return false
	}
	used := map[string]bool{}
	markStage(st, used)
	for name := range used {
		if names[name] {
			return true
		}
	}
	return false
}

// LetNames returns the names of the bindings of q as a set.
func LetNames(q *Query) map[string]bool {
	out := map[string]bool{}
	for _, let := range q.Lets {
		out[let.Name] = true
	}
	return out
}

func tabularParam(params []Param) bool {
	for _, p := range params {
		if len(p.Type) > 0 && p.Type[0] == '(' {
			return true
		}
	}
	return false
}

func markExpr(n Expr, used map[string]bool) {
	switch x := n.(type) {
	case *Field:
		used[x.Name] = true
	case *Call:
		if x.Fn == "" {
			used[x.Native] = true
		}
	case *InQuery:
		markUses(x.Sub, used)
	case *Scalar:
		markUses(x.Sub, used)
	}
}

func markStage(st Stage, used map[string]bool) {
	for _, e := range StageExprs(st) {
		Walk(e, func(n Expr) { markExpr(n, used) })
	}
	switch x := st.(type) {
	case *Join:
		markUses(x.Right, used)
	case *Union:
		for _, branch := range x.Branches {
			markUses(branch, used)
		}
	case *Lookup:
		markUses(x.Right, used)
	}
}

func markUses(p *Pipeline, used map[string]bool) {
	if p == nil {
		return
	}
	if s := p.Source; s != nil {
		if s.Kind == SourceLet && len(s.Names) > 0 {
			used[s.Names[0]] = true
		}
		for _, arg := range s.Args {
			Walk(arg, func(n Expr) { markExpr(n, used) })
		}
		for _, sub := range s.Sub {
			markUses(sub, used)
		}
	}
	for _, st := range p.Stages {
		markStage(st, used)
	}
}

type inliner struct {
	lets     map[string]*Let // bindings that may be replaced, already resolved
	shadowed map[string]bool
	defined  map[string]bool
	// replaced holds the bindings whose value was put in place somewhere. A
	// name may be bound more than once: each binding counts for itself.
	replaced map[*Let]bool
}

func (in *inliner) note(let *Let) {
	if in.replaced == nil {
		in.replaced = map[*Let]bool{}
	}
	in.replaced[let] = true
}

// collectDefined records every field name a stage defines, at any depth.
func (in *inliner) collectDefined(p *Pipeline) {
	if p == nil {
		return
	}
	if in.defined == nil {
		in.defined = map[string]bool{}
	}
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			in.collectDefined(sub)
		}
	}
	for _, st := range p.Stages {
		switch x := st.(type) {
		case *Extend:
			for _, set := range x.Sets {
				in.defined[set.Name] = true
			}
		case *Project:
			for _, col := range x.Cols {
				if col.From != nil {
					in.defined[col.Name] = true
				}
			}
		case *Aggregate:
			for _, key := range x.Keys {
				if key.Value != nil {
					in.defined[key.Name] = true
				}
			}
			for _, agg := range x.Aggs {
				in.defined[agg.Name] = true
			}
		case *Extract:
			for _, name := range x.Names {
				in.defined[name] = true
			}
		}
		for _, sub := range SubPipelines(st) {
			in.collectDefined(sub)
		}
	}
}

// bind returns the body of a function binding with its parameters replaced
// by the call's arguments (defaults for the ones not given). ok is false when
// an argument is missing and has no default.
func bind(params []Param, args []Expr) (func(Expr) Expr, bool) {
	values := map[string]Expr{}
	for i, p := range params {
		switch {
		case i < len(args):
			values[p.Name] = args[i]
		case p.Default != nil:
			values[p.Name] = p.Default
		default:
			return nil, false
		}
	}
	return func(e Expr) Expr {
		if f, ok := e.(*Field); ok {
			if v, ok := values[f.Name]; ok {
				return Map(v, func(x Expr) Expr { return x })
			}
		}
		return e
	}, true
}

// splice replaces a source that names a tabular binding by that binding's
// source and stages, in p and in every pipeline nested in it.
func (in *inliner) splice(p *Pipeline) *Pipeline {
	if p == nil {
		return nil
	}
	c := *p
	for depth := 0; depth < 32 && c.Source != nil && c.Source.Kind == SourceLet && len(c.Source.Names) > 0; depth++ {
		let, ok := in.lets[c.Source.Names[0]]
		if !ok || let.Table == nil {
			break
		}
		table := let.Table
		if let.Params != nil {
			sub, ok := bind(let.Params, c.Source.Args)
			if !ok {
				break
			}
			table = MapPipeline(table, sub)
		} else {
			table = MapPipeline(table, func(e Expr) Expr { return e })
		}
		in.note(let)
		c.Source = table.Source
		c.Stages = append(append([]Stage(nil), table.Stages...), c.Stages...)
	}
	if c.Source != nil && len(c.Source.Sub) > 0 {
		s := *c.Source
		s.Sub = make([]*Pipeline, len(c.Source.Sub))
		for i, sub := range c.Source.Sub {
			s.Sub[i] = in.splice(sub)
		}
		c.Source = &s
	}
	stages := make([]Stage, len(c.Stages))
	subquery := func(e Expr) Expr {
		switch x := e.(type) {
		case *InQuery:
			x.Sub = in.splice(x.Sub)
		case *Scalar:
			x.Sub = in.splice(x.Sub)
		}
		return e
	}
	for i, st := range c.Stages {
		st = MapStage(st, subquery)
		switch x := st.(type) {
		case *Join:
			x.Right = in.splice(x.Right)
		case *Union:
			for j, branch := range x.Branches {
				x.Branches[j] = in.splice(branch)
			}
		case *Lookup:
			x.Right = in.splice(x.Right)
		}
		stages[i] = st
	}
	c.Stages = stages
	return &c
}

// expr replaces the uses of bindings inside one expression node. It is
// applied bottom-up by Map.
func (in *inliner) expr(e Expr) Expr {
	switch x := e.(type) {
	case *Field:
		if let, ok := in.lets[x.Name]; ok && let.Params == nil && let.Value != nil {
			in.note(let)
			return Map(let.Value, func(n Expr) Expr { return n })
		}
	case *Call:
		if x.Fn == "" {
			if let, ok := in.lets[x.Native]; ok && let.Params != nil && let.Value != nil {
				if sub, ok := bind(let.Params, x.Args); ok {
					in.note(let)
					return Map(let.Value, sub)
				}
			}
		}
		if (x.Fn == FnHasAny || x.Fn == FnHasAll) && len(x.Args) == 2 {
			if one, ok := x.Args[1].(*Lit); ok && one.Kind == String {
				// One text bound as a dynamic value is a list of one.
				return &Match{Span: x.Span, Kind: Term, X: x.Args[0], Pattern: one, CI: true}
			}
			if list, ok := x.Args[1].(*Call); ok && list.Fn == FnArray {
				tests := make([]Expr, len(list.Args))
				for i, item := range list.Args {
					tests[i] = &Match{Span: x.Span, Kind: Term, X: x.Args[0], Pattern: item, CI: true}
				}
				if x.Fn == FnHasAll {
					return AndOf(tests...)
				}
				return OrOf(tests...)
			}
		}
	case *In:
		if len(x.Items) != 1 {
			break
		}
		switch item := x.Items[0].(type) {
		case *Call:
			if item.Fn == FnArray {
				x.Items = item.Args
			}
		case *Field:
			// A scalar binding was already replaced (children come first);
			// what is left here can only be a tabular binding.
			if let, ok := in.lets[item.Name]; ok && let.Params == nil && let.Table != nil {
				in.note(let)
				return &InQuery{Span: x.Span, X: x.X, CI: x.CI, Sub: MapPipeline(let.Table, func(n Expr) Expr { return n })}
			}
		}
	}
	return e
}
