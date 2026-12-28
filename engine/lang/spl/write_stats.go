package spl

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

var aggregateNames = map[string]string{
	plan.AggCount: "count", plan.AggDCount: "dc", plan.AggSum: "sum", plan.AggAvg: "avg", plan.AggMin: "min",
	plan.AggMax: "max", plan.AggValues: "values", plan.AggList: "list", plan.AggFirst: "first", plan.AggLast: "last",
	plan.AggAny: "first", plan.AggEarliest: "earliest", plan.AggLatest: "latest", plan.AggMedian: "median",
	plan.AggMode: "mode", plan.AggStdev: "stdev", plan.AggVariance: "var", plan.AggRange: "range",
}

var percentText = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// aggregate writes one aggregation with its name.
func (p *printer) aggregate(a plan.Agg) (string, *emit.Cannot) {
	name := aggregateNames[a.Fn]
	args := a.Args
	// The accuracy of dcount only sets how the source estimates.
	if a.Fn == "" && p.lang == plan.KQL && strings.EqualFold(a.Native, "dcount") && len(args) == 2 {
		if _, ok := intValue(args[1]); ok {
			a.Fn, name, args = plan.AggDCount, aggregateNames[plan.AggDCount], args[:1]
		}
	}
	switch {
	case a.Fn == "":
		if p.foreign() {
			return "", emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
		}
		name = a.Native
	case a.Fn == plan.AggPercentile:
		if len(args) != 2 {
			return "", emit.No(plan.NotMapped, "percentile")
		}
		l, ok := args[1].(*plan.Lit)
		if !ok || !percentText.MatchString(l.Text) {
			return "", emit.No(plan.NotMapped, "percentile")
		}
		name, args = "perc"+l.Text, args[:1]
	case name == "":
		return "", emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
	}
	if len(args) == 1 {
		if _, star := args[0].(*plan.Star); star && a.Fn == plan.AggCount {
			args = nil
		}
	}
	if len(args) > 1 {
		return "", emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
	}
	argument := ""
	switch {
	case a.Cond != nil && a.Fn == plan.AggCount && len(args) == 0 && isTest(a.Cond):
		cond, no := p.condition(a.Cond)
		if no != nil {
			return "", no
		}
		argument = "eval(" + cond + ")"
	case a.Cond != nil:
		var value plan.Expr = &plan.Lit{Kind: plan.Int, Text: "1"}
		if len(args) == 1 {
			value = args[0]
		}
		v, no := p.value(call(plan.FnIf, "if", a.Span, a.Cond, value, &plan.Lit{Kind: plan.Null}))
		if no != nil {
			return "", no
		}
		argument = "eval(" + v.text + ")"
	case len(args) == 1:
		switch x := args[0].(type) {
		case *plan.Field:
			if strings.Contains(x.Name, "*") {
				return "", emit.No(plan.NotMapped, "stats-wildcard")
			}
			argument = column(x.Name)
		case *plan.EventTime:
			argument = timeField
		case *plan.Star:
			argument = "*"
		default:
			v, no := p.value(x)
			if no != nil {
				return "", no
			}
			argument = "eval(" + v.text + ")"
		}
	}
	text := name
	if argument != "" || a.Fn == "" && a.Native != "sparkline" {
		text += "(" + argument + ")"
	} else if a.Fn != plan.AggCount && a.Fn != "" {
		return "", emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
	}
	if a.Name != text {
		if a.Name == "" || a.Name != "*" && strings.Contains(a.Name, "*") {
			return "", emit.No(plan.NotMapped, "aggregate-name")
		}
		text += " AS " + column(a.Name)
	}
	if a.Fn == plan.AggDCount && p.lang == plan.KQL && strings.HasPrefix(strings.ToLower(a.Native), "dcount") {
		p.note(a.Span, "approximate-distinct", "The source estimates the distinct count; dc counts it.")
	}
	if a.Fn == plan.AggList && p.foreign() && a.Max == "" {
		p.note(a.Span, "result-limit", "list keeps at most 100 values.")
	}
	return text, nil
}

// isTest reports whether count(eval(e)) is read as counting the rows that
// pass e, rather than the values of e.
func isTest(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.In:
		return true
	case *plan.Match:
		return true
	case *plan.IsNull, *plan.IsEmpty:
		return true
	case *plan.Call:
		return x.Native == "searchmatch"
	}
	return false
}

// aggregates writes the aggregations and the steps that must follow them.
func (p *printer) aggregates(a *plan.Aggregate) (string, []string, *emit.Cannot) {
	var parts, after []string
	lastCountCopy := false
	written := map[string]string{}
	for _, agg := range a.Aggs {
		text, no := p.aggregate(agg)
		if no != nil {
			return "", nil, no
		}
		// One function can be asked for under one name only.
		if at := strings.LastIndex(text, " AS "); at >= 0 && agg.Max == "" && a.Scope == plan.PerGroup {
			if name := written[text[:at]]; name != "" {
				assignment := reference(agg.Name) + "=" + reference(name)
				countCopy := agg.Fn == plan.AggCount && len(agg.Args) == 0 && agg.Cond == nil
				if countCopy && lastCountCopy {
					after[len(after)-1] += ", " + assignment
				} else {
					after = append(after, "eval "+assignment)
				}
				lastCountCopy = countCopy
				continue
			}
			written[text[:at]] = agg.Name
		}
		parts = append(parts, text)
		if agg.Max != "" {
			max, err := strconv.Atoi(agg.Max)
			if err != nil || max < 1 || a.Scope != plan.PerGroup {
				return "", nil, emit.No(plan.NotMapped, "aggregate-limit")
			}
			after = append(after, "eval "+reference(agg.Name)+"=mvindex("+reference(agg.Name)+", 0, "+itoa(max-1)+")")
			lastCountCopy = false
		}
	}
	return strings.Join(parts, ", "), after, nil
}

var aggregateCommands = map[plan.AggScope]string{plan.PerGroup: "stats", plan.PerRow: "eventstats", plan.Running: "streamstats"}

func (p *printer) aggregation(a *plan.Aggregate) (string, *emit.Cannot) {
	if keys, ok := oneRow(a); ok {
		p.note(a.Span, "row-order", "Which row of a group is kept depends on the order of the results.")
		return p.dedup(&plan.Dedup{Span: a.Span, Keys: keys, KeepMissing: a.KeepMissing})
	}
	if at, ok := picking(a); ok {
		return p.pickRow(a, at)
	}
	command := aggregateCommands[a.Scope]
	if command == "" || len(a.Aggs) == 0 && (len(a.Keys) == 0 || a.Scope != plan.PerGroup) {
		return "", emit.No(plan.NotMapped, "aggregate")
	}
	a, copies, no := p.keptValues(a)
	if no != nil {
		return "", no
	}
	aggs, after, no := p.aggregates(a)
	if no != nil {
		return "", no
	}
	var cut, keys, fill []string
	// A copy of the event time comes just before the time is cut: a reading
	// takes the two together.
	var before, times []string
	for _, step := range copies {
		if strings.HasSuffix(step, "="+timeField) {
			times = append(times, step)
		} else {
			before = append(before, step)
		}
	}
	for _, k := range a.Keys {
		if strings.Contains(k.Name, "*") {
			return "", emit.No(plan.NotMapped, "stats-wildcard")
		}
		item := column(k.Name)
		bucket, inline := bucketOf(k)
		// A span in the BY clause, which the pinned SPL parser rejects, is
		// only needed when an aggregate reads the time before it is cut.
		inline = inline && !p.foreign() && reads(a, k.Name) && !p.copiesTime()
		if inline {
			item += " span=" + bucket
		}
		keys = append(keys, item)
		present := k.Value == nil && p.present(k.Name)
		if !inline && k.Value != nil && !sameField(k.Value, k.Name) {
			step, no := p.key(a, k)
			if no != nil {
				return "", no
			}
			// Cutting the event time comes last: a reading folds it into the
			// grouping, after the fillnull below.
			if k.Name == plan.TimeName {
				cut = append(cut, step)
			} else {
				before = append(before, step)
			}
		}
		if a.KeepMissing && !present && !p.keysPresent() {
			if k.Name == plan.TimeName {
				// A time cannot be filled with text.
				p.note(a.Span, plan.NoteMissingValues, "The rows without a time are left out.")
			} else {
				fill = append(fill, column(k.Name))
			}
		}
	}
	// A field named twice is one field of the result.
	keys, fill = once(keys), once(fill)
	if len(fill) > 0 {
		before = append(before, `fillnull value="" `+strings.Join(fill, " "))
	}
	before = append(append(before, times...), cut...)
	if aggs == "" {
		// Only the distinct keys remain.
		aggs, after = "count", append(after, "fields - count")
	}
	text := command + windowOptions(a) + " " + aggs
	if len(keys) > 0 {
		text += " BY " + strings.Join(keys, " ")
	}
	return strings.Join(append(append(before, text), after...), p.br()), nil
}

// keptValues gives the aggregation reading a copy of a field its grouping
// overwrites, and the steps that make the copies. SPL computes a grouping
// field into the field itself, so an aggregate that reads it would otherwise
// see the group's value.
func (p *printer) keptValues(a *plan.Aggregate) (*plan.Aggregate, []string, *emit.Cannot) {
	if a.Scope != plan.PerGroup {
		return a, nil, nil
	}
	var steps []string
	out := a
	for _, k := range a.Keys {
		if k.Value == nil || sameField(k.Value, k.Name) || !reads(out, k.Name) {
			continue
		}
		if _, inline := bucketOf(k); inline && !p.foreign() && !p.copiesTime() {
			continue
		}
		spelled := spelledName(k.Name)
		kept := p.unused("source_" + strings.TrimLeft(spelled, "_"))
		isKey := func(e plan.Expr) bool { return sameField(e, k.Name) }
		copied := *out
		copied.Aggs = append([]plan.Agg(nil), out.Aggs...)
		for i, agg := range copied.Aggs {
			replace := func(e plan.Expr) plan.Expr {
				if isKey(e) {
					return &plan.Field{Span: k.Span, Name: kept}
				}
				return e
			}
			args := make([]plan.Expr, len(agg.Args))
			for j, arg := range agg.Args {
				args[j] = plan.Map(arg, replace)
			}
			copied.Aggs[i].Args = args
			copied.Aggs[i].Cond = plan.Map(agg.Cond, replace)
		}
		out = &copied
		steps = append(steps, "eval "+reference(kept)+"="+reference(k.Name))
	}
	return out, steps, nil
}

// unused gives a field name the query does not mention. The plan is asked, not
// the text: a helper column that reading the query has taken away is free again.
func (p *printer) unused(name string) string { return unused(p.w.Query(), name) }

func unused(q *plan.Query, name string) string {
	text := plan.Dump(q)
	free := name
	for n := 2; strings.Contains(text, free); n++ {
		free = name + "_" + strconv.Itoa(n)
	}
	return free
}

// bucketOf reports a grouping field that is _time cut into spans, which the
// BY clause says itself.
func bucketOf(k plan.Key) (string, bool) {
	c, ok := k.Value.(*plan.Call)
	if !ok || k.Name != plan.TimeName || c.Fn != plan.FnBin || len(c.Args) != 2 || !sameField(c.Args[0], k.Name) {
		return "", false
	}
	return spanOf(c.Args[1])
}

// key writes the step that computes a grouping field before the aggregation.
// It must not change a field the aggregation still reads.
func (p *printer) key(a *plan.Aggregate, k plan.Key) (string, *emit.Cannot) {
	var from plan.Expr = k.Value
	bucket, _ := k.Value.(*plan.Call)
	if bucket != nil && bucket.Fn == plan.FnBin && len(bucket.Args) == 2 {
		from = bucket.Args[0]
	}
	if reads(a, k.Name) || a.Scope != plan.PerGroup && sameField(from, k.Name) {
		return "", emit.No(plan.NotMapped, "group-key")
	}
	return p.extend(&plan.Extend{Span: k.Span, Sets: []plan.Assign{{Span: k.Span, Name: k.Name, Value: k.Value}}})
}

// oneRow reports an aggregation that keeps any whole row of each group, and
// the fields that name the group.
func oneRow(a *plan.Aggregate) ([]plan.Expr, bool) {
	if a.Scope != plan.PerGroup || len(a.Aggs) != 1 || a.Aggs[0].Fn != plan.AggAny && !anyRow(a.Aggs[0]) || len(a.Aggs[0].Args) != 1 || a.Aggs[0].Cond != nil || len(a.Keys) == 0 {
		return nil, false
	}
	if _, all := a.Aggs[0].Args[0].(*plan.Star); !all {
		return nil, false
	}
	var keys []plan.Expr
	for _, k := range a.Keys {
		if k.Value != nil && !sameField(k.Value, k.Name) || strings.Contains(k.Name, "*") {
			return nil, false
		}
		keys = append(keys, &plan.Field{Span: k.Span, Name: k.Name})
	}
	return keys, true
}

// anyRow reports KQL's names for any row of a group.
func anyRow(a plan.Agg) bool {
	return a.Fn == "" && (strings.EqualFold(a.Native, "any") || strings.EqualFold(a.Native, "take_any"))
}

// picking finds the one aggregate that keeps a whole row.
func picking(a *plan.Aggregate) (int, bool) {
	at, found := 0, 0
	for i, agg := range a.Aggs {
		if agg.Fn == plan.AggArgMax || agg.Fn == plan.AggArgMin {
			at = i
			found++
		}
	}
	return at, found == 1
}

// pickRow writes the aggregation that keeps, per group, the row where a value
// is largest or smallest. What else it computes over the group is added to
// every row first.
func (p *printer) pickRow(a *plan.Aggregate, at int) (string, *emit.Cannot) {
	if text, no, handled := p.mixedRows(a, at); handled {
		return text, no
	}
	return p.selectedRow(a, at, false)
}

func (p *printer) selectedRow(a *plan.Aggregate, at int, forceSort bool, zeros ...string) (string, *emit.Cannot) {
	agg := a.Aggs[at]
	no := emit.No(plan.NotMapped, "fn:"+strings.ToLower(agg.Native))
	if a.Scope != plan.PerGroup || len(agg.Args) < 2 || agg.Cond != nil {
		return "", no
	}
	by, ok := fieldName(agg.Args[0])
	var projection *plan.Project
	if len(agg.Names) > 0 {
		var named bool
		projection, named = plan.RowProjection(agg, a.Keys)
		// eventstats could replace an operand of the returned expressions.
		if !named || len(a.Aggs) != 1 {
			return "", no
		}
	}
	// The column of the compared value keeps its name; the event time gets
	// the name the source calls it.
	_, eventTime := agg.Args[0].(*plan.EventTime)
	if projection == nil && (!ok || agg.Name != by && !eventTime) {
		return "", no
	}
	var keys, fill, lines, cut []string
	span := ""
	for _, k := range a.Keys {
		if strings.Contains(k.Name, "*") {
			return "", no
		}
		if k.Value != nil && !sameField(k.Value, k.Name) {
			// The computed key must not replace what the row is picked by
			// or reports.
			if size, ok := bucketOf(k); ok && eventTime && span == "" {
				if projection != nil {
					return "", no
				}
				// The rows are picked by the time the spans are cut from.
				span = p.unused("time_span")
				lines, keys = append(lines, "bin span="+size+" "+timeField+" AS "+span), append(keys, span)
				p.note(k.Span, "function-nuance", "The time of the picked row is replaced by the start of its span; the source keeps both.")
				continue
			}
			if k.Name == by || k.Name == agg.Name || reads(a, k.Name) {
				return "", no
			}
			step, cannot := p.key(a, k)
			if cannot != nil {
				return "", cannot
			}
			if k.Name == plan.TimeName {
				cut = append(cut, step)
			} else {
				lines = append(lines, step)
			}
		}
		keys = append(keys, column(k.Name))
		computedTime := k.Name == plan.TimeName
		if a.KeepMissing && !computedTime && !p.present(k.Name) && !p.keysPresent() {
			fill = append(fill, column(k.Name))
		}
	}
	var columns []string
	if _, all := agg.Args[1].(*plan.Star); projection == nil && !all {
		columns = append(append(columns, keys...), column(by))
		for _, arg := range agg.Args[1:] {
			name, ok := fieldName(arg)
			if !ok {
				return "", no
			}
			columns = append(columns, column(name))
		}
	}
	keys, fill = once(keys), once(fill)
	if len(fill) > 0 {
		lines = append(lines, `fillnull value="" `+strings.Join(fill, " "))
	}
	lines = append(lines, cut...)
	if len(a.Aggs) > 1 {
		others := *a
		others.Aggs = append(append([]plan.Agg(nil), a.Aggs[:at]...), a.Aggs[at+1:]...)
		aggs, after, cannot := p.aggregates(&others)
		if cannot != nil {
			return "", cannot
		}
		step := "eventstats " + aggs
		if len(keys) > 0 {
			step += " BY " + strings.Join(keys, " ")
		}
		lines = append(append(lines, step), after...)
		if columns != nil {
			for _, other := range others.Aggs {
				columns = append(columns, column(other.Name))
			}
		}
	}
	// The latest event of each value is the first in search order, which
	// dedup keeps without a sort.
	picked := a
	if span != "" {
		// The span stands in a field of its own.
		copied := *a
		copied.Keys = append(slices.DeleteFunc(slices.Clone(a.Keys), func(k plan.Key) bool { return k.Name == plan.TimeName }), plan.Key{Name: span})
		picked = &copied
	}
	needSort := forceSort || !ok
	if ok && !forceSort {
		o := p.orderHere()
		if !o.inOrder(picked, at) {
			latest := agg.Fn == plan.AggArgMax
			key, byTime := timeKey(o.keys, colName(by))
			already := o.state == sorted && o.lost < 0 && o.expanded == 0 && byTime && key.Desc == latest
			needSort = !already
		}
	}
	if needSort {
		// A complete tuple can return a computed selector. Keep its temporary
		// sort field out of both the selected row and the output projection.
		step, cannot := p.ordered(a.Span, []plan.SortKey{{Value: agg.Args[0], Desc: agg.Fn == plan.AggArgMax, Nulls: plan.NullsLast}}, "0")
		if cannot != nil {
			return "", cannot
		}
		lines = append(lines, step)
	}
	if len(keys) > 0 {
		lines = append(lines, "dedup "+strings.Join(keys, " "))
	} else {
		lines = append(lines, "head 1")
	}
	if span != "" {
		if columns != nil {
			return "", no
		}
		return strings.Join(append(lines, "eval "+timeField+"="+span, "fields - "+span), p.br()), nil
	}
	if projection != nil {
		step, cannot := p.project(projection)
		if cannot != nil {
			return "", cannot
		}
		lines = append(lines, step)
		if len(keys) == 0 {
			var names []string
			for _, col := range projection.Cols {
				names = append(names, column(col.Name))
			}
			lines = p.defaultRow(lines, names, zeros...)
		}
		return strings.Join(lines, p.br()), nil
	}
	if agg.Name != by {
		lines = append(lines, "eval "+reference(agg.Name)+"="+reference(by))
		if columns != nil {
			columns[len(keys)] = column(agg.Name)
		}
	}
	if columns != nil {
		lines = append(lines, "table "+strings.Join(columns, " "))
	}
	if len(keys) == 0 && len(a.Aggs) == 1 {
		lines = p.defaultRow(lines, columns, zeros...)
	}
	return strings.Join(lines, p.br()), nil
}

// defaultRow adds one empty result only when no selected row exists. Output
// expressions have already run; even a constant stays null on this default.
func (p *printer) defaultRow(lines, columns []string, zeros ...string) []string {
	name := p.unused("empty_rows")
	branch := "appendpipe [stats count AS " + column(name) + " | where " + reference(name) + " = 0"
	if len(zeros) > 0 {
		seeds := make([]string, len(zeros))
		for i, zero := range zeros {
			seeds[i] = reference(zero) + "=0"
		}
		branch += " | eval " + strings.Join(seeds, ", ")
	}
	lines = append(lines, branch+" | fields - "+column(name)+"]")
	if columns != nil {
		lines = append(lines, "table "+strings.Join(columns, " "))
	}
	return lines
}

// mixedScalar owns the bounded empty-input policy shared with the complete
// reader. Sum also needs this zero when nonempty input contributes no values.
func mixedScalar(a plan.Agg) (zero, supported bool) {
	if a.Name == "" || strings.Contains(a.Name, "*") || len(a.Names) != 0 || a.Max != "" {
		return false, false
	}
	switch a.Fn {
	case plan.AggCount:
		return true, len(a.Args) <= 1
	case plan.AggSum:
		return true, len(a.Args) == 1
	case plan.AggMin, plan.AggMax:
		return false, len(a.Args) == 1
	}
	return false, false
}

// closedRow gives implicit field returns the same complete projection as an
// authored tuple. A wildcard needs a schema and cannot use private columns.
func closedRow(a plan.Agg) (plan.Agg, *plan.Project, bool) {
	a.Args = append([]plan.Expr(nil), a.Args...)
	a.Names = append([]string(nil), a.Names...)
	if len(a.Names) == 0 {
		if len(a.Args) < 2 {
			return a, nil, false
		}
		name, field := fieldName(a.Args[0])
		_, time := a.Args[0].(*plan.EventTime)
		if !field || a.Name != name && !time {
			return a, nil, false
		}
		a.Names = []string{a.Name}
		for _, arg := range a.Args[1:] {
			name, ok := fieldName(arg)
			if !ok {
				return a, nil, false
			}
			a.Names = append(a.Names, name)
		}
	}
	projection, ok := plan.RowProjection(a, nil)
	return a, projection, ok
}

func (p *printer) mixedRows(a *plan.Aggregate, at int) (string, *emit.Cannot, bool) {
	if (p.lang != plan.KQL && p.lang != plan.SPL) || a.Scope != plan.PerGroup || len(a.Aggs) < 2 || a.Aggs[at].Cond != nil {
		return "", nil, false
	}
	// KQL's wrapped aggregate expressions have synthesized tails with this
	// command's span. An independently authored following command has its own.
	if p.lang == plan.KQL && p.at+1 < len(p.came) {
		next := p.came[p.at+1]
		if next.Pos() == a.Span {
			switch next.(type) {
			case *plan.Extend, *plan.Project:
				return "", nil, false
			}
		}
	}
	row, projection, ok := closedRow(a.Aggs[at])
	if !ok {
		return "", nil, false
	}
	seen := map[string]bool{}
	for _, col := range projection.Cols {
		seen[col.Name] = true
	}
	for _, key := range a.Keys {
		value := key.Value
		if value == nil {
			value = &plan.Field{Span: key.Span, Name: key.Name}
		}
		if key.Name == "" || strings.Contains(key.Name, "*") || seen[key.Name] || !p.kinds.rowKey(value) {
			return "", nil, false
		}
		seen[key.Name] = true
	}
	for i, agg := range a.Aggs {
		if i == at {
			continue
		}
		if _, ok := mixedScalar(agg); !ok || seen[agg.Name] {
			return "", nil, false
		}
		seen[agg.Name] = true
	}
	companions := *a
	companions.Aggs = nil
	publication := &plan.Project{Span: a.Span, Mode: plan.Keep}
	var keys []plan.Key
	var constructors []plan.Assign
	for i, key := range a.Keys {
		value := key.Value
		if value == nil {
			value = &plan.Field{Span: key.Span, Name: key.Name}
		}
		name := p.unused("group_key_" + strconv.Itoa(i+1))
		missing := p.unused("group_missing_" + strconv.Itoa(i+1))
		zero := &plan.Lit{Kind: plan.Int, Text: "0"}
		one := &plan.Lit{Kind: plan.Int, Text: "1"}
		constructors = append(constructors,
			plan.Assign{Span: key.Span, Name: name, Value: call(plan.FnCoalesce, "coalesce", key.Span, value, zero)},
			plan.Assign{Span: key.Span, Name: missing, Value: call(plan.FnIf, "if", key.Span, &plan.IsNull{Span: key.Span, X: value}, one, zero)})
		keys = append(keys, plan.Key{Name: name}, plan.Key{Name: missing})
		decode := call(plan.FnIf, "if", key.Span,
			&plan.Cmp{Span: key.Span, Op: plan.Eq, L: &plan.Field{Name: missing}, R: one},
			&plan.Lit{Kind: plan.Null}, &plan.Field{Name: name})
		publication.Cols = append(publication.Cols, plan.Col{Span: key.Span, Name: key.Name, From: decode})
	}
	companions.Keys = keys
	var zeros []string
	var sums []plan.Assign
	for i, agg := range a.Aggs {
		if i == at {
			for _, col := range projection.Cols {
				publication.Cols = append(publication.Cols, plan.Col{Span: col.Span, Name: col.Name})
			}
			continue
		}
		name := p.unused("aggregate_" + strconv.Itoa(len(companions.Aggs)+1))
		publication.Cols = append(publication.Cols, plan.Col{Span: agg.Span, Name: agg.Name, From: &plan.Field{Span: agg.Span, Name: name}})
		agg.Name = name
		companions.Aggs = append(companions.Aggs, agg)
		row.Args = append(row.Args, &plan.Field{Span: agg.Span, Name: name})
		row.Names = append(row.Names, name)
		if zero, _ := mixedScalar(agg); zero {
			zeros = append(zeros, name)
		}
		if agg.Fn == plan.AggSum {
			value := call(plan.FnCoalesce, "coalesce", agg.Span, &plan.Field{Span: agg.Span, Name: name}, &plan.Lit{Kind: plan.Int, Text: "0"})
			sums = append(sums, plan.Assign{Span: agg.Span, Name: name, Value: value})
		}
	}
	aggs, after, no := p.aggregates(&companions)
	if no != nil {
		return "", no, true
	}
	var lines []string
	if len(constructors) > 0 {
		step, no := p.extend(&plan.Extend{Span: a.Span, Sets: constructors})
		if no != nil {
			return "", no, true
		}
		lines = append(lines, step)
	}
	event := "eventstats " + aggs
	if len(keys) > 0 {
		var names []string
		for _, key := range keys {
			names = append(names, column(key.Name))
		}
		event += " BY " + strings.Join(names, " ")
	}
	lines = append(append(lines, event), after...)
	if len(sums) > 0 {
		step, no := p.extend(&plan.Extend{Span: a.Span, Sets: sums})
		if no != nil {
			return "", no, true
		}
		lines = append(lines, step)
	}
	single := *a
	single.Aggs = []plan.Agg{row}
	single.Keys = keys
	single.KeepMissing = false // Both private partition components have a value.
	selected, no := p.selectedRow(&single, 0, true, zeros...)
	if no != nil {
		return "", no, true
	}
	public, no := p.project(publication)
	if no != nil {
		return "", no, true
	}
	return strings.Join(append(lines, selected, public), p.br()), nil, true
}

// reads reports whether an aggregation reads the field before its grouping.
func reads(a *plan.Aggregate, name string) bool {
	found := false
	look := func(e plan.Expr) {
		plan.Walk(e, func(n plan.Expr) {
			found = found || sameField(n, name)
		})
	}
	for _, agg := range a.Aggs {
		for _, arg := range agg.Args {
			look(arg)
		}
		look(agg.Cond)
	}
	return found
}

func (p *printer) keysPresent() bool {
	return p.stages != nil && plan.KeysPresent(p.stages, p.at)
}

// copiesTime reports a query that keeps a copy of the event time for its
// aggregates and cuts the time before them, and is written that way again.
func (p *printer) copiesTime() bool {
	return strings.Contains(p.w.Query().Text, "eval source_time=_time")
}

// windowOptions says which rows a running aggregation reads.
func windowOptions(a *plan.Aggregate) string {
	out := ""
	if a.Scope != plan.Running {
		return out
	}
	if a.SkipCurrent {
		out += " current=f"
	}
	if a.Window != "" {
		out += " window=" + a.Window
		if len(a.Keys) > 0 && !a.AcrossKeys {
			out += " global=f"
		}
	}
	return out
}

// once gives the names without the ones named before.
func once(names []string) []string {
	var out []string
	for _, name := range names {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// pivot writes a Pivot: timechart when the rows are time buckets, chart
// otherwise. "each distinct value of the split-by field becomes a series in the
// chart"; "each column represents a distinct value of the split-by field".
func (p *printer) pivot(x *plan.Pivot) (string, *emit.Cannot) {
	aggs, after, no := p.aggregates(&plan.Aggregate{Span: x.Span, Scope: plan.PerGroup, Aggs: x.Aggs})
	if no != nil {
		return "", no
	}
	timed := false
	span := ""
	if len(x.Keys) == 1 && x.Keys[0].Name == plan.TimeName {
		if x.Keys[0].Value == nil {
			timed = true
		} else if size, ok := bucketOf(x.Keys[0]); ok {
			timed = true
			span = size
		}
	}
	var keys, split []string
	for _, k := range x.Keys {
		if timed && k.Name == plan.TimeName {
			continue
		}
		if k.Value != nil && !sameField(k.Value, k.Name) {
			return "", emit.No(plan.NotMapped, "pivot-key")
		}
		keys = append(keys, column(k.Name))
	}
	for _, k := range x.Split {
		if k.Value != nil && !sameField(k.Value, k.Name) {
			return "", emit.No(plan.NotMapped, "pivot-split")
		}
		split = append(split, column(k.Name))
	}
	var text string
	if timed {
		text = "timechart"
		if span != "" {
			text += " span=" + span
		}
		text += " " + aggs
		if len(split) > 0 {
			text += " by " + strings.Join(split, " ")
		}
	} else {
		text = "chart " + aggs
		if len(keys) > 0 {
			text += " over " + strings.Join(keys, " ")
		}
		if len(split) > 0 {
			text += " by " + strings.Join(split, " ")
		}
	}
	if !x.UseNull {
		text += " usenull=f"
	}
	if x.Limit != "" {
		text += " limit=" + x.Limit
	}
	if len(after) > 0 {
		text = strings.Join(append([]string{text}, after...), p.br())
	}
	return text, nil
}

// totals writes addtotals: "computes the arithmetic sum of all numeric fields
// for each search result". row is the sum for each event (default true), col
// adds a summary event at the bottom (default false).
func (p *printer) totals(x *plan.Totals) (string, *emit.Cannot) {
	text := "addtotals"
	if !x.Row {
		text += " row=f"
	}
	if x.Col {
		text += " col=t"
	}
	if x.LabelField != "" {
		text += " labelfield=" + column(x.LabelField)
	}
	if x.Label != "" {
		text += " label=" + word(x.Label)
	}
	if len(x.Fields) > 0 {
		names := make([]string, len(x.Fields))
		for i, name := range x.Fields {
			names[i] = column(name)
		}
		text += " " + strings.Join(names, " ")
	}
	return text, nil
}

// transactionStage writes a Transaction: one row per transaction, with the
// fields of its events and duration and eventcount. startswith and endswith
// are search text when the condition can be written as one, and eval otherwise.
func (p *printer) transactionStage(x *plan.Transaction) (string, *emit.Cannot) {
	text := "transaction"
	if len(x.By) > 0 {
		names := make([]string, len(x.By))
		for i, name := range x.By {
			names[i] = column(name)
		}
		text += " " + strings.Join(names, " ")
	}
	for _, pair := range []struct {
		name string
		cond plan.Expr
	}{{"startswith", x.Start}, {"endswith", x.End}} {
		if pair.cond == nil {
			continue
		}
		if t, ok := p.search(pair.cond); ok {
			text += " " + pair.name + "=" + t.text
		} else {
			cond, no := p.condition(pair.cond)
			if no != nil {
				return "", no
			}
			text += " " + pair.name + "=eval(" + cond + ")"
			p.note(x.Span, "function-nuance", "The "+pair.name+" condition is written as an eval expression; read back, transaction reads it as a two-step sequence.")
		}
	}
	if x.MaxSpan != nil {
		if x.MaxSpan.Kind != plan.Duration || !transactionSpan.MatchString(x.MaxSpan.Text) {
			return "", emit.No(plan.NotMapped, "transaction")
		}
		text += " maxspan=" + x.MaxSpan.Text
	}
	if x.MaxPause != nil {
		if x.MaxPause.Kind != plan.Duration || !transactionSpan.MatchString(x.MaxPause.Text) {
			return "", emit.No(plan.NotMapped, "transaction")
		}
		text += " maxpause=" + x.MaxPause.Text
	}
	return text, nil
}
