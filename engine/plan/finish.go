package plan

// TimeName is the name of the time of the event wherever a plan names a field
// instead of reading it: an assigned field, a column of a projection, a group
// key, an aggregate's output, a join key. Reading it is EventTime. A writer
// spells both as its language's field for the time of the event (SPL _time,
// EQL @timestamp), so a time bucket that a KQL query calls TimeGenerated is
// _time in SPL, and a later step that reads it still finds it.
const TimeName = "@time"

// RawName is the field a writer uses for the text of the event (AnyField)
// where a value is read from it and its language has no field for that text:
// a function argument, the text a regular expression takes groups from. The
// writer adds the note NoteEventText, which says the name stands for that
// text and is to be replaced by the column that holds it. A test of the whole
// event stays the language's own search over every field.
const RawName = "_raw"

// Finish puts a plan that a reader has built into the form all readers share.
// A reader calls it once, as its last step.
//
//   - The fields the language uses for the time of the event (timeNames)
//     become EventTime where they are read and TimeName where they are named.
//     The first of them that the query uses is kept in Query.TimeField.
//   - A step that computes one field, directly followed by the aggregation
//     that groups by it, becomes that aggregation's key (KQL "summarize by
//     bin(t, 1h)" and SPL "bin _time span=1h | stats by _time" are one plan).
//   - Marks that change nothing are cleared: the order of a single assignment
//     and the missing-key rule of an aggregation whose keys all have a value.
func Finish(q *Query, timeNames ...string) *Query {
	if q == nil {
		return nil
	}
	if len(timeNames) > 0 {
		t := &timeNamer{names: map[string]bool{}}
		for _, name := range timeNames {
			t.names[name] = true
		}
		for _, let := range q.Lets {
			let.Value = Map(let.Value, t.read)
			let.Table = t.pipeline(MapPipeline(let.Table, t.read))
		}
		q.Root = t.pipeline(MapPipeline(q.Root, t.read))
		q.TimeField = t.used
	}
	for _, let := range q.Lets {
		normalize(let.Table)
		for _, sub := range exprPipelines(let.Value) {
			normalize(sub)
		}
	}
	normalize(q.Root)
	return q
}

type timeNamer struct {
	names map[string]bool
	// used is the first of the names that the query uses.
	used string
}

// is reports whether name is one of the event-time names, and notes its use.
func (t *timeNamer) is(name string) bool {
	if !t.names[name] {
		return false
	}
	if t.used == "" {
		t.used = name
	}
	return true
}

// read turns a read of the event-time field into EventTime. Sub-queries
// inside an expression get their names done here, because only Map reaches
// them.
func (t *timeNamer) read(e Expr) Expr {
	switch x := e.(type) {
	case *Field:
		if t.is(x.Name) {
			return &EventTime{Span: x.Span}
		}
	case *InQuery:
		t.pipeline(x.Sub)
	case *Scalar:
		t.pipeline(x.Sub)
	}
	return e
}

func (t *timeNamer) name(name string) string {
	if t.is(name) {
		return TimeName
	}
	return name
}

func (t *timeNamer) list(names []string) {
	for i, name := range names {
		names[i] = t.name(name)
	}
}

func (t *timeNamer) cols(cols []Col) {
	for i := range cols {
		if !cols[i].Glob {
			cols[i].Name = t.name(cols[i].Name)
		}
	}
}

func (t *timeNamer) keys(keys []JoinKey) {
	for i := range keys {
		keys[i].Left, keys[i].Right = t.name(keys[i].Left), t.name(keys[i].Right)
	}
}

// pipeline renames in place: p is a fresh copy from MapPipeline. It enters
// the pipelines that are part of the structure; those inside expressions are
// done by read.
func (t *timeNamer) pipeline(p *Pipeline) *Pipeline {
	if p == nil {
		return nil
	}
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			t.pipeline(sub)
		}
	}
	for _, st := range p.Stages {
		switch x := st.(type) {
		case *Extend:
			for i := range x.Sets {
				x.Sets[i].Name = t.name(x.Sets[i].Name)
			}
		case *Project:
			t.cols(x.Cols)
			if x.Mode == Rename {
				// The source of a rename stays a field: it is a name, too.
				for i, col := range x.Cols {
					if at, ok := col.From.(*EventTime); ok {
						x.Cols[i].From = &Field{Span: at.Span, Name: TimeName}
					}
				}
			}
		case *Aggregate:
			for i := range x.Keys {
				x.Keys[i].Name = t.name(x.Keys[i].Name)
			}
			for i := range x.Aggs {
				x.Aggs[i].Name = t.name(x.Aggs[i].Name)
			}
		case *Join:
			x.Keys = append([]JoinKey(nil), x.Keys...)
			t.keys(x.Keys)
			t.pipeline(x.Right)
		case *Union:
			for _, branch := range x.Branches {
				t.pipeline(branch)
			}
		case *Lookup:
			x.Keys = append([]JoinKey(nil), x.Keys...)
			t.keys(x.Keys)
			t.cols(x.Out)
			t.pipeline(x.Right)
		case *Extract:
			x.Names = append([]string(nil), x.Names...)
			t.list(x.Names)
		case *Expand:
			x.Field = t.name(x.Field)
		case *Sequence:
			x.By = append([]string(nil), x.By...)
			t.list(x.By)
			for i := range x.Steps {
				x.Steps[i].By = append([]string(nil), x.Steps[i].By...)
				t.list(x.Steps[i].By)
			}
		}
	}
	return p
}

// normalize applies the stage rules of Finish to p and to every pipeline
// inside it.
func normalize(p *Pipeline) {
	if p == nil {
		return
	}
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			normalize(sub)
		}
	}
	for _, st := range p.Stages {
		for _, sub := range SubPipelines(st) {
			normalize(sub)
		}
	}
	p.Stages = fuseKeys(p.Stages)
	for i, st := range p.Stages {
		switch x := st.(type) {
		case *Extend:
			if len(x.Sets) < 2 {
				x.Sequential = false
			}
		case *Aggregate:
			if x.KeepMissing && KeysPresent(p.Stages, i) {
				x.KeepMissing = false
			}
		}
	}
}

// fuseKeys joins a step that computes one field with the aggregation that
// directly follows and groups by that field: the value becomes the key's
// value. Nothing else may read the field in that aggregation, because there
// it would mean the value before the step.
func fuseKeys(stages []Stage) []Stage {
	// One pass joins the step next to the aggregation; the step before it is
	// then the next one. The result must not change when it is finished again.
	for {
		out := fuseOnce(stages)
		if len(out) == len(stages) {
			return out
		}
		stages = out
	}
}

func fuseOnce(stages []Stage) []Stage {
	sameStep := func(a, b Stage) bool { return !a.Pos().Empty() && a.Pos() == b.Pos() }
	var out []Stage
	for i := 0; i < len(stages); i++ {
		set, ok := stages[i].(*Extend)
		// The step must start with the assignment: stages before it in the
		// same step belong to something larger.
		if ok && len(set.Sets) == 1 && i+1 < len(stages) && !(i > 0 && sameStep(stages[i-1], set)) {
			if agg, ok := stages[i+1].(*Aggregate); ok && fusable(set.Sets[0], agg) {
				for k := range agg.Keys {
					if agg.Keys[k].Name == set.Sets[0].Name {
						agg.Keys[k].Value = set.Sets[0].Value
					}
				}
				if !sameStep(set, agg) {
					// The aggregation's step now covers both; every stage of
					// that step moves with it.
					old, span := agg.Span, cover(set.Span, agg.Span)
					for j := i + 1; j < len(stages) && (j == i+1 || (!old.Empty() && stages[j].Pos() == old)); j++ {
						respan(stages[j], span)
					}
				}
				continue
			}
		}
		out = append(out, stages[i])
	}
	return out
}

func fusable(set Assign, agg *Aggregate) bool {
	if agg.Scope != PerGroup || set.Value == nil {
		return false
	}
	reads := func(e Expr) bool {
		found := false
		Walk(e, func(n Expr) {
			switch x := n.(type) {
			case *Field:
				found = found || x.Name == set.Name
			case *EventTime:
				found = found || set.Name == TimeName
			case *InQuery, *Scalar, *OpaqueExpr:
				// Text or a sub-query may read it without showing it.
				found = true
			}
		})
		return found
	}
	keyed := false
	for _, key := range agg.Keys {
		switch {
		case key.Name == set.Name && key.Value == nil:
			keyed = true
		case key.Name == set.Name:
			return false
		case key.Value != nil && reads(key.Value):
			return false
		}
	}
	if !keyed {
		return false
	}
	for _, a := range agg.Aggs {
		if a.Name == set.Name || (a.Cond != nil && reads(a.Cond)) {
			return false
		}
		for _, arg := range a.Args {
			if reads(arg) {
				return false
			}
		}
	}
	return true
}

func cover(a, b Span) Span {
	switch {
	case a.Empty():
		return b
	case b.Empty():
		return a
	}
	return Span{Start: min(a.Start, b.Start), End: max(a.End, b.End)}
}

// respan gives a stage a new span. Stages of one source step share a span,
// so a step that grows moves all of them.
func respan(st Stage, span Span) {
	switch x := st.(type) {
	case *Filter:
		x.Span = span
	case *Extend:
		x.Span = span
	case *Project:
		x.Span = span
	case *Aggregate:
		x.Span = span
	case *Sort:
		x.Span = span
	case *Limit:
		x.Span = span
	case *Top:
		x.Span = span
	case *Dedup:
		x.Span = span
	case *Join:
		x.Span = span
	case *Union:
		x.Span = span
	case *Lookup:
		x.Span = span
	case *Extract:
		x.Span = span
	case *Expand:
		x.Span = span
	case *Sequence:
		x.Span = span
	case *Opaque:
		x.Span = span
	}
}
