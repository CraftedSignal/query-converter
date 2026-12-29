package plan

import (
	"maps"
	"slices"
)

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

	// consumed records original declarations whose expanded bodies have no
	// remaining reachable use and whose ownership can be discharged by the
	// writer's accounting check.
	consumed map[*Let]struct{}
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
//     literal list become Or and And of term tests;
//   - "x in (v)" where v is the one list of the values of a column that a
//     sub-query makes of all its rows becomes a sub-query test over the rows
//     that have a value in that column (rowsOfList), and "x has_any (v)" a
//     term test over it.
//
// A binding is left alone when it could not be read, when it has a tabular
// parameter, or when the query makes a column of the same name (collectMade).
// For a tabular binding that last rule holds only where a table and a column
// can both stand (uses.table): a source is the binding, since a column is no
// source, and a field in any other place is the column, since a table is no
// value of a row. Inside the body of a function a parameter is what the call
// gives it, whatever is bound outside under that name.
func InlineLets(q *Query) Inlined {
	in := inliner{lets: map[string]*Let{}}
	in.collectMade(q)

	// What is put in place is new: its tests get the plain form that the
	// tests a reader made have (Finish), as a lower-case value against a
	// bound list of lower-case texts. Known KQL array lengths are resolved
	// after substitution exposes their literal arguments.
	plain := func(e Expr) Expr { return plainTest(LiteralArrayLength(e)) }
	placed := func(e Expr) Expr {
		out := in.expr(e)
		if out != e {
			return Map(out, plain)
		}
		return plain(out)
	}
	// A sub-query in the value of a binding reads the bindings before it, as
	// one in a step does.
	value := func(e Expr) Expr {
		return Map(e, func(n Expr) Expr {
			switch x := n.(type) {
			case *InQuery:
				x.Sub = in.splice(x.Sub)
			case *Scalar:
				x.Sub = in.splice(x.Sub)
			}
			return placed(n)
		})
	}
	out := *q
	out.Lets = nil
	var all []*Let
	inlinable := map[*Let]bool{}
	for _, let := range q.Lets {
		c := *let
		// A parameter hides what is bound outside under its name.
		outer := map[string]*Let{}
		for _, param := range let.Params {
			if bound, ok := in.lets[param.Name]; ok {
				outer[param.Name] = bound
				delete(in.lets, param.Name)
			}
		}
		c.Value = value(let.Value)
		if let.Table != nil {
			c.Table = MapPipeline(in.splice(let.Table), placed)
		}
		maps.Copy(in.lets, outer)
		all = append(all, &c)
		if c.Opaque == nil && !tabularParam(c.Params) && (c.Table != nil || !in.made[c.Name]) {
			// A name bound again: what follows reads this binding.
			in.lets[c.Name], inlinable[&c] = &c, true
		}
	}
	// Only source splices in the emitted query prove a tabular use. A
	// replacement inside an unused definition or an ambiguous membership
	// expression does not; the whole replaced inventory still owns its text.
	in.sources = map[*Let]bool{}
	out.Root = MapPipeline(in.splice(q.Root), placed)

	// A known table is referred to only where a table can stand; a scalar
	// field of the same name reads the row's column. A bare named or opaque
	// source may be a scalar function that the reader took for a table, so its
	// scalar uses still keep the binding without evidence of a tabular use.
	used := uses{}
	used.pipeline(out.Root)
	kept := func(let *Let) bool {
		if table := let.Table; table != nil {
			tabular := in.made[let.Name] || in.sources[let] || slices.ContainsFunc(table.Stages, func(st Stage) bool {
				switch st.(type) {
				case *Opaque, *Unsorted:
					return false
				}
				return true
			})
			if table.Source != nil {
				switch table.Source.Kind {
				case SourceRows, SourceUnion:
					tabular = true
				}
			}
			if tabular {
				return used.table[let.Name]
			}
		}
		return used.any[let.Name]
	}
	for i := len(all) - 1; i >= 0; i-- {
		let := all[i]
		if !kept(let) {
			continue
		}
		// A kept binding keeps the bindings it refers to.
		used.value(let.Value)
		used.pipeline(let.Table)
	}
	// A value that was put in place is in the output only when the query
	// reaches the binding: directly, or through a binding it reaches.
	reached := uses{}
	reached.pipeline(q.Root)
	for i := len(q.Lets) - 1; i >= 0; i-- {
		let := q.Lets[i]
		if !reached.any[let.Name] {
			continue
		}
		if let.Opaque != nil {
			reached.unknown = true
		}
		reached.value(let.Value)
		reached.pipeline(let.Table)
	}
	result := Inlined{Query: &out}
	for i, let := range all {
		switch {
		case kept(let):
			out.Lets = append(out.Lets, let)
		case let.Expanded:
			// The reader already replaced a reachable use in the emitted query.
			// Keep the declaration's source ownership on q, but do not report it
			// as an unused definition to the writer.
			if !reached.unknown && !reached.any[let.Name] {
				if result.consumed == nil {
					result.consumed = map[*Let]struct{}{}
				}
				result.consumed[q.Lets[i]] = struct{}{}
			}
		case !inlinable[let] || !in.replaced[let] || !reached.any[let.Name]:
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
	used := uses{}
	used.stage(st)
	for name := range used.any {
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

// uses are the names a query refers to: any holds every name read as a field,
// a call or a source, table those that stand where a table can stand (the
// source of a pipeline, an item of an in, the list of has_any and has_all,
// an argument of a function the plan does not know or of a source) or where
// no column can (a call).
type uses struct {
	any, table map[string]bool
	unknown    bool
}

func (u *uses) mark(name string, table bool) {
	if u.any == nil {
		u.any, u.table = map[string]bool{}, map[string]bool{}
	}
	u.any[name] = true
	if table {
		u.table[name] = true
	}
}

// tables marks the fields among items as names a table can stand for.
func (u *uses) tables(items []Expr) {
	for _, item := range items {
		if f, ok := item.(*Field); ok && !f.NoLet {
			u.mark(f.Name, true)
		}
	}
}

func (u *uses) expr(n Expr) {
	switch x := n.(type) {
	case *Field:
		if !x.NoLet {
			u.mark(x.Name, false)
		}
	case *Call:
		switch {
		case x.Fn == "":
			// No column is called: the name is the function.
			u.mark(x.Native, true)
			u.tables(x.Args)
		case (x.Fn == FnHasAny || x.Fn == FnHasAll) && len(x.Args) > 1:
			u.tables(x.Args[1:])
		}
	case *In:
		u.tables(x.Items)
	case *InQuery:
		u.pipeline(x.Sub)
	case *Scalar:
		u.pipeline(x.Sub)
	case *OpaqueExpr:
		u.unknown = true
	}
}

func (u *uses) value(e Expr) { Walk(e, u.expr) }

func (u *uses) stage(st Stage) {
	if _, ok := st.(*Opaque); ok {
		u.unknown = true
	}
	for _, e := range StageExprs(st) {
		u.value(e)
	}
	switch x := st.(type) {
	case *Join:
		u.pipeline(x.Right)
	case *Union:
		for _, branch := range x.Branches {
			u.pipeline(branch)
		}
	case *Lookup:
		u.pipeline(x.Right)
	case *MvApply:
		u.pipeline(x.Sub)
	}
}

func (u *uses) pipeline(p *Pipeline) {
	if p == nil {
		return
	}
	if s := p.Source; s != nil {
		if s.Kind == SourceOpaque {
			u.unknown = true
		}
		if s.Kind == SourceLet && len(s.Names) > 0 {
			u.mark(s.Names[0], true)
		}
		u.tables(s.Args)
		for _, arg := range s.Args {
			u.value(arg)
		}
		for _, sub := range s.Sub {
			u.pipeline(sub)
		}
	}
	for _, st := range p.Stages {
		u.stage(st)
	}
}

type inliner struct {
	lets map[string]*Let // bindings that may be replaced, already resolved
	// made holds the names of the columns the query makes (collectMade).
	made map[string]bool
	// replaced holds the bindings whose value was put in place somewhere. A
	// name may be bound more than once: each binding counts for itself.
	replaced map[*Let]bool
	// sources records bindings spliced as pipeline sources of the emitted
	// query. It stays nil while resolving definitions: those may be unused.
	sources map[*Let]bool
}

func (in *inliner) note(let *Let) {
	if in.replaced == nil {
		in.replaced = map[*Let]bool{}
	}
	in.replaced[let] = true
}

// collectMade records the names of the columns the query makes, at any depth:
// those a step creates, replaces or renames to (madeColumns, outputs), and
// those the rows of a source are declared with. A step that only names a
// column makes none, and a column a step removes or renames from is gone.
func (in *inliner) collectMade(q *Query) {
	in.made = map[string]bool{}
	for _, p := range Pipelines(q) {
		if s := p.Source; s != nil && s.Kind == SourceRows {
			for _, name := range s.Names {
				in.made[name] = true
			}
		}
		for _, st := range p.Stages {
			for _, name := range madeColumns(st) {
				in.made[name] = true
			}
			for _, o := range outputs(st) {
				if o.set {
					in.made[o.name] = true
				}
			}
		}
	}
}

// madeColumns lists the columns a step makes: those it creates, replaces or
// renames to. A column it removes or renames from is gone, not made. A
// project keep or reorder names columns that exist; the new name of a rename
// is given by outputs.
func madeColumns(st Stage) []string {
	switch x := st.(type) {
	case *Project:
		return nil
	case *Aggregate:
		names := make([]string, 0, len(x.Keys)+len(x.Aggs))
		for _, key := range x.Keys {
			names = append(names, key.Name)
		}
		for _, agg := range x.Aggs {
			names = append(names, agg.Name)
			names = append(names, agg.Names...)
		}
		return names
	case *Pivot:
		names := make([]string, 0, len(x.Keys)+len(x.Aggs))
		for _, key := range x.Keys {
			names = append(names, key.Name)
		}
		for _, agg := range x.Aggs {
			names = append(names, agg.Name)
		}
		return names
	case *Union:
		if x.SourceColumn != "" {
			return []string{x.SourceColumn}
		}
		return nil
	case *MakeSeries:
		names := make([]string, 0, len(x.Keys)+len(x.Aggs)+1)
		for _, key := range x.Keys {
			names = append(names, key.Name)
		}
		names = append(names, x.TimeColumn)
		for _, agg := range x.Aggs {
			names = append(names, agg.Name)
		}
		return names
	case *MvApply:
		if x.Name != "" {
			return []string{x.Name}
		}
		return nil
	case *TopNested:
		var names []string
		for _, level := range x.Levels {
			names = append(names, level.Of...)
			for _, agg := range level.By {
				names = append(names, agg.Name)
			}
		}
		return names
	case *Tstats:
		names := make([]string, 0, len(x.Keys)+len(x.Aggs))
		for _, key := range x.Keys {
			names = append(names, key.Name)
		}
		for _, agg := range x.Aggs {
			names = append(names, agg.Name)
		}
		return names
	case *Mstats:
		names := make([]string, 0, len(x.Keys)+len(x.Aggs))
		for _, key := range x.Keys {
			names = append(names, key.Name)
		}
		for _, agg := range x.Aggs {
			names = append(names, agg.Name)
		}
		return names
	case *TopValues:
		return append(append(append([]string(nil), x.Fields...), x.By...), x.CountField, x.PercentField)
	case *Untable:
		return []string{x.Key, x.NameColumn, x.ValueColumn}
	case *Cluster:
		return []string{x.CountField, x.LabelField}
	case *Trendline:
		var names []string
		for _, term := range x.Terms {
			name := term.Name
			if name == "" {
				name = term.Kind + term.Period + "(" + term.Field + ")"
			}
			names = append(names, name)
		}
		return names
	case *Gentimes:
		return []string{"starttime", "starthuman", "endtime", "endhuman"}
	case *Format:
		return []string{"search"}
	}
	names, _ := Defines(st)
	return names
}

// BindArguments binds positional arguments to parameters, using defaults for
// parameters whose arguments were omitted. It returns false when an argument
// is missing and has no default, or when there are more arguments than
// parameters. The returned expressions are borrowed from args and params;
// callers must copy them before mutation.
func BindArguments(params []Param, args []Expr) (map[string]Expr, bool) {
	slots, ok := SelectArgumentSlots(params, len(args))
	if !ok {
		return nil, false
	}
	values := make(map[string]Expr, len(params))
	for _, slot := range slots {
		var value Expr
		if slot.UseDefault {
			value = params[slot.ParamIndex].Default
		} else {
			value = args[slot.ArgIndex]
		}
		values[params[slot.ParamIndex].Name] = value
	}
	return values, true
}

// ArgumentSlot selects one positional argument or parameter default for a
// parameter. ArgIndex is -1 when UseDefault is true. It carries indices only
// so callers can bind richer values without flattening or cloning them.
type ArgumentSlot struct {
	ParamIndex, ArgIndex int
	UseDefault           bool
}

// SelectArgumentSlots validates positional arity and returns the selected
// actual/default for each parameter. It does not read or clone argument data.
func SelectArgumentSlots(params []Param, argCount int) ([]ArgumentSlot, bool) {
	if argCount < 0 || argCount > len(params) {
		return nil, false
	}
	slots := make([]ArgumentSlot, len(params))
	for i, param := range params {
		if i < argCount {
			slots[i] = ArgumentSlot{ParamIndex: i, ArgIndex: i}
			continue
		}
		if param.Default == nil {
			return nil, false
		}
		slots[i] = ArgumentSlot{ParamIndex: i, ArgIndex: -1, UseDefault: true}
	}
	return slots, true
}

// bind returns the body of a function binding with its parameters replaced
// by the call's arguments (defaults for the ones not given). ok is false when
// an argument is missing and has no default, or when there are surplus args.
func bind(params []Param, args []Expr) (func(Expr) Expr, bool) {
	values, ok := BindArguments(params, args)
	if !ok {
		return nil, false
	}
	return func(e Expr) Expr {
		if f, ok := e.(*Field); ok {
			if f.NoLet {
				return e
			}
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
		if in.sources != nil {
			in.sources[let] = true
		}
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
		if x.NoLet {
			return x
		}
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
			if list, ok := x.Args[1].(*Scalar); ok && x.Fn == FnHasAny {
				if sub := rowsOfList(list.Sub); sub != nil {
					return &InQuery{Span: x.Span, X: x.Args[0], CI: true, Kind: Term, Sub: sub}
				}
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
			// what is left here can only be a tabular binding, or a column
			// where the query makes one of that name.
			if !item.NoLet {
				if let, ok := in.lets[item.Name]; ok && let.Params == nil && let.Table != nil && !in.made[item.Name] {
					in.note(let)
					return &InQuery{Span: x.Span, X: x.X, CI: x.CI, Sub: MapPipeline(let.Table, func(n Expr) Expr { return n })}
				}
			}
		case *Scalar:
			if sub := rowsOfList(item.Sub); sub != nil {
				return &InQuery{Span: x.Span, X: x.X, CI: x.CI, Sub: sub}
			}
		}
	}
	return e
}

// rowsOfList returns the rows of the one column whose values p makes one list of:
// p without its last step, where that step puts the values of one column of
// all rows into one list (KQL make_set and make_list, without a size and
// without a condition), with that column alone, of the rows that have a value
// in it: both functions leave the others out. It is nil for any other
// pipeline. "x in (toscalar(p))" then is "x in (those rows of that column)":
// in reads the values of a list one by one, and of a table the first column.
// has_any reads the same two forms, each value as a term.
func rowsOfList(p *Pipeline) *Pipeline {
	if p == nil || len(p.Stages) == 0 {
		return nil
	}
	n := len(p.Stages) - 1
	agg, ok := p.Stages[n].(*Aggregate)
	if !ok || agg.Scope != PerGroup || len(agg.Keys) != 0 || len(agg.Aggs) != 1 {
		return nil
	}
	list := agg.Aggs[0]
	if list.Fn != AggValues && list.Fn != AggList || len(list.Args) != 1 || list.Cond != nil || list.Max != "" {
		return nil
	}
	column, ok := list.Args[0].(*Field)
	if !ok {
		return nil
	}
	value := *column
	out := *p
	out.Stages = append(slices.Clone(p.Stages[:n]),
		&Filter{Span: agg.Span, Cond: &Not{Span: column.Span, X: &IsNull{Span: column.Span, X: &value}}},
		&Project{Span: agg.Span, Mode: Keep, Cols: []Col{{Span: column.Span, Name: column.Name}}})
	return &out
}
