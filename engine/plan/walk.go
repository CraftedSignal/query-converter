package plan

import (
	"slices"
	"strings"
)

// Children returns the expressions directly inside e. Sub-pipelines (InQuery,
// Scalar) are not entered.
func Children(e Expr) []Expr {
	switch x := e.(type) {
	case *And:
		return x.Items
	case *Or:
		return x.Items
	case *Not:
		return []Expr{x.X}
	case *Cmp:
		return []Expr{x.L, x.R}
	case *Match:
		if x.Pattern == nil {
			return []Expr{x.X}
		}
		return []Expr{x.X, x.Pattern}
	case *In:
		return append([]Expr{x.X}, x.Items...)
	case *InQuery:
		return []Expr{x.X}
	case *IsNull:
		return []Expr{x.X}
	case *IsEmpty:
		return []Expr{x.X}
	case *Arith:
		return []Expr{x.L, x.R}
	case *Neg:
		return []Expr{x.X}
	case *Call:
		return x.Args
	case *Index:
		return []Expr{x.X, x.Key}
	}
	return nil
}

// Walk calls fn for e and for every expression inside it, parents first. It
// does not enter sub-pipelines.
func Walk(e Expr, fn func(Expr)) {
	if e == nil {
		return
	}
	fn(e)
	for _, child := range Children(e) {
		Walk(child, fn)
	}
}

// Map rebuilds e bottom-up: every child is mapped first, then fn is applied
// to the node. Nodes are copied, never changed in place. Sub-pipelines are
// mapped with MapPipeline.
func Map(e Expr, fn func(Expr) Expr) Expr {
	if e == nil {
		return nil
	}
	list := func(in []Expr) []Expr {
		if in == nil {
			return nil
		}
		out := make([]Expr, len(in))
		for i, item := range in {
			out[i] = Map(item, fn)
		}
		return out
	}
	switch x := e.(type) {
	case *And:
		c := *x
		c.Items = list(x.Items)
		return fn(&c)
	case *Or:
		c := *x
		c.Items = list(x.Items)
		return fn(&c)
	case *Not:
		c := *x
		c.X = Map(x.X, fn)
		return fn(&c)
	case *Cmp:
		c := *x
		c.L, c.R = Map(x.L, fn), Map(x.R, fn)
		return fn(&c)
	case *Match:
		c := *x
		c.X, c.Pattern = Map(x.X, fn), Map(x.Pattern, fn)
		c.Glob = slices.Clone(x.Glob)
		return fn(&c)
	case *In:
		c := *x
		c.X, c.Items = Map(x.X, fn), list(x.Items)
		return fn(&c)
	case *InQuery:
		c := *x
		c.X, c.Sub = Map(x.X, fn), MapPipeline(x.Sub, fn)
		return fn(&c)
	case *IsNull:
		c := *x
		c.X = Map(x.X, fn)
		return fn(&c)
	case *IsEmpty:
		c := *x
		c.X = Map(x.X, fn)
		return fn(&c)
	case *Arith:
		c := *x
		c.L, c.R = Map(x.L, fn), Map(x.R, fn)
		return fn(&c)
	case *Neg:
		c := *x
		c.X = Map(x.X, fn)
		return fn(&c)
	case *Call:
		c := *x
		c.Args = list(x.Args)
		return fn(&c)
	case *Index:
		c := *x
		c.X, c.Key = Map(x.X, fn), Map(x.Key, fn)
		return fn(&c)
	case *Scalar:
		c := *x
		c.Sub = MapPipeline(x.Sub, fn)
		return fn(&c)
	case *Field:
		c := *x
		return fn(&c)
	case *Lit:
		c := *x
		return fn(&c)
	case *AnyField:
		c := *x
		return fn(&c)
	case *EventTime:
		c := *x
		return fn(&c)
	case *Star:
		c := *x
		return fn(&c)
	case *OpaqueExpr:
		c := *x
		return fn(&c)
	}
	return fn(e)
}

// Copy returns a deep copy of q: its bindings and every pipeline in it.
func Copy(q *Query) *Query {
	same := func(e Expr) Expr { return e }
	out := *q
	out.Root = MapPipeline(q.Root, same)
	out.Lets = make([]*Let, len(q.Lets))
	for i, let := range q.Lets {
		l := *let
		l.Value = Map(let.Value, same)
		l.Table = MapPipeline(let.Table, same)
		out.Lets[i] = &l
	}
	return &out
}

// OrderKept returns q with no end of an order in it (Unsorted): a query that
// keeps the order of its rows where q ends one, which is one of the answers
// q asks for. It returns q itself where there is nothing to leave out.
func OrderKept(q *Query) *Query {
	ends := func(st Stage) bool { _, ok := st.(*Unsorted); return ok }
	if !stepOf(Pipelines(q), ends) {
		return q
	}
	out := Copy(q)
	for _, p := range Pipelines(out) {
		p.Stages = slices.DeleteFunc(p.Stages, ends)
	}
	return out
}

// MapPipeline copies p with every expression in it, at any depth, mapped by fn.
func MapPipeline(p *Pipeline, fn func(Expr) Expr) *Pipeline {
	if p == nil {
		return nil
	}
	c := *p
	if p.Source != nil {
		s := *p.Source
		s.Names = append([]string(nil), p.Source.Names...)
		s.Args = mapList(p.Source.Args, fn)
		if p.Source.Rows != nil {
			s.Rows = make([][]Expr, len(p.Source.Rows))
			for i, row := range p.Source.Rows {
				s.Rows[i] = mapList(row, fn)
			}
		}
		s.Sub = make([]*Pipeline, len(p.Source.Sub))
		for i, sub := range p.Source.Sub {
			s.Sub[i] = MapPipeline(sub, fn)
		}
		if len(s.Sub) == 0 {
			s.Sub = nil
		}
		c.Source = &s
	}
	c.Stages = make([]Stage, len(p.Stages))
	for i, st := range p.Stages {
		c.Stages[i] = MapStage(st, fn)
	}
	return &c
}

func mapList(in []Expr, fn func(Expr) Expr) []Expr {
	if in == nil {
		return nil
	}
	out := make([]Expr, len(in))
	for i, item := range in {
		out[i] = Map(item, fn)
	}
	return out
}

func mapKeys(in []SortKey, fn func(Expr) Expr) []SortKey {
	out := make([]SortKey, len(in))
	for i, key := range in {
		out[i] = key
		out[i].Value = Map(key.Value, fn)
	}
	return out
}

func mapCols(in []Col, fn func(Expr) Expr) []Col {
	if in == nil {
		return nil
	}
	out := make([]Col, len(in))
	for i, col := range in {
		out[i] = col
		out[i].From = Map(col.From, fn)
	}
	return out
}

// MapStage copies st with every expression in it mapped by fn, including the
// expressions of sub-pipelines.
func MapStage(st Stage, fn func(Expr) Expr) Stage {
	switch x := st.(type) {
	case *Filter:
		c := *x
		c.Cond = Map(x.Cond, fn)
		return &c
	case *Extend:
		c := *x
		c.Sets = make([]Assign, len(x.Sets))
		for i, set := range x.Sets {
			c.Sets[i] = set
			c.Sets[i].Value = Map(set.Value, fn)
		}
		return &c
	case *Project:
		c := *x
		c.Cols = mapCols(x.Cols, fn)
		return &c
	case *Aggregate:
		c := *x
		c.Keys = make([]Key, len(x.Keys))
		for i, key := range x.Keys {
			c.Keys[i] = key
			c.Keys[i].Value = Map(key.Value, fn)
		}
		c.Aggs = make([]Agg, len(x.Aggs))
		for i, agg := range x.Aggs {
			c.Aggs[i] = agg
			c.Aggs[i].Args = mapList(agg.Args, fn)
			c.Aggs[i].Cond = Map(agg.Cond, fn)
		}
		return &c
	case *Sort:
		c := *x
		c.Keys = mapKeys(x.Keys, fn)
		return &c
	case *Top:
		c := *x
		c.Keys = mapKeys(x.Keys, fn)
		return &c
	case *Dedup:
		c := *x
		c.Keys = mapList(x.Keys, fn)
		return &c
	case *Join:
		c := *x
		c.Right = MapPipeline(x.Right, fn)
		return &c
	case *Union:
		c := *x
		c.Branches = make([]*Pipeline, len(x.Branches))
		for i, branch := range x.Branches {
			c.Branches[i] = MapPipeline(branch, fn)
		}
		return &c
	case *Lookup:
		c := *x
		c.Right = MapPipeline(x.Right, fn)
		c.Out = mapCols(x.Out, fn)
		return &c
	case *Extract:
		c := *x
		c.From = Map(x.From, fn)
		return &c
	case *Sequence:
		c := *x
		c.Steps = make([]SeqStep, len(x.Steps))
		for i, step := range x.Steps {
			c.Steps[i] = step
			c.Steps[i].Cond = Map(step.Cond, fn)
		}
		if x.Until != nil {
			until := *x.Until
			until.Cond = Map(x.Until.Cond, fn)
			c.Until = &until
		}
		return &c
	case *Limit:
		c := *x
		return &c
	case *Unsorted:
		c := *x
		return &c
	case *Expand:
		c := *x
		return &c
	case *Pivot:
		c := *x
		c.Keys = mapGroupKeys(x.Keys, fn)
		c.Split = mapGroupKeys(x.Split, fn)
		c.Aggs = mapAggs(x.Aggs, fn)
		return &c
	case *Totals:
		c := *x
		return &c
	case *Transaction:
		c := *x
		c.Start = Map(x.Start, fn)
		c.End = Map(x.End, fn)
		return &c
	case *BagUnpack:
		c := *x
		return &c
	case *MakeSeries:
		c := *x
		c.Keys = mapGroupKeys(x.Keys, fn)
		c.From = Map(x.From, fn)
		c.To = Map(x.To, fn)
		c.Aggs = mapAggs(x.Aggs, fn)
		c.Default = Map(x.Default, fn)
		return &c
	case *MvApply:
		c := *x
		c.Value = Map(x.Value, fn)
		c.Sub = MapPipeline(x.Sub, fn)
		return &c
	case *TopNested:
		c := *x
		c.Levels = make([]TopLevel, len(x.Levels))
		for i, level := range x.Levels {
			c.Levels[i] = level
			c.Levels[i].By = mapAggs(level.By, fn)
		}
		return &c
	case *FillNull:
		c := *x
		c.Value = Map(x.Value, fn)
		return &c
	case *Tstats:
		c := *x
		c.Where = Map(x.Where, fn)
		c.Aggs = mapAggs(x.Aggs, fn)
		c.Keys = mapGroupKeys(x.Keys, fn)
		return &c
	case *Mstats:
		c := *x
		c.Where = Map(x.Where, fn)
		c.Aggs = mapAggs(x.Aggs, fn)
		c.Keys = mapGroupKeys(x.Keys, fn)
		return &c
	case *Opaque:
		c := *x
		return &c
	}
	return st
}

func mapGroupKeys(keys []Key, fn func(Expr) Expr) []Key {
	out := make([]Key, len(keys))
	for i, key := range keys {
		out[i] = key
		out[i].Value = Map(key.Value, fn)
	}
	return out
}

func mapAggs(aggs []Agg, fn func(Expr) Expr) []Agg {
	out := make([]Agg, len(aggs))
	for i, agg := range aggs {
		out[i] = agg
		out[i].Args = mapList(agg.Args, fn)
		out[i].Cond = Map(agg.Cond, fn)
	}
	return out
}

// StageExprs returns the expressions a stage holds directly. Sub-pipelines
// are not entered; use SubPipelines for them.
func StageExprs(st Stage) []Expr {
	var out []Expr
	add := func(items ...Expr) {
		for _, item := range items {
			if item != nil {
				out = append(out, item)
			}
		}
	}
	switch x := st.(type) {
	case *Filter:
		add(x.Cond)
	case *Extend:
		for _, set := range x.Sets {
			add(set.Value)
		}
	case *Project:
		for _, col := range x.Cols {
			add(col.From)
		}
	case *Aggregate:
		for _, key := range x.Keys {
			add(key.Value)
		}
		for _, agg := range x.Aggs {
			add(agg.Args...)
			add(agg.Cond)
		}
	case *Sort:
		for _, key := range x.Keys {
			add(key.Value)
		}
	case *Top:
		for _, key := range x.Keys {
			add(key.Value)
		}
	case *Dedup:
		add(x.Keys...)
	case *Lookup:
		for _, col := range x.Out {
			add(col.From)
		}
	case *Extract:
		add(x.From)
	case *Sequence:
		for _, step := range x.Steps {
			add(step.Cond)
		}
		if x.Until != nil {
			add(x.Until.Cond)
		}
	case *Pivot:
		add(addGroupKeys(x.Keys)...)
		add(addGroupKeys(x.Split)...)
		add(addAggs(x.Aggs)...)
	case *Transaction:
		add(x.Start, x.End)
	case *MakeSeries:
		add(addGroupKeys(x.Keys)...)
		add(x.From, x.To, x.Step, x.Default)
		add(addAggs(x.Aggs)...)
	case *MvApply:
		add(x.Value)
	case *TopNested:
		for _, level := range x.Levels {
			add(addAggs(level.By)...)
		}
	case *FillNull:
		add(x.Value)
	case *Tstats:
		add(x.Where)
		add(addGroupKeys(x.Keys)...)
		add(addAggs(x.Aggs)...)
	case *Mstats:
		add(x.Where)
		add(addGroupKeys(x.Keys)...)
		add(addAggs(x.Aggs)...)
	}
	return out
}

func addGroupKeys(keys []Key) []Expr {
	var out []Expr
	for _, key := range keys {
		if key.Value != nil {
			out = append(out, key.Value)
		}
	}
	return out
}

func addAggs(aggs []Agg) []Expr {
	var out []Expr
	for _, agg := range aggs {
		out = append(out, agg.Args...)
		if agg.Cond != nil {
			out = append(out, agg.Cond)
		}
	}
	return out
}

// SubPipelines returns the pipelines nested directly in a stage, including
// the ones inside its expressions (InQuery, Scalar).
func SubPipelines(st Stage) []*Pipeline {
	var out []*Pipeline
	switch x := st.(type) {
	case *Join:
		out = append(out, x.Right)
	case *Union:
		out = append(out, x.Branches...)
	case *Lookup:
		if x.Right != nil {
			out = append(out, x.Right)
		}
	case *MvApply:
		if x.Sub != nil {
			out = append(out, x.Sub)
		}
	}
	for _, e := range StageExprs(st) {
		out = append(out, exprPipelines(e)...)
	}
	return out
}

func exprPipelines(e Expr) []*Pipeline {
	var out []*Pipeline
	Walk(e, func(n Expr) {
		switch x := n.(type) {
		case *InQuery:
			out = append(out, x.Sub)
		case *Scalar:
			out = append(out, x.Sub)
		}
	})
	return out
}

// Reads returns the distinct field names e reads, in first-use order; the
// time of the event counts as TimeName. It does not enter sub-pipelines.
func Reads(e Expr) []string {
	var out []string
	seen := map[string]bool{}
	Walk(e, func(n Expr) {
		name := ""
		switch x := n.(type) {
		case *Field:
			name = x.Name
		case *EventTime:
			name = TimeName
		default:
			return
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	})
	return out
}

// StageReads returns the distinct field names a stage reads directly.
func StageReads(st Stage) []string {
	var out []string
	seen := map[string]bool{}
	add := func(names ...string) {
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	for _, e := range StageExprs(st) {
		add(Reads(e)...)
	}
	switch x := st.(type) {
	case *Project:
		for _, col := range x.Cols {
			if col.From == nil {
				add(col.Name)
			}
		}
	case *Aggregate:
		for _, key := range x.Keys {
			if key.Value == nil {
				add(key.Name)
			}
		}
	case *Join:
		for _, key := range x.Keys {
			add(key.Left)
		}
	case *Lookup:
		for _, key := range x.Keys {
			add(key.Left)
		}
	case *Expand:
		if len(x.Fields) > 0 {
			add(x.Fields...)
		} else {
			add(x.Field)
		}
	case *Sequence:
		add(x.By...)
		for _, step := range x.Steps {
			add(step.By...)
		}
	case *Pivot:
		for _, key := range append(append([]Key(nil), x.Keys...), x.Split...) {
			if key.Value == nil {
				add(key.Name)
			}
		}
	case *Transaction:
		add(x.By...)
	case *BagUnpack:
		add(x.Column)
	case *MakeSeries:
		add(x.TimeColumn)
		for _, key := range x.Keys {
			if key.Value == nil {
				add(key.Name)
			}
		}
	case *MvApply:
		add(x.Name)
	case *TopNested:
		for _, level := range x.Levels {
			add(level.Of...)
		}
	case *MapSearch:
		add(x.Fields...)
	case *AnomalyDetection:
		add(x.Fields...)
		add(x.By...)
	case *Transpose:
		if x.HeaderField != "" {
			add(x.HeaderField)
		}
	case *Tstats:
		for _, key := range x.Keys {
			if key.Value == nil {
				add(key.Name)
			}
		}
	case *TopValues:
		add(x.Fields...)
		add(x.By...)
	case *Makemv:
		add(x.Field)
	case *Bucket:
		add(x.Field)
	case *Untable:
		add(x.Key)
	case *Cluster:
		if x.Field != "" {
			add(x.Field)
		}
	case *Trendline:
		for _, term := range x.Terms {
			add(term.Field)
		}
	case *Mstats:
		for _, key := range x.Keys {
			if key.Value == nil {
				add(key.Name)
			}
		}
	case *Foreach:
		add(x.Fields...)
	case *Predict:
		add(x.Fields...)
	case *Kmeans:
		add(x.Fields...)
	case *Xyseries:
		add(x.XField, x.YNameField)
		add(x.YDataFields...)
	}
	return out
}

// Defines returns the field names a stage creates, replaces, renames or
// removes. all is set when the stage may change any field or changes which
// rows exist in a way that depends on more than one row (aggregate, limit,
// dedup, join, union, sequence, opaque): nothing can be moved across it.
func Defines(st Stage) (names []string, all bool) {
	switch x := st.(type) {
	case *Filter, *Sort, *Unsorted:
		return nil, false
	case *Extend:
		for _, set := range x.Sets {
			names = append(names, set.Name)
		}
		return names, false
	case *Project:
		switch x.Mode {
		case Keep:
			// Fields that are not named disappear. Commutes looks closer.
			return nil, true
		case Reorder:
			return nil, false
		}
		for _, col := range x.Cols {
			if col.Glob {
				return nil, true
			}
			names = append(names, col.Name)
			if f, ok := col.From.(*Field); ok {
				names = append(names, f.Name)
			}
		}
		return names, false
	case *Extract:
		return x.Names, false
	case *Expand:
		if len(x.Fields) > 0 {
			return slices.Clone(x.Fields), false
		}
		return []string{x.Field}, false
	case *Lookup:
		if x.Out == nil {
			return nil, true
		}
		for _, col := range x.Out {
			names = append(names, col.Name)
		}
		return names, false
	case *Makemv:
		return []string{x.Field}, false
	case *Bucket:
		return []string{x.Field}, false
	case *Trendline:
		for _, term := range x.Terms {
			name := term.Name
			if name == "" {
				name = term.Kind + term.Period + "(" + term.Field + ")"
			}
			names = append(names, name)
		}
		return names, false
	case *OutputLookup, *OutputCSV:
		return nil, false
	case *Format:
		return []string{"search"}, false
	}
	return nil, true
}

// Makes reports whether a step of the query, at any depth, makes, replaces,
// renames or removes the column a field name reads (see Under): such a name
// is not, or not everywhere, a field of the source. It does not look at where
// in the query the name is read.
func Makes(q *Query, name string) bool {
	return madeIn(Pipelines(q), name)
}

// madeIn reports whether a step of the pipelines makes, replaces, renames or
// removes a column that a field of that name reads.
func madeIn(pipelines []*Pipeline, name string) bool {
	for _, p := range pipelines {
		for _, st := range p.Stages {
			names, _ := Defines(st)
			for _, o := range outputs(st) {
				names = append(names, o.name)
			}
			if slices.ContainsFunc(names, func(made string) bool { return Under(name, made) }) {
				return true
			}
		}
	}
	return false
}

// madeBefore reports whether a column that a field of that name reads is in
// the rows that step at of p gets: a step of p before it makes it, or rows
// that come in there have it (those of the queries the source is made of, of
// a branch, of the other side of a join, of a query inside an earlier step).
// A step behind that place and a query whose rows never get there make no
// column of those rows.
func madeBefore(p *Pipeline, at int, name string) bool {
	before := &Pipeline{Source: p.Source, Stages: p.Stages[:at]}
	return madeIn(Pipelines(&Query{Root: before}), name)
}

// Under reports whether reading the field named read may read the column
// named column: the column itself, or a name under it (user.name of user). A
// name that only starts alike (username, user_name) is another field.
//
// A field name is one name, dots and all, and a reader gives an Index for a
// member of a column the query made. The languages disagree about a dotted
// name under such a column all the same (Kusto reads the member of the new
// value, Splunk another field), so a test of it is never moved across the
// step that makes the column.
func Under(read, column string) bool {
	return read == column || len(read) > len(column) && read[len(column)] == '.' && read[:len(column)] == column
}

// PathKey returns the text of a member's key that can be a part of a dotted
// field name: text that is not empty and holds no period and no space. With
// such a key a member of a field of the source is the field of that name
// under it (d["k"] is d.k).
func PathKey(key Expr) (string, bool) {
	lit, ok := key.(*Lit)
	if !ok || lit.Kind != String || lit.Text == "" || strings.ContainsAny(lit.Text, ". ") {
		return "", false
	}
	return lit.Text, true
}

// underAny reports whether read is under one of the columns.
func underAny(read string, columns map[string]bool) bool {
	if columns[read] {
		return true
	}
	for i := range len(read) {
		if read[i] == '.' && columns[read[:i]] {
			return true
		}
	}
	return false
}

// Commutes reports whether a filter that follows the skipped stages keeps the
// same rows when it runs before them: none of them may change the set of rows
// beyond row-by-row effects, and none may define a field the filter reads, or
// the column of a member it reads (Under). A skipped Filter always commutes
// here: the canonical form keeps a test behind a filter that calls a function
// the plan does not know itself (canon.place), and a writer asks this for a
// test whose filter before it is carried. A filter that calls such a
// function never commutes.
func Commutes(f *Filter, skipped []Stage) bool {
	reads := map[string]bool{}
	for _, name := range Reads(f.Cond) {
		reads[name] = true
	}
	free := true
	Walk(f.Cond, func(n Expr) {
		switch x := n.(type) {
		case *AnyField, *InQuery, *Scalar, *OpaqueExpr:
			free = false
		case *Call:
			// What a function the plan has no name for reads is not known:
			// it may be the row before.
			if x.Fn == "" {
				free = false
			}
		}
	})
	if !free {
		return false
	}
	for _, st := range skipped {
		if p, ok := st.(*Project); ok && p.Mode == Keep {
			// A plain keep list commutes when it keeps every field the filter reads.
			kept := map[string]bool{}
			for _, col := range p.Cols {
				if col.From != nil || col.Glob {
					return false
				}
				kept[col.Name] = true
			}
			for name := range reads {
				if !kept[name] {
					return false
				}
			}
			continue
		}
		names, all := Defines(st)
		if all {
			return false
		}
		for _, name := range names {
			for read := range reads {
				if Under(read, name) {
					return false
				}
			}
		}
	}
	return true
}

// TimeBound reports whether e only limits the time of the event by a value
// that is the same for every row: a comparison (before or after, not equal)
// of the event time with a literal, now, a relative time or a calculation of
// those, or an And of such tests. A language that takes the searched time
// range beside the query carries such a test with the reason TimeRange.
func TimeBound(e Expr) bool {
	switch x := e.(type) {
	case *And:
		for _, item := range x.Items {
			if !TimeBound(item) {
				return false
			}
		}
		return len(x.Items) > 0
	case *Cmp:
		if x.Op == Eq {
			return false
		}
		_, left := x.L.(*EventTime)
		_, right := x.R.(*EventTime)
		switch {
		case left && !right:
			return constant(x.R)
		case right && !left:
			return constant(x.L)
		}
	}
	return false
}

// constant reports whether e reads nothing of the row: it is built from
// literals, calls and arithmetic alone.
func constant(e Expr) bool {
	if e == nil {
		return false
	}
	same := true
	Walk(e, func(n Expr) {
		switch n.(type) {
		case *Lit, *Call, *Arith, *Neg:
		default:
			same = false
		}
	})
	return same
}

// At returns a copy of e in which every node has the place span. What a
// reader returns for a text that is not the query's own (a carried part read
// again) gets the place of that part this way. Sub-queries are not entered.
func At(e Expr, span Span) Expr {
	return Map(e, func(n Expr) Expr {
		if s, ok := n.(interface{ moveTo(Span) }); ok {
			s.moveTo(span)
		}
		return n
	})
}
