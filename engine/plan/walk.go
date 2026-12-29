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
func Walk(e Expr, fn func(Expr)) { walkMeter(e, fn, nil) }

func walkMeter(e Expr, fn func(Expr), m *finishMeter) {
	if e == nil {
		return
	}
	if m != nil {
		done := m.enter()
		defer done()
		m.visit(1)
	}
	fn(e)
	walkChild := func(child Expr) {
		if m != nil {
			m.visit(1)
		}
		walkMeter(child, fn, m)
	}
	switch x := e.(type) {
	case *And:
		for _, child := range x.Items {
			walkChild(child)
		}
	case *Or:
		for _, child := range x.Items {
			walkChild(child)
		}
	case *Not:
		walkChild(x.X)
	case *Cmp:
		walkChild(x.L)
		walkChild(x.R)
	case *Match:
		walkChild(x.X)
		if x.Pattern != nil {
			walkChild(x.Pattern)
		}
	case *In:
		walkChild(x.X)
		for _, child := range x.Items {
			walkChild(child)
		}
	case *InQuery:
		walkChild(x.X)
	case *IsNull:
		walkChild(x.X)
	case *IsEmpty:
		walkChild(x.X)
	case *Arith:
		walkChild(x.L)
		walkChild(x.R)
	case *Neg:
		walkChild(x.X)
	case *Call:
		for _, child := range x.Args {
			walkChild(child)
		}
	case *Index:
		walkChild(x.X)
		walkChild(x.Key)
	}
}

// Map rebuilds e bottom-up: every child is mapped first, then fn is applied
// to the node. Nodes are copied, never changed in place. Sub-pipelines are
// mapped with MapPipeline.
func Map(e Expr, fn func(Expr) Expr) Expr { return mapExpr(e, fn, nil) }

func mapExpr(e Expr, fn func(Expr) Expr, m *finishMeter) Expr {
	if e == nil {
		return nil
	}
	if m != nil {
		done := m.enter()
		defer done()
		m.visit(1)
		m.reserve(NativeCost{Nodes: 1})
	}
	list := func(in []Expr) []Expr {
		if in == nil {
			return nil
		}
		if m != nil {
			m.reserve(NativeCost{Slots: len(in)})
		}
		out := make([]Expr, len(in))
		for i, item := range in {
			if m != nil {
				m.visit(1)
			}
			out[i] = mapExpr(item, fn, m)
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
		c.X = mapExpr(x.X, fn, m)
		return fn(&c)
	case *Cmp:
		c := *x
		c.L, c.R = mapExpr(x.L, fn, m), mapExpr(x.R, fn, m)
		return fn(&c)
	case *Match:
		c := *x
		c.X, c.Pattern = mapExpr(x.X, fn, m), mapExpr(x.Pattern, fn, m)
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Glob)})
			m.visit(len(x.Glob))
		}
		c.Glob = slices.Clone(x.Glob)
		return fn(&c)
	case *In:
		c := *x
		c.X, c.Items = mapExpr(x.X, fn, m), list(x.Items)
		return fn(&c)
	case *InQuery:
		c := *x
		c.X, c.Sub = mapExpr(x.X, fn, m), mapPipelineMeter(x.Sub, fn, m)
		return fn(&c)
	case *IsNull:
		c := *x
		c.X = mapExpr(x.X, fn, m)
		return fn(&c)
	case *IsEmpty:
		c := *x
		c.X = mapExpr(x.X, fn, m)
		return fn(&c)
	case *Arith:
		c := *x
		c.L, c.R = mapExpr(x.L, fn, m), mapExpr(x.R, fn, m)
		return fn(&c)
	case *Neg:
		c := *x
		c.X = mapExpr(x.X, fn, m)
		return fn(&c)
	case *Call:
		c := *x
		c.Args = list(x.Args)
		return fn(&c)
	case *Index:
		c := *x
		c.X, c.Key = mapExpr(x.X, fn, m), mapExpr(x.Key, fn, m)
		return fn(&c)
	case *Scalar:
		c := *x
		c.Sub = mapPipelineMeter(x.Sub, fn, m)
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
func MapPipeline(p *Pipeline, fn func(Expr) Expr) *Pipeline { return mapPipelineMeter(p, fn, nil) }

func mapPipelineMeter(p *Pipeline, fn func(Expr) Expr, m *finishMeter) *Pipeline {
	if p == nil {
		return nil
	}
	if m != nil {
		done := m.enter()
		defer done()
		m.visit(1)
		m.reserve(NativeCost{Slots: len(p.Stages)})
	}
	c := *p
	if p.Source != nil {
		s := *p.Source
		if m != nil {
			m.reserve(NativeCost{Slots: len(p.Source.Names)})
			m.visit(len(p.Source.Names))
		}
		s.Names = append([]string(nil), p.Source.Names...)
		s.Args = mapListMeter(p.Source.Args, fn, m)
		if p.Source.Rows != nil {
			if m != nil {
				m.reserve(NativeCost{Slots: len(p.Source.Rows)})
			}
			s.Rows = make([][]Expr, len(p.Source.Rows))
			for i, row := range p.Source.Rows {
				if m != nil {
					m.visit(1)
				}
				s.Rows[i] = mapListMeter(row, fn, m)
			}
		}
		if m != nil {
			m.reserve(NativeCost{Slots: len(p.Source.Sub)})
		}
		s.Sub = make([]*Pipeline, len(p.Source.Sub))
		for i, sub := range p.Source.Sub {
			if m != nil {
				m.visit(1)
			}
			s.Sub[i] = mapPipelineMeter(sub, fn, m)
		}
		if len(s.Sub) == 0 {
			s.Sub = nil
		}
		c.Source = &s
	}
	c.Stages = make([]Stage, len(p.Stages))
	for i, st := range p.Stages {
		if m != nil {
			m.visit(1)
		}
		c.Stages[i] = mapStageMeter(st, fn, m)
	}
	return &c
}

func mapListMeter(in []Expr, fn func(Expr) Expr, m *finishMeter) []Expr {
	if in == nil {
		return nil
	}
	if m != nil {
		m.reserve(NativeCost{Slots: len(in)})
	}
	out := make([]Expr, len(in))
	for i, item := range in {
		if m != nil {
			m.visit(1)
		}
		out[i] = mapExpr(item, fn, m)
	}
	return out
}

func mapKeysMeter(in []SortKey, fn func(Expr) Expr, m *finishMeter) []SortKey {
	if m != nil {
		m.reserve(NativeCost{Slots: len(in)})
	}
	out := make([]SortKey, len(in))
	for i, key := range in {
		if m != nil {
			m.visit(1)
		}
		out[i] = key
		out[i].Value = mapExpr(key.Value, fn, m)
	}
	return out
}

func mapColsMeter(in []Col, fn func(Expr) Expr, m *finishMeter) []Col {
	if in == nil {
		return nil
	}
	if m != nil {
		m.reserve(NativeCost{Slots: len(in)})
	}
	out := make([]Col, len(in))
	for i, col := range in {
		if m != nil {
			m.visit(1)
		}
		out[i] = col
		out[i].From = mapExpr(col.From, fn, m)
	}
	return out
}

// MapStage copies st with every expression in it mapped by fn, including the
// expressions of sub-pipelines.
func MapStage(st Stage, fn func(Expr) Expr) Stage { return mapStageMeter(st, fn, nil) }

func mapStageMeter(st Stage, fn func(Expr) Expr, m *finishMeter) Stage {
	if m != nil {
		m.visit(1)
		m.reserve(NativeCost{Slots: 1})
	}
	switch x := st.(type) {
	case *Filter:
		c := *x
		c.Cond = mapExpr(x.Cond, fn, m)
		return &c
	case *Extend:
		c := *x
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Sets)})
		}
		c.Sets = make([]Assign, len(x.Sets))
		for i, set := range x.Sets {
			if m != nil {
				m.visit(1)
			}
			c.Sets[i] = set
			c.Sets[i].Value = mapExpr(set.Value, fn, m)
		}
		return &c
	case *Project:
		c := *x
		c.Cols = mapColsMeter(x.Cols, fn, m)
		return &c
	case *Aggregate:
		c := *x
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Keys) + len(x.Aggs)})
		}
		c.Keys = make([]Key, len(x.Keys))
		for i, key := range x.Keys {
			if m != nil {
				m.visit(1)
			}
			c.Keys[i] = key
			c.Keys[i].Value = mapExpr(key.Value, fn, m)
		}
		c.Aggs = make([]Agg, len(x.Aggs))
		for i, agg := range x.Aggs {
			if m != nil {
				m.visit(1)
			}
			c.Aggs[i] = agg
			c.Aggs[i].Args = mapListMeter(agg.Args, fn, m)
			c.Aggs[i].Cond = mapExpr(agg.Cond, fn, m)
		}
		return &c
	case *Sort:
		c := *x
		c.Keys = mapKeysMeter(x.Keys, fn, m)
		return &c
	case *Top:
		c := *x
		c.Keys = mapKeysMeter(x.Keys, fn, m)
		return &c
	case *Dedup:
		c := *x
		c.Keys = mapListMeter(x.Keys, fn, m)
		return &c
	case *Join:
		c := *x
		c.Right = mapPipelineMeter(x.Right, fn, m)
		return &c
	case *Union:
		c := *x
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Branches)})
		}
		c.Branches = make([]*Pipeline, len(x.Branches))
		for i, branch := range x.Branches {
			if m != nil {
				m.visit(1)
			}
			c.Branches[i] = mapPipelineMeter(branch, fn, m)
		}
		return &c
	case *Lookup:
		c := *x
		c.Right = mapPipelineMeter(x.Right, fn, m)
		c.Out = mapColsMeter(x.Out, fn, m)
		return &c
	case *Extract:
		c := *x
		c.From = mapExpr(x.From, fn, m)
		return &c
	case *Sequence:
		c := *x
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Steps)})
		}
		c.Steps = make([]SeqStep, len(x.Steps))
		for i, step := range x.Steps {
			if m != nil {
				m.visit(1)
			}
			c.Steps[i] = step
			c.Steps[i].Cond = mapExpr(step.Cond, fn, m)
		}
		if x.Until != nil {
			until := *x.Until
			until.Cond = mapExpr(x.Until.Cond, fn, m)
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
		c.Keys = mapGroupKeysMeter(x.Keys, fn, m)
		c.Split = mapGroupKeysMeter(x.Split, fn, m)
		c.Aggs = mapAggsMeter(x.Aggs, fn, m)
		return &c
	case *Totals:
		c := *x
		return &c
	case *Transaction:
		c := *x
		c.Start = mapExpr(x.Start, fn, m)
		c.End = mapExpr(x.End, fn, m)
		return &c
	case *BagUnpack:
		c := *x
		return &c
	case *MakeSeries:
		c := *x
		c.Keys = mapGroupKeysMeter(x.Keys, fn, m)
		c.From = mapExpr(x.From, fn, m)
		c.To = mapExpr(x.To, fn, m)
		c.Aggs = mapAggsMeter(x.Aggs, fn, m)
		c.Default = mapExpr(x.Default, fn, m)
		return &c
	case *MvApply:
		c := *x
		c.Value = mapExpr(x.Value, fn, m)
		c.Sub = mapPipelineMeter(x.Sub, fn, m)
		return &c
	case *TopNested:
		c := *x
		if m != nil {
			m.reserve(NativeCost{Slots: len(x.Levels)})
		}
		c.Levels = make([]TopLevel, len(x.Levels))
		for i, level := range x.Levels {
			if m != nil {
				m.visit(1)
			}
			c.Levels[i] = level
			c.Levels[i].By = mapAggsMeter(level.By, fn, m)
		}
		return &c
	case *FillNull:
		c := *x
		c.Value = mapExpr(x.Value, fn, m)
		return &c
	case *Tstats:
		c := *x
		c.Where = mapExpr(x.Where, fn, m)
		c.Aggs = mapAggsMeter(x.Aggs, fn, m)
		c.Keys = mapGroupKeysMeter(x.Keys, fn, m)
		return &c
	case *Mstats:
		c := *x
		c.Where = mapExpr(x.Where, fn, m)
		c.Aggs = mapAggsMeter(x.Aggs, fn, m)
		c.Keys = mapGroupKeysMeter(x.Keys, fn, m)
		return &c
	case *Opaque:
		c := *x
		return &c
	}
	return st
}

func mapGroupKeysMeter(keys []Key, fn func(Expr) Expr, m *finishMeter) []Key {
	if m != nil {
		m.reserve(NativeCost{Slots: len(keys)})
	}
	out := make([]Key, len(keys))
	for i, key := range keys {
		if m != nil {
			m.visit(1)
		}
		out[i] = key
		out[i].Value = mapExpr(key.Value, fn, m)
	}
	return out
}

func mapAggsMeter(aggs []Agg, fn func(Expr) Expr, m *finishMeter) []Agg {
	if m != nil {
		m.reserve(NativeCost{Slots: len(aggs)})
	}
	out := make([]Agg, len(aggs))
	for i, agg := range aggs {
		if m != nil {
			m.visit(1)
		}
		out[i] = agg
		out[i].Args = mapListMeter(agg.Args, fn, m)
		out[i].Cond = mapExpr(agg.Cond, fn, m)
	}
	return out
}

// StageExprs returns the expressions a stage holds directly. Sub-pipelines
// are not entered; use SubPipelines for them.
func StageExprs(st Stage) []Expr {
	var out []Expr
	stageExprsEach(st, nil, func(e Expr) { out = append(out, e) })
	return out
}

func stageExprsMeter(st Stage, m *finishMeter) []Expr {
	var out []Expr
	stageExprsEach(st, m, func(e Expr) { out = append(out, e) })
	return out
}

func stageExprsEach(st Stage, m *finishMeter, add func(Expr)) {
	one := func(e Expr) {
		if m != nil {
			// Charge the physical list entry even when it contains no expression.
			m.visit(1)
		}
		if e != nil {
			if m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			add(e)
		}
	}
	switch x := st.(type) {
	case *Filter:
		one(x.Cond)
	case *Extend:
		for _, set := range x.Sets {
			one(set.Value)
		}
	case *Project:
		for _, col := range x.Cols {
			one(col.From)
		}
	case *Aggregate:
		for _, key := range x.Keys {
			one(key.Value)
		}
		for _, agg := range x.Aggs {
			for _, arg := range agg.Args {
				one(arg)
			}
			one(agg.Cond)
		}
	case *Sort:
		for _, key := range x.Keys {
			one(key.Value)
		}
	case *Top:
		for _, key := range x.Keys {
			one(key.Value)
		}
	case *Dedup:
		for _, e := range x.Keys {
			one(e)
		}
	case *Lookup:
		for _, col := range x.Out {
			one(col.From)
		}
	case *Extract:
		one(x.From)
	case *Sequence:
		for _, step := range x.Steps {
			one(step.Cond)
		}
		if x.Until != nil {
			one(x.Until.Cond)
		}
	case *Pivot:
		for _, k := range x.Keys {
			one(k.Value)
		}
		for _, k := range x.Split {
			one(k.Value)
		}
		for _, a := range x.Aggs {
			for _, e := range a.Args {
				one(e)
			}
			one(a.Cond)
		}
	case *Transaction:
		one(x.Start)
		one(x.End)
	case *MakeSeries:
		for _, k := range x.Keys {
			one(k.Value)
		}
		one(x.From)
		one(x.To)
		one(x.Step)
		one(x.Default)
		for _, a := range x.Aggs {
			for _, e := range a.Args {
				one(e)
			}
			one(a.Cond)
		}
	case *MvApply:
		one(x.Value)
	case *TopNested:
		for _, level := range x.Levels {
			if m != nil {
				m.visit(1)
			}
			for _, a := range level.By {
				for _, e := range a.Args {
					one(e)
				}
				one(a.Cond)
			}
		}
	case *FillNull:
		one(x.Value)
	case *Tstats:
		one(x.Where)
		for _, k := range x.Keys {
			one(k.Value)
		}
		for _, a := range x.Aggs {
			for _, e := range a.Args {
				one(e)
			}
			one(a.Cond)
		}
	case *Mstats:
		one(x.Where)
		for _, k := range x.Keys {
			one(k.Value)
		}
		for _, a := range x.Aggs {
			for _, e := range a.Args {
				one(e)
			}
			one(a.Cond)
		}
	}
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
	subPipelinesEach(st, nil, func(p *Pipeline) { out = append(out, p) })
	return out
}

func subPipelinesEach(st Stage, m *finishMeter, add func(*Pipeline)) {
	addOne := func(p *Pipeline) {
		if p != nil {
			if m != nil {
				m.visit(1)
				m.reserve(NativeCost{Slots: 1})
			}
			add(p)
		}
	}
	switch x := st.(type) {
	case *Join:
		addOne(x.Right)
	case *Union:
		for _, p := range x.Branches {
			addOne(p)
		}
	case *Lookup:
		addOne(x.Right)
	case *MvApply:
		addOne(x.Sub)
	}
	stageExprsEach(st, m, func(e Expr) {
		walkMeter(e, func(n Expr) {
			switch x := n.(type) {
			case *InQuery:
				addOne(x.Sub)
			case *Scalar:
				addOne(x.Sub)
			}
		}, m)
	})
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

func exprPipelinesEach(e Expr, m *finishMeter, add func(*Pipeline)) {
	walkMeter(e, func(n Expr) {
		switch x := n.(type) {
		case *InQuery:
			if m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			add(x.Sub)
		case *Scalar:
			if m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			add(x.Sub)
		}
	}, m)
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
	return definesMeter(st, nil)
}

func definesMeter(st Stage, m *finishMeter) (names []string, all bool) {
	add := func(name string) {
		if m != nil {
			m.visit(len(name) + 1)
			m.reserve(NativeCost{Slots: 1})
		}
		names = append(names, name)
	}
	switch x := st.(type) {
	case *Filter, *Sort, *Unsorted:
		return nil, false
	case *Extend:
		for _, set := range x.Sets {
			add(set.Name)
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
			add(col.Name)
			if f, ok := col.From.(*Field); ok {
				add(f.Name)
			}
		}
		return names, false
	case *Extract:
		return x.Names, false
	case *Expand:
		if len(x.Fields) > 0 {
			if m != nil {
				m.reserve(NativeCost{Slots: len(x.Fields)})
			}
			return slices.Clone(x.Fields), false
		}
		if m != nil {
			m.reserve(NativeCost{Slots: 1})
		}
		return []string{x.Field}, false
	case *Lookup:
		if x.Out == nil {
			return nil, true
		}
		for _, col := range x.Out {
			add(col.Name)
		}
		return names, false
	case *Makemv:
		if m != nil {
			m.reserve(NativeCost{Slots: 1})
		}
		return []string{x.Field}, false
	case *Bucket:
		if m != nil {
			m.reserve(NativeCost{Slots: 1})
		}
		return []string{x.Field}, false
	case *Trendline:
		for _, term := range x.Terms {
			name := term.Name
			if name == "" {
				if m != nil {
					m.reserve(NativeCost{Work: len(term.Kind) + len(term.Period) + len(term.Field) + 2, Bytes: len(term.Kind) + len(term.Period) + len(term.Field) + 2})
				}
				name = term.Kind + term.Period + "(" + term.Field + ")"
			}
			add(name)
		}
		return names, false
	case *OutputLookup, *OutputCSV:
		return nil, false
	case *Format:
		if m != nil {
			m.reserve(NativeCost{Slots: 1})
		}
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
