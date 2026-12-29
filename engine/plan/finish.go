package plan

type finishChecks struct {
	meter *finishMeter
	err   error
}

func (c *finishChecks) step() bool {
	if c == nil || c.meter == nil {
		return true
	}
	c.meter.visit(1)
	return true
}

func meterOf(c *finishChecks) *finishMeter {
	if c == nil {
		return nil
	}
	return c.meter
}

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
//   - A text test has its plain form (PlainTests): a value in one letter
//     case against text in that case is a test that ignores letter case.
func Finish(q *Query, timeNames ...string) *Query {
	out, _ := finish(q, nil, timeNames...)
	return out
}

func finish(q *Query, checks *finishChecks, timeNames ...string) (*Query, error) {
	if q == nil {
		return nil, nil
	}
	check := func() bool { return checks == nil || checks.step() }
	if !check() {
		return nil, checks.err
	}
	if len(timeNames) > 0 {
		if checks != nil {
			checks.meter.reserve(NativeCost{Slots: 2})
		}
		t := &timeNamer{order: timeNames, names: map[string]bool{}, ends: map[string]map[string]bool{}, checks: checks}
		if checks != nil {
			checks.meter.reserve(NativeCost{Slots: len(timeNames)})
		}
		for _, name := range timeNames {
			if checks != nil {
				checks.meter.visit(satAdd(len(name), 1))
			}
			t.names[name] = true
		}
		for _, let := range q.Lets {
			if !check() {
				return nil, checks.err
			}
			let.Value = t.expr(let.Value, nil)
			if m := meterOf(checks); m != nil {
				m.visit(satAdd(len(let.Name), 1))
				if _, ok := t.ends[let.Name]; !ok {
					m.reserve(NativeCost{Slots: 1})
				}
			}
			let.Table, t.ends[let.Name] = t.pipeline(let.Table)
			if !check() {
				return nil, checks.err
			}
		}
		q.Root, _ = t.pipeline(q.Root)
		if !check() {
			return nil, checks.err
		}
		q.TimeField = t.used
	}
	if !check() {
		return nil, checks.err
	}
	for _, let := range q.Lets {
		if checks != nil {
			checks.step()
		}
		if err := normalizeNative(let.Table, checks); err != nil {
			return nil, err
		}
		var nestedErr error
		exprPipelinesEach(let.Value, meterOf(checks), func(sub *Pipeline) {
			if checks != nil {
				checks.step()
			}
			if nestedErr == nil {
				nestedErr = normalizeNative(sub, checks)
			}
		})
		if nestedErr != nil {
			return nil, nestedErr
		}
	}
	if err := normalizeNative(q.Root, checks); err != nil {
		return nil, err
	}
	if !check() {
		return nil, checks.err
	}
	for _, let := range q.Lets {
		if !check() {
			return nil, checks.err
		}
		let.Value = plainTestsMeter(let.Value, meterOf(checks))
		let.Table = mapPipelineMeter(let.Table, func(e Expr) Expr { return plainTestMeter(e, meterOf(checks)) }, meterOf(checks))
		if !check() {
			return nil, checks.err
		}
	}
	if !check() {
		return nil, checks.err
	}
	q.Root = mapPipelineMeter(q.Root, func(e Expr) Expr { return plainTestMeter(e, meterOf(checks)) }, meterOf(checks))
	if !check() {
		return nil, checks.err
	}
	return q, nil
}

// timeNamer gives the time of the event its one name. A language with two
// names for it (KQL TimeGenerated and Timestamp) means one field by both only
// as long as they hold one value: own is the set of names that are a field of
// their own at one point of a pipeline.
type timeNamer struct {
	// order holds the names, the preferred one first.
	order []string
	names map[string]bool
	// used is the first of the names that the query uses for the time.
	used string
	// ends holds, for every table binding, the names that are a field of
	// their own in its result.
	ends   map[string]map[string]bool
	checks *finishChecks
}

// timed reports whether name stands for the time of the event where own
// holds the names that do not.
func (t *timeNamer) timed(name string, own map[string]bool) bool {
	if m := meterOf(t.checks); m != nil {
		m.visit(satAdd(len(name), 1))
	}
	return t.names[name] && !own[name]
}

// name returns the name for a place that names a field: TimeName for a name
// of the time, whose use it notes.
func (t *timeNamer) name(name string, own map[string]bool) string {
	if !t.timed(name, own) {
		return name
	}
	if t.used == "" {
		if m := meterOf(t.checks); m != nil {
			m.reserve(NativeCost{Work: len(name)})
		}
		t.used = name
	}
	return TimeName
}

func (t *timeNamer) list(names []string, own map[string]bool) []string {
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: len(names)})
	}
	out := make([]string, len(names))
	for i, name := range names {
		if t.checks != nil {
			t.checks.step()
		}
		out[i] = t.name(name, own)
	}
	return out
}

// keys names the keys of a join: each side has names of its own.
func (t *timeNamer) keys(keys []JoinKey, left, right map[string]bool) []JoinKey {
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: len(keys)})
	}
	out := make([]JoinKey, len(keys))
	for i, key := range keys {
		if t.checks != nil {
			t.checks.step()
		}
		out[i] = JoinKey{Left: t.name(key.Left, left), Right: t.name(key.Right, right)}
	}
	return out
}

// read is the change of one node: a read of the time becomes EventTime.
func (t *timeNamer) read(own map[string]bool) func(Expr) Expr {
	return func(e Expr) Expr {
		if f, ok := e.(*Field); ok && t.timed(f.Name, own) {
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Nodes: 1, Work: len(f.Name)})
			}
			return &EventTime{Span: f.Span}
		}
		return e
	}
}

// settle finishes an expression that Map has been through with read: it
// notes the names that from uses, and does the sub-queries again from the
// ones that were read, because each of them has names of its own.
func (t *timeNamer) settle(from, to Expr, own map[string]bool) {
	if t.checks != nil && !t.checks.step() {
		return
	}
	var subs []*Pipeline
	walkMeter(from, func(n Expr) {
		switch x := n.(type) {
		case *Field:
			t.name(x.Name, own)
		case *InQuery:
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			subs = append(subs, x.Sub)
		case *Scalar:
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			subs = append(subs, x.Sub)
		}
	}, meterOf(t.checks))
	if len(subs) == 0 {
		return
	}
	if t.checks != nil && !t.checks.step() {
		return
	}
	i := 0
	walkMeter(to, func(n Expr) {
		switch x := n.(type) {
		case *InQuery:
			x.Sub, _ = t.pipeline(subs[i])
			i++
		case *Scalar:
			x.Sub, _ = t.pipeline(subs[i])
			i++
		}
	}, meterOf(t.checks))
}

// expr turns the reads of the time of the event in e into EventTime.
func (t *timeNamer) expr(e Expr, own map[string]bool) Expr {
	if e == nil {
		return nil
	}
	out := mapExpr(e, t.read(own), meterOf(t.checks))
	t.settle(e, out, own)
	return out
}

// output is a field that a step names as part of its result. values is what
// the field gets there: nothing where it keeps the value it has. whole is set
// where the one value is the field's value as it is, not an aggregate of it.
type output struct {
	name   string
	values []Expr
	set    bool
	whole  bool
}

// outputs lists the fields a step names as part of its result.
func outputs(st Stage) []output {
	return outputsMeter(st, nil)
}

func outputsMeter(st Stage, meter *finishMeter) []output {
	if meter != nil {
		// Pre-admit both each output entry and its temporary value-list shape
		// before outputs' append-based collectors allocate them.
		count, slots, textBytes, nodes := outputShape(st, meter)
		meter.reserve(NativeCost{Nodes: nodes, Slots: slots, Work: satAdd(slots, count), Bytes: textBytes})
	}
	var out []output
	add := func(o output) {
		if meter != nil {
			meter.visit(1)
		}
		out = append(out, o)
	}
	switch x := st.(type) {
	case *Extend:
		for _, set := range x.Sets {
			add(output{name: set.Name, values: []Expr{set.Value}, set: true, whole: true})
		}
	case *Project:
		if x.Mode != Keep && x.Mode != Rename {
			break
		}
		for _, col := range x.Cols {
			if !col.Glob {
				add(output{name: col.Name, values: []Expr{col.From}, set: col.From != nil, whole: true})
			}
		}
	case *Aggregate:
		for _, key := range x.Keys {
			add(output{name: key.Name, values: []Expr{key.Value}, set: key.Value != nil, whole: true})
		}
		for _, agg := range x.Aggs {
			names := agg.Names
			if len(names) == 0 {
				names = []string{agg.Name}
			}
			for _, name := range names {
				add(output{name: name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
			}
		}
	case *Extract:
		for _, name := range x.Names {
			add(output{name: name, values: []Expr{x.From}, set: true})
		}
	case *Pivot:
		for _, key := range x.Keys {
			add(output{name: key.Name, values: []Expr{key.Value}, set: key.Value != nil, whole: true})
		}
		for _, agg := range x.Aggs {
			add(output{name: agg.Name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
		}
	case *MakeSeries:
		for _, key := range x.Keys {
			add(output{name: key.Name, values: []Expr{key.Value}, set: key.Value != nil, whole: true})
		}
		add(output{name: x.TimeColumn, values: []Expr{x.From, x.To, x.Step}, set: true})
		for _, agg := range x.Aggs {
			add(output{name: agg.Name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
		}
	case *TopNested:
		for _, level := range x.Levels {
			for _, name := range level.Of {
				add(output{name: name, values: nil, set: true, whole: true})
			}
			for _, agg := range level.By {
				add(output{name: agg.Name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
			}
		}
	case *Tstats:
		for _, key := range x.Keys {
			add(output{name: key.Name, values: []Expr{key.Value}, set: key.Value != nil, whole: true})
		}
		for _, agg := range x.Aggs {
			add(output{name: agg.Name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
		}
	case *Mstats:
		for _, key := range x.Keys {
			add(output{name: key.Name, values: []Expr{key.Value}, set: key.Value != nil, whole: true})
		}
		for _, agg := range x.Aggs {
			add(output{name: agg.Name, values: append(append([]Expr(nil), agg.Args...), agg.Cond), set: true})
		}
	case *TopValues:
		for _, name := range x.Fields {
			add(output{name: name, values: nil, set: true, whole: true})
		}
		for _, name := range x.By {
			add(output{name: name, values: nil, set: true, whole: true})
		}
		add(output{name: x.CountField, values: nil, set: true})
		add(output{name: x.PercentField, values: nil, set: true})
	case *Makemv:
		add(output{name: x.Field, values: nil, set: true, whole: true})
	case *Bucket:
		add(output{name: x.Field, values: nil, set: true, whole: true})
	case *Untable:
		add(output{name: x.Key, values: nil, set: true, whole: true})
		add(output{name: x.NameColumn, values: nil, set: true})
		add(output{name: x.ValueColumn, values: nil, set: true})
	case *Cluster:
		add(output{name: x.CountField, values: nil, set: true})
		add(output{name: x.LabelField, values: nil, set: true})
	case *Trendline:
		for _, term := range x.Terms {
			name := term.Name
			if name == "" {
				name = term.Kind + term.Period + "(" + term.Field + ")"
			}
			add(output{name: name, values: []Expr{&Field{Name: term.Field}}, set: true})
		}
	case *Gentimes:
		for _, name := range []string{"starttime", "starthuman", "endtime", "endhuman"} {
			add(output{name: name, values: nil, set: true})
		}
	case *Format:
		add(output{name: "search", values: nil, set: true})
	}
	return out
}

func outputShape(st Stage, meter *finishMeter) (count, slots, textBytes, nodes int) {
	add := func(n, valueSlots int) { count = satAdd(count, n); slots = satAdd(slots, satAdd(n, valueSlots)) }
	addAggs := func(aggs []Agg) {
		for _, agg := range aggs {
			if meter != nil {
				meter.visit(1)
				meter.visit(satAdd(len(agg.Name), len(agg.Names)))
			}
			n := len(agg.Names)
			tempNames := 0
			if n == 0 {
				n = 1
				tempNames = 1
			}
			add(n, satAdd(tempNames, satMul(n, satAdd(satMul(2, len(agg.Args)), 1))))
		}
	}
	switch x := st.(type) {
	case *Extend:
		add(len(x.Sets), len(x.Sets))
	case *Project:
		add(len(x.Cols), len(x.Cols))
	case *Aggregate:
		add(len(x.Keys), len(x.Keys))
		addAggs(x.Aggs)
	case *Extract:
		add(len(x.Names), len(x.Names))
	case *Pivot:
		add(len(x.Keys)+len(x.Split), len(x.Keys)+len(x.Split))
		addAggs(x.Aggs)
	case *MakeSeries:
		add(len(x.Keys), len(x.Keys))
		add(1, 3)
		addAggs(x.Aggs)
	case *TopNested:
		for _, level := range x.Levels {
			if meter != nil {
				meter.visit(1)
			}
			add(len(level.Of), len(level.Of))
			addAggs(level.By)
		}
	case *Tstats:
		add(len(x.Keys), len(x.Keys))
		addAggs(x.Aggs)
	case *Mstats:
		add(len(x.Keys), len(x.Keys))
		addAggs(x.Aggs)
	case *TopValues:
		add(len(x.Fields)+len(x.By)+2, satMul(2, len(x.Fields)+len(x.By)+2))
	case *Makemv, *Bucket:
		add(1, 1)
	case *Untable:
		add(3, 3)
	case *Cluster:
		add(2, 2)
	case *Trendline:
		add(len(x.Terms), len(x.Terms))
		nodes = len(x.Terms)
		for _, term := range x.Terms {
			if meter != nil {
				meter.visit(1)
			}
			if term.Name == "" {
				textBytes = satAdd(textBytes, satAdd(len(term.Kind)+len(term.Period)+len(term.Field), 2))
			}
		}
	case *Gentimes:
		add(4, 4)
	case *Format:
		add(1, 1)
	}
	return
}

// mentions returns the names for the time that a step of this pipeline uses:
// read in an expression of its own, or named. The time under no name counts
// as TimeName.
func (t *timeNamer) mentions(st Stage) map[string]bool {
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: 1})
	}
	out := map[string]bool{}
	note := func(name string) {
		if m := meterOf(t.checks); m != nil {
			m.visit(satAdd(len(name), 1))
		}
		if t.names[name] || name == TimeName {
			if m := meterOf(t.checks); m != nil && !out[name] {
				m.reserve(NativeCost{Slots: 1})
			}
			out[name] = true
		}
	}
	stageExprsEach(st, meterOf(t.checks), func(e Expr) {
		t.reads(e, out)
	})
	for _, o := range outputsMeter(st, meterOf(t.checks)) {
		note(o.name)
	}
	switch x := st.(type) {
	case *Project:
		for _, col := range x.Cols {
			note(col.Name)
		}
	case *Join:
		for _, key := range x.Keys {
			note(key.Left)
		}
	case *Lookup:
		for _, key := range x.Keys {
			note(key.Left)
		}
	case *Expand:
		if len(x.Fields) > 0 {
			for _, name := range x.Fields {
				note(name)
			}
		} else {
			note(x.Field)
		}
	case *Sequence:
		for _, name := range x.By {
			note(name)
		}
		for _, step := range x.Steps {
			for _, name := range step.By {
				note(name)
			}
		}
	case *MapSearch:
		for _, name := range x.Fields {
			note(name)
		}
	case *AnomalyDetection:
		for _, name := range x.Fields {
			note(name)
		}
		for _, name := range x.By {
			note(name)
		}
	case *Transpose:
		note(x.HeaderField)
	case *TopValues:
		for _, name := range x.Fields {
			note(name)
		}
		for _, name := range x.By {
			note(name)
		}
	case *Makemv:
		note(x.Field)
	case *Bucket:
		note(x.Field)
	case *Untable:
		note(x.Key)
	case *Cluster:
		note(x.Field)
	case *Trendline:
		for _, term := range x.Terms {
			note(term.Field)
		}
	case *Foreach:
		for _, name := range x.Fields {
			note(name)
		}
	case *Predict:
		for _, name := range x.Fields {
			note(name)
		}
	case *Kmeans:
		for _, name := range x.Fields {
			note(name)
		}
	case *Xyseries:
		note(x.XField)
		note(x.YNameField)
		for _, name := range x.YDataFields {
			note(name)
		}
	}
	return out
}

// reads adds the names for the time that e reads to into.
func (t *timeNamer) reads(e Expr, into map[string]bool) {
	walkMeter(e, func(n Expr) {
		switch x := n.(type) {
		case *Field:
			if m := meterOf(t.checks); m != nil {
				m.visit(satAdd(len(x.Name), 1))
			}
			if t.names[x.Name] || x.Name == TimeName {
				if m := meterOf(t.checks); m != nil && !into[x.Name] {
					m.reserve(NativeCost{Slots: 1})
				}
				into[x.Name] = true
			}
		case *EventTime:
			if m := meterOf(t.checks); m != nil && !into[TimeName] {
				m.reserve(NativeCost{Slots: 1})
			}
			into[TimeName] = true
		}
	}, meterOf(t.checks))
}

// other reports whether in holds a name for the time that is not name.
func (t *timeNamer) other(name string, in, own map[string]bool) bool {
	for m := range in {
		if meter := meterOf(t.checks); meter != nil {
			meter.visit(satAdd(satAdd(len(m), len(name)), 1))
		}
		if m != name && (m == TimeName || t.timed(m, own)) {
			return true
		}
	}
	return false
}

// isTime reports whether a value is the time of the event as it is.
func (t *timeNamer) isTime(e Expr, own map[string]bool) bool {
	switch x := e.(type) {
	case *EventTime:
		return true
	case *Field:
		return x.Name == TimeName || t.timed(x.Name, own)
	}
	return false
}

// takes returns the names for the time that are a field of their own from a
// step on, among the fields the step names as its result (outs). later holds
// the names the rest of the pipeline uses.
//
// Two names are one field as long as they hold one value. A name that is
// given a value of the other, or a value while the other is still used
// afterwards, holds another one; and of two names that one step keeps side by
// side only the preferred one can be the time. A name that is given the
// other name itself still holds the time.
func (t *timeNamer) takes(outs []output, own, later map[string]bool) map[string]bool {
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: 3})
	}
	takes := map[string]bool{}
	if len(t.order) < 2 {
		return takes
	}
	// A name that this step names holds what the step gives it from here on:
	// a later use of it says nothing about the time before the step.
	after := map[string]bool{}
	merge(after, later, meterOf(t.checks))
	for _, o := range outs {
		if t.checks != nil {
			t.checks.step()
		}
		if m := meterOf(t.checks); m != nil {
			m.visit(satAdd(len(o.name), 1))
		}
		delete(after, o.name)
	}
	var kept []string
	for _, o := range outs {
		if t.checks != nil {
			t.checks.step()
		}
		if !t.timed(o.name, own) {
			if o.name == TimeName {
				if m := meterOf(t.checks); m != nil {
					m.reserve(NativeCost{Slots: 1})
					m.visit(1)
				}
				kept = append(kept, TimeName)
			}
			continue
		}
		if o.set && !(o.whole && t.isTime(o.values[0], own)) {
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Slots: 1})
			}
			read := map[string]bool{}
			for _, value := range o.values {
				if t.checks != nil {
					t.checks.step()
				}
				if value != nil {
					t.reads(value, read)
				}
			}
			if t.other(o.name, read, own) || t.other(o.name, after, own) {
				if m := meterOf(t.checks); m != nil && !takes[o.name] {
					m.reserve(NativeCost{Slots: 1})
				}
				takes[o.name] = true
				continue
			}
		}
		if m := meterOf(t.checks); m != nil {
			m.reserve(NativeCost{Slots: 1})
		}
		kept = append(kept, o.name)
	}
	first := ""
	contains := func(name string) bool {
		for _, have := range kept {
			if m := meterOf(t.checks); m != nil {
				m.visit(satAdd(satAdd(len(have), len(name)), 1))
			}
			if have == name {
				return true
			}
		}
		return false
	}
	if t.checks != nil {
		t.checks.step()
	}
	if contains(TimeName) {
		first = TimeName
	}
	matched := first == TimeName
	for _, name := range t.order {
		if matched {
			break
		}
		if t.checks != nil {
			t.checks.step()
		}
		if contains(name) {
			first = name
			matched = true
			break
		}
	}
	for _, name := range kept {
		if t.checks != nil {
			t.checks.step()
		}
		if name != first {
			if m := meterOf(t.checks); m != nil && !takes[name] {
				m.reserve(NativeCost{Slots: 1})
			}
			takes[name] = true
		}
	}
	return takes
}

// brings makes the fields of their own that the other side of a join ends
// with (ends) fields of their own on this side, unless this side has used
// the name (seen): then the name is this side's.
func (t *timeNamer) brings(own, ends, seen map[string]bool) {
	for name := range ends {
		if m := meterOf(t.checks); m != nil {
			m.visit(satAdd(len(name), 1))
			if !own[name] && !seen[name] {
				m.reserve(NativeCost{Slots: 1})
			}
		}
		if !seen[name] {
			own[name] = true
		}
	}
}

func merge(into, from map[string]bool, meters ...*finishMeter) {
	var m *finishMeter
	if len(meters) != 0 {
		m = meters[0]
	}
	for name := range from {
		if m != nil {
			m.visit(satAdd(len(name), 1))
			if !into[name] {
				m.reserve(NativeCost{Slots: 1})
			}
		}
		into[name] = true
	}
}

// pipeline returns p with the time of the event under its one name, and the
// names that are a field of their own in its result. Every pipeline inside
// it has names of its own.
func (t *timeNamer) pipeline(p *Pipeline) (*Pipeline, map[string]bool) {
	if p == nil {
		return nil, map[string]bool{}
	}
	if m := meterOf(t.checks); m != nil {
		done := m.enter()
		defer done()
		m.reserve(NativeCost{Slots: 2})
	}
	own := map[string]bool{}
	// MapPipeline copies the source; its sub-queries are done again below.
	if t.checks != nil && !t.checks.step() {
		return p, own
	}
	source := *p
	source.Stages = nil
	c := *mapPipelineMeter(&source, t.read(nil), meterOf(t.checks))
	if t.checks != nil && !t.checks.step() {
		return p, own
	}
	if p.Source != nil {
		for i, arg := range p.Source.Args {
			if t.checks != nil && !t.checks.step() {
				return p, own
			}
			t.settle(arg, c.Source.Args[i], nil)
		}
		for i, row := range p.Source.Rows {
			for j, cell := range row {
				if t.checks != nil && !t.checks.step() {
					return p, own
				}
				t.settle(cell, c.Source.Rows[i][j], nil)
			}
		}
		for i, sub := range p.Source.Sub {
			if t.checks != nil && !t.checks.step() {
				return p, own
			}
			var ends map[string]bool
			c.Source.Sub[i], ends = t.pipeline(sub)
			merge(own, ends, meterOf(t.checks))
		}
		if p.Source.Kind == SourceLet && len(p.Source.Names) > 0 {
			merge(own, t.ends[p.Source.Names[0]], meterOf(t.checks))
		}
	}
	// later[i] holds the names that step i and the steps after it use.
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: len(p.Stages) + 1})
	}
	later := make([]map[string]bool, len(p.Stages)+1)
	later[len(p.Stages)] = map[string]bool{}
	for i := len(p.Stages) - 1; i >= 0; i-- {
		if t.checks != nil && !t.checks.step() {
			return p, own
		}
		later[i] = t.mentions(p.Stages[i])
		merge(later[i], later[i+1], meterOf(t.checks))
	}
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: len(p.Stages)})
	}
	if m := meterOf(t.checks); m != nil {
		m.reserve(NativeCost{Slots: 1})
	}
	seen := map[string]bool{}
	c.Stages = make([]Stage, len(p.Stages))
	for i, st := range p.Stages {
		if t.checks != nil && !t.checks.step() {
			return p, own
		}
		c.Stages[i] = t.stage(st, own, seen, later[i+1])
		merge(seen, t.mentions(st), meterOf(t.checks))
	}
	return &c, own
}

// stage returns one step with the time under its one name, and changes own
// to what holds after the step. seen holds the names that the steps before
// it use, later the names that the steps after it use.
func (t *timeNamer) stage(st Stage, own, seen, later map[string]bool) Stage {
	if x, ok := st.(*Extend); ok && x.Sequential && len(x.Sets) > 1 {
		// Each assignment sees the ones to its left: one step each.
		c := *x
		if m := meterOf(t.checks); m != nil {
			m.reserve(NativeCost{Slots: len(x.Sets)})
		}
		c.Sets = make([]Assign, len(x.Sets))
		for i, set := range x.Sets {
			if t.checks != nil && !t.checks.step() {
				return &c
			}
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Nodes: 1})
			}
			rest := t.mentions(&Extend{Sets: x.Sets[i+1:]})
			merge(rest, later, meterOf(t.checks))
			if m := meterOf(t.checks); m != nil {
				m.reserve(NativeCost{Nodes: 1, Slots: 1})
			}
			c.Sets[i] = t.stage(&Extend{Sets: []Assign{set}}, own, seen, rest).(*Extend).Sets[0]
		}
		return &c
	}
	takes := t.takes(outputsMeter(st, meterOf(t.checks)), own, later)
	name := func(name string) string { return t.stageName(name, takes, own) }
	// The step reads the fields as they are before it.
	out := mapStageMeter(st, t.read(own), meterOf(t.checks))
	from := stageExprsMeter(st, meterOf(t.checks))
	to := stageExprsMeter(out, meterOf(t.checks))
	for i := range from {
		t.settle(from[i], to[i], own)
	}
	switch x := out.(type) {
	case *Extend:
		for i := range x.Sets {
			x.Sets[i].Name = name(x.Sets[i].Name)
		}
	case *Project:
		for i, col := range x.Cols {
			if col.Glob {
				continue
			}
			x.Cols[i].Name = name(col.Name)
			switch at, isTime := col.From.(*EventTime); {
			case x.Mode == Rename && isTime:
				// The source of a rename stays a field: it is a name, too.
				if m := meterOf(t.checks); m != nil {
					m.reserve(NativeCost{Nodes: 1})
				}
				x.Cols[i].From = &Field{Span: at.Span, Name: TimeName}
			case x.Mode == Keep && col.From == nil && takes[col.Name]:
				// Kept beside the time under a name of its own.
				if m := meterOf(t.checks); m != nil {
					m.reserve(NativeCost{Nodes: 1})
				}
				x.Cols[i].From = &EventTime{Span: col.Span}
			}
		}
	case *Aggregate:
		for i, key := range x.Keys {
			x.Keys[i].Name = name(key.Name)
			if key.Value == nil && takes[key.Name] {
				if m := meterOf(t.checks); m != nil {
					m.reserve(NativeCost{Nodes: 1})
				}
				x.Keys[i].Value = &EventTime{Span: key.Span}
			}
		}
		for i := range x.Aggs {
			x.Aggs[i].Name = name(x.Aggs[i].Name)
			for j := range x.Aggs[i].Names {
				x.Aggs[i].Names[j] = name(x.Aggs[i].Names[j])
			}
		}
	case *Join:
		var ends map[string]bool
		x.Right, ends = t.pipeline(st.(*Join).Right)
		x.Keys = t.keys(x.Keys, own, ends)
		t.markSeen(st.(*Join).Keys, seen)
		t.brings(own, ends, seen)
	case *Union:
		for i, branch := range st.(*Union).Branches {
			var ends map[string]bool
			x.Branches[i], ends = t.pipeline(branch)
			merge(own, ends, meterOf(t.checks))
		}
	case *Lookup:
		var ends map[string]bool
		x.Right, ends = t.pipeline(st.(*Lookup).Right)
		x.Keys = t.keys(x.Keys, own, ends)
		for i, col := range x.Out {
			if !col.Glob {
				x.Out[i].Name = t.name(col.Name, ends)
			}
		}
		t.markSeen(st.(*Lookup).Keys, seen)
		t.brings(own, ends, seen)
	case *Extract:
		if m := meterOf(t.checks); m != nil {
			m.reserve(NativeCost{Slots: len(x.Names)})
		}
		names := make([]string, len(x.Names))
		for i, n := range x.Names {
			names[i] = name(n)
		}
		x.Names = names
	case *Expand:
		if len(x.Fields) > 0 {
			for i := range x.Fields {
				x.Fields[i] = name(x.Fields[i])
			}
		} else {
			x.Field = name(x.Field)
		}
	case *Sequence:
		x.By = t.list(x.By, own)
		for i := range x.Steps {
			x.Steps[i].By = t.list(x.Steps[i].By, own)
		}
	case *Pivot:
		for i := range x.Keys {
			x.Keys[i].Name = name(x.Keys[i].Name)
		}
		for i := range x.Split {
			x.Split[i].Name = name(x.Split[i].Name)
		}
		for i := range x.Aggs {
			x.Aggs[i].Name = name(x.Aggs[i].Name)
		}
	case *Transaction:
		x.By = t.list(x.By, own)
	case *BagUnpack:
		x.Column = name(x.Column)
	case *MakeSeries:
		for i := range x.Keys {
			x.Keys[i].Name = name(x.Keys[i].Name)
		}
		x.TimeColumn = name(x.TimeColumn)
		for i := range x.Aggs {
			x.Aggs[i].Name = name(x.Aggs[i].Name)
		}
	case *MvApply:
		if x.Name != "" {
			x.Name = name(x.Name)
		}
	case *TopNested:
		for i := range x.Levels {
			for j := range x.Levels[i].Of {
				x.Levels[i].Of[j] = name(x.Levels[i].Of[j])
			}
			for j := range x.Levels[i].By {
				x.Levels[i].By[j].Name = name(x.Levels[i].By[j].Name)
			}
		}
	case *Tstats:
		for i := range x.Keys {
			x.Keys[i].Name = name(x.Keys[i].Name)
		}
		for i := range x.Aggs {
			x.Aggs[i].Name = name(x.Aggs[i].Name)
		}
	case *Mstats:
		for i := range x.Keys {
			x.Keys[i].Name = name(x.Keys[i].Name)
		}
		for i := range x.Aggs {
			x.Aggs[i].Name = name(x.Aggs[i].Name)
		}
	case *TopValues:
		for i := range x.Fields {
			x.Fields[i] = name(x.Fields[i])
		}
		for i := range x.By {
			x.By[i] = name(x.By[i])
		}
		x.CountField = name(x.CountField)
		x.PercentField = name(x.PercentField)
	case *Makemv:
		x.Field = name(x.Field)
	case *Bucket:
		x.Field = name(x.Field)
	case *Untable:
		x.Key = name(x.Key)
	case *Cluster:
		x.Field = name(x.Field)
	case *Trendline:
		for i := range x.Terms {
			x.Terms[i].Field = name(x.Terms[i].Field)
			if x.Terms[i].Name != "" {
				x.Terms[i].Name = name(x.Terms[i].Name)
			}
		}
	case *Foreach:
		for i := range x.Fields {
			x.Fields[i] = name(x.Fields[i])
		}
	case *Predict:
		for i := range x.Fields {
			x.Fields[i] = name(x.Fields[i])
		}
	case *Kmeans:
		for i := range x.Fields {
			x.Fields[i] = name(x.Fields[i])
		}
	case *Xyseries:
		x.XField = name(x.XField)
		x.YNameField = name(x.YNameField)
		for i := range x.YDataFields {
			x.YDataFields[i] = name(x.YDataFields[i])
		}
	}
	merge(own, takes, meterOf(t.checks))
	return out
}

func mapBoolHasMeter(m *finishMeter, values map[string]bool, name string) bool {
	if m != nil {
		m.visit(satAdd(len(name), 1))
	}
	return values[name]
}

func (t *timeNamer) stageName(name string, takes, own map[string]bool) string {
	if mapBoolHasMeter(meterOf(t.checks), takes, name) {
		return name
	}
	return t.name(name, own)
}

func (t *timeNamer) markSeen(keys []JoinKey, seen map[string]bool) {
	m := meterOf(t.checks)
	for _, key := range keys {
		if m != nil {
			// Charge the lookup hash/comparison before map access.
			m.visit(satAdd(len(key.Left), 1))
		}
		value, present := seen[key.Left]
		if value {
			continue
		}
		if m != nil {
			// A false existing value still needs a separately charged write.
			m.reserve(NativeCost{Work: satAdd(len(key.Left), 1)})
			if !present {
				m.reserve(NativeCost{Slots: 1})
			}
		}
		seen[key.Left] = true
	}
}

// normalize applies the stage rules of Finish to p and to every pipeline
// inside it.
func normalize(p *Pipeline) {
	_ = normalizeNative(p, nil)
}

func normalizeNative(p *Pipeline, checks *finishChecks) error {
	check := func() bool { return checks == nil || checks.step() }
	if p == nil {
		return nil
	}
	if meter := meterOf(checks); meter != nil {
		done := meter.enter()
		defer done()
	}
	if !check() {
		return checks.err
	}
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			if checks != nil {
				checks.step()
			}
			if err := normalizeNative(sub, checks); err != nil {
				return err
			}
		}
	}
	for _, st := range p.Stages {
		if !check() {
			return checks.err
		}
		var nestedErr error
		subPipelinesEach(st, meterOf(checks), func(sub *Pipeline) {
			if checks != nil {
				checks.step()
			}
			if nestedErr == nil {
				nestedErr = normalizeNative(sub, checks)
			}
		})
		if nestedErr != nil {
			return nestedErr
		}
	}
	var stages []Stage
	if checks == nil {
		stages = fuseKeys(p.Stages)
	} else {
		var err error
		stages, err = fuseKeysNative(p.Stages, checks)
		if err != nil {
			return err
		}
	}
	p.Stages = stages
	for i, st := range p.Stages {
		if !check() {
			return checks.err
		}
		switch x := st.(type) {
		case *Extend:
			if len(x.Sets) < 2 {
				x.Sequential = false
			}
		case *Aggregate:
			if x.KeepMissing && keysPresentMeter(p.Stages, i, meterOf(checks)) {
				x.KeepMissing = false
			}
		}
	}
	return nil
}

func fuseKeysNative(stages []Stage, checks *finishChecks) ([]Stage, error) {
	for {
		if !checks.step() {
			return nil, checks.err
		}
		out := fuseOnceMeter(stages, meterOf(checks))
		if !checks.step() {
			return nil, checks.err
		}
		if len(out) == len(stages) {
			return out, nil
		}
		stages = out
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
	return fuseOnceMeter(stages, nil)
}

func fuseOnceMeter(stages []Stage, meter *finishMeter) []Stage {
	if meter != nil {
		meter.reserve(NativeCost{Slots: len(stages)})
	}
	sameStep := func(a, b Stage) bool { return !a.Pos().Empty() && a.Pos() == b.Pos() }
	var out []Stage
	for i := 0; i < len(stages); i++ {
		if meter != nil {
			meter.visit(1)
		}
		set, ok := stages[i].(*Extend)
		// The step must start with the assignment: stages before it in the
		// same step belong to something larger.
		if ok && len(set.Sets) == 1 && i+1 < len(stages) && !(i > 0 && sameStep(stages[i-1], set)) {
			if agg, ok := stages[i+1].(*Aggregate); ok && fusableMeter(set.Sets[0], agg, meter) {
				for k := range agg.Keys {
					if meter != nil {
						meter.visit(1)
						meter.reserve(NativeCost{Slots: 1, Work: satAdd(len(agg.Keys[k].Name), len(set.Sets[0].Name))})
					}
					if agg.Keys[k].Name == set.Sets[0].Name {
						agg.Keys[k].Value = set.Sets[0].Value
					}
				}
				if !sameStep(set, agg) {
					// The aggregation's step now covers both; every stage of
					// that step moves with it.
					old, span := agg.Span, cover(set.Span, agg.Span)
					for j := i + 1; j < len(stages) && (j == i+1 || (!old.Empty() && stages[j].Pos() == old)); j++ {
						if meter != nil {
							meter.visit(1)
						}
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
	return fusableMeter(set, agg, nil)
}

func fusableMeter(set Assign, agg *Aggregate, meter *finishMeter) bool {
	if agg.Scope != PerGroup || set.Value == nil {
		return false
	}
	// The ordinary command needs its original stage and pipeline context for
	// the whole-step String-fillnull proof, in Finish and Canon alike.
	if namedFillnullCandidate(set.Value) {
		return false
	}
	reads := func(e Expr) bool {
		found := false
		walkMeter(e, func(n Expr) {
			if meter != nil {
				meter.visit(1)
			}
			switch x := n.(type) {
			case *Field:
				if !found {
					if meter != nil {
						meter.visit(satAdd(satAdd(len(x.Name), len(set.Name)), 1))
					}
					found = x.Name == set.Name
				}
			case *EventTime:
				if !found {
					if meter != nil {
						meter.visit(satAdd(satAdd(len(TimeName), len(set.Name)), 1))
					}
					found = set.Name == TimeName
				}
			case *InQuery, *Scalar, *OpaqueExpr:
				// Text or a sub-query may read it without showing it.
				found = true
			}
		}, meter)
		return found
	}
	keyed := false
	for _, key := range agg.Keys {
		if meter != nil {
			meter.visit(1)
			meter.reserve(NativeCost{Work: satAdd(len(key.Name), len(set.Name))})
		}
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
		if meter != nil {
			meter.visit(1)
			meter.reserve(NativeCost{Work: satAdd(len(a.Name), len(set.Name))})
		}
		if a.Name == set.Name || (a.Cond != nil && reads(a.Cond)) {
			return false
		}
		for _, arg := range a.Args {
			if meter != nil {
				meter.visit(1)
			}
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
	case *Unsorted:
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
	case *Pivot:
		x.Span = span
	case *Totals:
		x.Span = span
	case *Transaction:
		x.Span = span
	case *BagUnpack:
		x.Span = span
	case *MakeSeries:
		x.Span = span
	case *MvApply:
		x.Span = span
	case *TopNested:
		x.Span = span
	case *MapSearch:
		x.Span = span
	case *AnomalyDetection:
		x.Span = span
	case *Transpose:
		x.Span = span
	case *FillNull:
		x.Span = span
	case *Tstats:
		x.Span = span
	case *TopValues:
		x.Span = span
	case *Makemv:
		x.Span = span
	case *Bucket:
		x.Span = span
	case *Untable:
		x.Span = span
	case *Cluster:
		x.Span = span
	case *Trendline:
		x.Span = span
	case *Mstats:
		x.Span = span
	case *Foreach:
		x.Span = span
	case *Gentimes:
		x.Span = span
	case *Predict:
		x.Span = span
	case *Kmeans:
		x.Span = span
	case *Xyseries:
		x.Span = span
	case *OutputLookup:
		x.Span = span
	case *OutputCSV:
		x.Span = span
	case *Format:
		x.Span = span
	case *Opaque:
		x.Span = span
	}
}
