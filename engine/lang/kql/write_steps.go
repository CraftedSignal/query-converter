package kql

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const lineBreak = "\n| "

// writeStep writes the stages of one source step, one line each.
func writeStep(group []plan.Stage, w *emit.Writer) (string, *emit.Cannot) {
	// A parse step of KQL is written back as it was, once for all its stages.
	if at := group[0].Pos(); w.Query().Lang == plan.KQL && isParse(w.Query().Text, at) && sameSpan(group) {
		return w.Text(at), nil
	}
	// So is the step of a window function: the plan does not keep how it
	// was spelled.
	if at := group[0].Pos(); w.Query().Lang == plan.KQL && hasRunning(group) && sameSpan(group) {
		return w.Text(at), nil
	}
	var lines []string
	plain := plainTimeNames(w.Query())
	at := w.StepContext()
	active := stringPresenceQuery(w.Query())
	for i, st := range group {
		c := newSpeller(w)
		c.lost, c.plain, c.refused = len(at.Refused) > 0, plain[st], at.Refused
		c.presence = plan.PresenceContext{Pipeline: at.Pipeline, Before: at.Before + i, Unfaithful: at.Unfaithful}
		c.stringPresence = active
		out, no := c.stage(st)
		if no == nil {
			no = c.no
		}
		if no != nil {
			// A sub-query keeps its step for the command inside it, which
			// reads back as that command: declare it the same way now.
			if no.Reason == plan.NotMapped && declare(w.Query().Lang, no.What) == plan.NoEquivalent {
				copy := *no
				copy.Reason = plan.NoEquivalent
				no = &copy
			}
			return "", no
		}
		lines = append(lines, out...)
	}
	return strings.Join(lines, lineBreak), nil
}

// Admission is enabled by original SPL ordinary-regex syntax, never a regex
// node subsequently manufactured by the independent lookahead lowering.
func stringPresenceQuery(q *plan.Query) bool {
	if q.Lang != plan.SPL {
		return false
	}
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			for _, e := range plan.StageExprs(st) {
				if plan.HasStringPresence(e) {
					return true
				}
			}
		}
	}
	return false
}

func (c *speller) presenceBoundary(e plan.Expr) *emit.Cannot {
	if !c.stringPresence {
		return nil
	}
	relevant := plan.HasStringPresence(e)
	plan.Walk(e, func(node plan.Expr) {
		if _, ok := node.(*plan.IsNull); ok {
			relevant = true
		}
	})
	if !relevant {
		return nil
	}
	switch plan.StringCollapseAt(c.presence, e) {
	case plan.StringCollapseInvariant:
		return nil
	case plan.StringCollapseAmbiguous:
		return emit.NoAtomic(plan.NoEquivalent, plan.WhatStringPresence)
	default:
		return emit.NoAtomic(plan.NotMapped, plan.WhatStringPresence)
	}
}

func sameSpan(group []plan.Stage) bool {
	for _, st := range group[1:] {
		if st.Pos() != group[0].Pos() {
			return false
		}
	}
	return true
}

func line(text string) ([]string, *emit.Cannot) { return []string{text}, nil }

func (c *speller) stage(st plan.Stage) ([]string, *emit.Cannot) {
	switch x := st.(type) {
	case *plan.Filter:
		if no := c.presenceBoundary(x.Cond); no != nil {
			return nil, no
		}
		return line("where " + c.condition(x.Cond).String())
	case *plan.Extend:
		if lowered, proof, applicable := plan.LowerNamedFillnull(c.presence, x); applicable {
			if !proof.Proved() {
				return nil, emit.NoAtomic(plan.NotMapped, plan.WhatNamedFillnull)
			}
			x = lowered
		}
		return c.extend(x)
	case *plan.Project:
		return c.project(x)
	case *plan.Aggregate:
		return c.aggregate(x)
	case *plan.Sort:
		return line("sort by " + c.sortKeys(x.Keys))
	case *plan.Limit:
		return c.limit(x)
	case *plan.Top:
		if !countRepresentable(x.N) {
			return nil, emit.No(plan.NotMapped, "top")
		}
		// KQL top takes one key.
		if len(x.Keys) != 1 && !c.own {
			return []string{"sort by " + c.sortKeys(x.Keys), "take " + x.N}, nil
		}
		return line("top " + x.N + " by " + c.sortKeys(x.Keys))
	case *plan.Dedup:
		return c.dedup(x)
	case *plan.Join:
		return c.join(x)
	case *plan.Union:
		parts := make([]string, len(x.Branches))
		for i, b := range x.Branches {
			part, no := branch(b, c.w)
			if no != nil {
				return nil, no
			}
			parts[i] = part
		}
		if c.restores(x) {
			return c.keptUnion(x, parts), nil
		}
		head := "union"
		if x.SourceColumn != "" {
			head += " withsource=" + c.column(x.SourceColumn, x.Span)
		}
		if x.AllTables {
			head += " *"
		} else {
			head += " " + strings.Join(parts, ", ")
		}
		return line(head)
	case *plan.Lookup:
		return c.lookup(x)
	case *plan.Extract:
		return c.extract(x)
	case *plan.Expand:
		if len(x.Fields) > 0 {
			names := make([]string, len(x.Fields))
			for i, name := range x.Fields {
				names[i] = c.column(name, x.Span)
			}
			if c.restores(x) {
				item := lookItem + c.ordNumber(x)
				return c.keptOrder(x, []string{"mv-expand with_itemindex=" + item + " " + strings.Join(names, ", ")}, item), nil
			}
			return line("mv-expand " + strings.Join(names, ", "))
		}
		if c.restores(x) {
			item := lookItem + c.ordNumber(x)
			return c.keptOrder(x, []string{"mv-expand with_itemindex=" + item + " " + c.column(x.Field, x.Span)}, item), nil
		}
		return line("mv-expand " + c.column(x.Field, x.Span))
	case *plan.Pivot:
		return c.pivot(x)
	case *plan.Totals:
		return nil, emit.No(plan.NoEquivalent, "totals")
	case *plan.Transaction:
		return nil, emit.No(plan.NoEquivalent, "transaction")
	case *plan.BagUnpack:
		return c.bagUnpack(x)
	case *plan.MakeSeries:
		return c.makeSeries(x)
	case *plan.MvApply:
		return c.mvApply(x)
	case *plan.TopNested:
		return c.topNested(x)
	case *plan.Sequence:
		return c.sequence(x)
	case *plan.MapSearch:
		return nil, emit.No(plan.NoEquivalent, "map")
	case *plan.AnomalyDetection:
		return nil, emit.No(plan.NoEquivalent, "anomalydetection")
	case *plan.Transpose:
		return nil, emit.No(plan.NoEquivalent, "transpose")
	case *plan.FillNull:
		return nil, emit.No(plan.NoEquivalent, "fillnull")
	case *plan.Tstats:
		return nil, emit.No(plan.NoEquivalent, "tstats")
	case *plan.TopValues:
		return nil, emit.No(plan.NoEquivalent, "top-values")
	case *plan.Makemv:
		c.w.Note(x.Span, "function-nuance", "makemv tokenizer is written as extract_all; the regular expression matches the tokens.")
		return line("extend " + c.column(x.Field, x.Span) + " = extract_all(" + quote(x.Tokenizer) + ", " + c.column(x.Field, x.Span) + ")")
	case *plan.Bucket:
		return nil, emit.No(plan.NoEquivalent, "bucket")
	case *plan.Untable:
		return nil, emit.No(plan.NoEquivalent, "untable")
	case *plan.Cluster:
		return nil, emit.No(plan.NoEquivalent, "cluster")
	case *plan.Trendline:
		return nil, emit.No(plan.NoEquivalent, "trendline")
	case *plan.Mstats:
		return nil, emit.No(plan.NoEquivalent, "mstats")
	case *plan.Foreach:
		return nil, emit.No(plan.NoEquivalent, "foreach")
	case *plan.Gentimes:
		return nil, emit.No(plan.NoEquivalent, "gentimes")
	case *plan.Predict:
		return nil, emit.No(plan.NoEquivalent, "predict")
	case *plan.Kmeans:
		return nil, emit.No(plan.NoEquivalent, "kmeans")
	case *plan.Xyseries:
		return nil, emit.No(plan.NoEquivalent, "xyseries")
	case *plan.OutputLookup:
		return nil, emit.No(plan.NoEquivalent, "outputlookup")
	case *plan.OutputCSV:
		return nil, emit.No(plan.NoEquivalent, "outputcsv")
	case *plan.Format:
		return nil, emit.No(plan.NoEquivalent, "format")
	}
	return nil, emit.No(plan.NotMapped, "step")
}

func (c *speller) assign(name string, value plan.Expr, span plan.Span) string {
	return c.column(name, span) + " = " + c.value(value)
}

// pivot writes evaluate pivot(Split, Aggregation [, GroupByColumns]).
func (c *speller) pivot(x *plan.Pivot) ([]string, *emit.Cannot) {
	if len(x.Split) != 1 || len(x.Aggs) != 1 {
		return nil, emit.No(plan.NotMapped, "pivot")
	}
	agg, no := c.agg(x.Aggs[0])
	if no != nil {
		return nil, no
	}
	if x.Aggs[0].Name != "" && x.Aggs[0].Name != defaultName(agg) {
		agg = c.column(x.Aggs[0].Name, x.Span) + " = " + agg
	}
	if x.Limit != "" {
		c.w.Note(x.Span, "assumed-definition", "evaluate pivot has no limit option; the limit of %s series is not kept.", x.Limit)
	}
	if x.UseNull {
		c.w.Note(x.Span, "assumed-definition", "evaluate pivot has no usenull option; null values are not a series of their own.")
	}
	args := []string{c.key(x.Split[0], x.Span), agg}
	for _, k := range x.Keys {
		args = append(args, c.key(k, x.Span))
	}
	return line("evaluate pivot(" + strings.Join(args, ", ") + ")")
}

// bagUnpack writes evaluate bag_unpack(Column [, Prefix]).
func (c *speller) bagUnpack(x *plan.BagUnpack) ([]string, *emit.Cannot) {
	args := []string{c.column(x.Column, x.Span)}
	if x.Prefix != "" {
		args = append(args, quote(x.Prefix))
	}
	return line("evaluate bag_unpack(" + strings.Join(args, ", ") + ")")
}

// makeSeries writes make-series Aggregation [default=Default] on TimeColumn
// [from From] [to To] [step Step] [by Keys].
func (c *speller) makeSeries(x *plan.MakeSeries) ([]string, *emit.Cannot) {
	if len(x.Aggs) == 0 {
		return nil, emit.No(plan.NotMapped, "make-series")
	}
	aggs := make([]string, len(x.Aggs))
	for i, a := range x.Aggs {
		call, no := c.agg(a)
		if no != nil {
			return nil, no
		}
		if a.Name != "" && a.Name != defaultName(call) {
			call = c.column(a.Name, x.Span) + " = " + call
		}
		aggs[i] = call
	}
	text := "make-series " + strings.Join(aggs, ", ")
	if x.Default != nil {
		text += " default=" + c.value(x.Default)
	}
	text += " on " + c.column(x.TimeColumn, x.Span)
	if x.From != nil {
		text += " from " + c.value(x.From)
	}
	if x.To != nil {
		text += " to " + c.value(x.To)
	}
	if x.Step != nil {
		text += " step " + c.value(x.Step)
	}
	if len(x.Keys) > 0 {
		keys := make([]string, len(x.Keys))
		for i, k := range x.Keys {
			keys[i] = c.key(k, x.Span)
		}
		text += " by " + strings.Join(keys, ", ")
	}
	return line(text)
}

// mvApply writes mv-apply [Name =] Value on (Sub).
func (c *speller) mvApply(x *plan.MvApply) ([]string, *emit.Cannot) {
	if x.Sub == nil {
		return nil, emit.No(plan.NotMapped, "mv-apply")
	}
	sub, no := inlinePipeline(x.Sub, c.w)
	if no != nil {
		return nil, no
	}
	item := c.value(x.Value)
	if x.Name != "" {
		item = c.column(x.Name, x.Span) + " = " + item
	}
	return line("mv-apply " + item + " on (" + sub + ")")
}

// topNested writes top-nested levels separated by commas.
func (c *speller) topNested(x *plan.TopNested) ([]string, *emit.Cannot) {
	if len(x.Levels) == 0 {
		return nil, emit.No(plan.NotMapped, "top-nested")
	}
	parts := make([]string, len(x.Levels))
	for i, level := range x.Levels {
		text := "top-nested"
		if level.N != "" {
			text += " " + level.N
		}
		text += " of " + strings.Join(level.Of, ", ")
		if len(level.By) > 0 {
			aggs, no := c.aggs(&plan.Aggregate{Span: x.Span, Aggs: level.By})
			if no != nil {
				return nil, no
			}
			text += " by " + strings.Join(aggs, ", ")
		}
		if level.WithOthers {
			text += " with others"
		}
		parts[i] = text
	}
	return line(strings.Join(parts, ", "))
}

// inlinePipeline writes the steps of a pipeline that has no source, such as
// the sub-query of mv-apply.
func inlinePipeline(p *plan.Pipeline, w *emit.Writer) (string, *emit.Cannot) {
	if p == nil {
		return "", emit.No(plan.NotMapped, "sub-query")
	}
	if p.Source != nil && p.Source.Kind != plan.SourceNone {
		return subquery(p, w)
	}
	return w.Inline(p)
}

// extend writes assignments; where a later value of a sequential step reads an
// earlier one, a new line starts.
func (c *speller) extend(x *plan.Extend) ([]string, *emit.Cannot) {
	var lines, items []string
	set := map[string]bool{}
	flush := func() {
		if len(items) > 0 {
			lines = append(lines, "extend "+strings.Join(items, ", "))
			items, set = nil, map[string]bool{}
		}
	}
	for i, a := range x.Sets {
		c.presence.Visible = nil
		if x.Sequential {
			c.presence.Visible = x.Sets[:i]
		}
		if no := c.presenceBoundary(a.Value); no != nil {
			if no.Reason == plan.NoEquivalent && no.What == plan.WhatStringPresence && !c.assignmentSurvives(x, i) {
				no = emit.NoAtomic(plan.NotMapped, plan.WhatStringPresence)
			}
			return nil, no
		}
		if x.Sequential {
			for _, name := range plan.Reads(a.Value) {
				if set[name] {
					flush()
					break
				}
			}
			if set[a.Name] {
				flush()
			}
		}
		items = append(items, c.assign(a.Name, a.Value, x.Span))
		set[a.Name] = true
	}
	flush()
	if len(lines) == 0 {
		return nil, emit.No(plan.NotMapped, "extend")
	}
	return lines, nil
}

// assignmentSurvives bounds an assignment-level ambiguity witness to the
// complete owning source step. Later overwrites/overlaps destroy that proof;
// a remaining grouped stage is also unknown without a whole-step witness.
// This does not optimize, delete or emit any part of the refused eval.
func (c *speller) assignmentSurvives(x *plan.Extend, i int) bool {
	name := x.Sets[i].Name
	for _, a := range x.Sets[i+1:] {
		if plan.Under(name, a.Name) || plan.Under(a.Name, name) {
			return false
		}
	}
	if p := c.presence.Pipeline; p != nil {
		for _, group := range plan.Groups(p.Stages) {
			for k, st := range group {
				if st == x {
					return k == len(group)-1
				}
			}
		}
	}
	return false
}

// globPattern matches the name patterns that can be written without brackets.
var globPattern = regexp.MustCompile(`^[\p{L}\p{N}_*.]+$`)

// globRename expands a rename of "Prefix.*" to "*" into the columns the
// preceding tstats step names in its "by" clause.
func (c *speller) globRename(x *plan.Project) []plan.Col {
	stages := c.w.Query().Root.Stages
	at := -1
	for i, st := range stages {
		if st == plan.Stage(x) {
			at = i
			break
		}
	}
	if at <= 0 {
		return nil
	}
	prev, ok := stages[at-1].(*plan.Opaque)
	if !ok || !strings.HasPrefix(strings.TrimSpace(prev.Text), "tstats") {
		return nil
	}
	var cols []plan.Col
	for _, col := range x.Cols {
		if !col.Glob {
			cols = append(cols, col)
			continue
		}
		f, ok := col.From.(*plan.Field)
		if !ok || !strings.HasSuffix(f.Name, ".*") || col.Name != "*" {
			return nil
		}
		prefix := strings.TrimSuffix(f.Name, ".*")
		fields := strings.Fields(prev.Text)
		by := -1
		for i, word := range fields {
			if word == "by" {
				by = i
				break
			}
		}
		if by < 0 {
			return nil
		}
		expanded := false
		for _, word := range fields[by+1:] {
			if strings.HasPrefix(word, prefix+".") && len(word) > len(prefix)+1 {
				cols = append(cols, plan.Col{Span: col.Span, Name: word[len(prefix)+1:], From: &plan.Field{Span: col.Span, Name: word}})
				expanded = true
			}
		}
		if !expanded {
			return nil
		}
	}
	return cols
}

func (c *speller) project(x *plan.Project) ([]string, *emit.Cannot) {
	if x.Mode == plan.Rename && !c.own {
		if cols := c.globRename(x); len(cols) > 0 {
			expanded := *x
			expanded.Cols = cols
			x = &expanded
		}
	}
	command := map[plan.ProjectMode]string{plan.Keep: "project", plan.Drop: "project-away", plan.Rename: "project-rename", plan.Reorder: "project-reorder"}[x.Mode]
	globs, computed := false, false
	for _, col := range x.Cols {
		globs = globs || col.Glob
		computed = computed || col.From != nil
	}
	if x.Mode == plan.Keep && globs {
		if computed {
			return nil, emit.No(plan.NotMapped, "project")
		}
		command = "project-keep"
	}
	var items []string
	for _, col := range x.Cols {
		switch {
		case col.Glob:
			if x.Mode == plan.Rename && !c.own {
				// KQL renames columns it can name, one by one.
				return nil, emit.No(plan.NoEquivalent, "wildcard-rename")
			}
			if x.Mode == plan.Rename || !globPattern.MatchString(col.Name) {
				return nil, emit.No(plan.NotMapped, command)
			}
			items = append(items, col.Name)
		case x.Mode == plan.Rename:
			from, ok := col.From.(*plan.Field)
			if !ok {
				return nil, emit.No(plan.NotMapped, command)
			}
			items = append(items, c.column(col.Name, x.Span)+" = "+c.field(from.Name))
		case col.From == nil:
			items = append(items, c.column(col.Name, x.Span))
		case x.Mode != plan.Keep:
			return nil, emit.No(plan.NotMapped, command)
		default:
			// A member path alone names its column with underscores.
			if f, ok := col.From.(*plan.Field); ok && f.Name != col.Name && strings.ReplaceAll(f.Name, ".", "_") == col.Name && c.field(f.Name) == f.Name {
				items = append(items, f.Name)
				continue
			}
			items = append(items, c.assign(col.Name, col.From, x.Span))
		}
	}
	if command == "" || len(items) == 0 {
		return nil, emit.No(plan.NotMapped, "project")
	}
	return line(command + " " + strings.Join(items, ", "))
}

// sortKeys writes keys; "nulls" only where the place differs from KQL's.
func (c *speller) sortKeys(keys []plan.SortKey) string {
	out := make([]string, len(keys))
	for i, key := range keys {
		direction, usual := " asc", plan.NullsFirst
		if key.Desc {
			direction, usual = " desc", plan.NullsLast
		}
		out[i] = c.value(key.Value) + direction
		switch {
		case key.Nulls == plan.NullsDefault || key.Nulls == usual:
		case key.Nulls == plan.NullsFirst:
			out[i] += " nulls first"
		default:
			out[i] += " nulls last"
		}
	}
	return strings.Join(out, ", ")
}

// presentAt reports whether the field is known to have a value at this step of
// the root pipeline.
func (c *speller) presentAt(st plan.Stage, name string) bool {
	stages := c.w.Query().Root.Stages
	for i, have := range stages {
		if have == st {
			return plan.Present(stages, i, name)
		}
	}
	return false
}

// keyGuards drops the rows without a key, for a step of another language that
// does so: KQL keeps them as a group of their own.
func (c *speller) keyGuards(st plan.Stage, keys []plan.Key) []string {
	// KQL keeps those rows itself: a plan of KQL drops the mark only where
	// every key has a value.
	if c.own {
		return nil
	}
	var lines []string
	stages := c.w.Query().Root.Stages
	for i, have := range stages {
		if have == st && !c.lost && plan.KeysPresent(stages, i) {
			return nil
		}
	}
	for _, key := range keys {
		value := key.Value
		if value == nil {
			value = plan.F(key.Name)
		}
		reads := plan.Reads(value)
		known := len(reads) > 0 && !c.lost
		for _, name := range reads {
			known = known && c.presentAt(st, name)
		}
		if !known {
			lines = append(lines, "where "+c.hasValue(value).String())
		}
	}
	return lines
}

func (c *speller) key(key plan.Key, span plan.Span) string {
	if key.Value == nil {
		return c.column(key.Name, span)
	}
	value := c.value(key.Value)
	// KQL names a column read, converted or binned after that column.
	source := key.Value
	if call, ok := source.(*plan.Call); ok && len(call.Args) > 0 {
		switch call.Fn {
		case plan.FnBin, plan.FnToString, plan.FnToInt, plan.FnToNumber, plan.FnToTime:
			source = call.Args[0]
		}
	}
	own := ""
	switch f := source.(type) {
	case *plan.Field:
		own = strings.ReplaceAll(f.Name, ".", "_")
	case *plan.EventTime:
		own = plan.TimeName
	}
	if own == key.Name && own != "" {
		return value
	}
	return c.column(key.Name, span) + " = " + value
}

func (c *speller) aggregate(x *plan.Aggregate) ([]string, *emit.Cannot) {
	switch x.Scope {
	case plan.PerGroup:
	case plan.PerRow:
		return c.perRow(x)
	case plan.Running:
		return c.running(x)
	default:
		return nil, emit.No(plan.NotMapped, "aggregate")
	}
	var lines []string
	if !x.KeepMissing {
		lines = c.keyGuards(x, x.Keys)
	}
	if len(x.Keys) == 0 && len(x.Aggs) == 1 {
		if a := x.Aggs[0]; a.Name == "Count" && a.Fn == plan.AggCount && len(a.Args) == 0 && a.Cond == nil {
			return append(lines, "count"), nil
		}
	}
	aggs, no := c.aggs(x)
	if no != nil {
		return nil, no
	}
	keys := make([]string, len(x.Keys))
	plain := true
	unfold := len(lines) == 0 && c.wouldTakeKey(x)
	for i, key := range x.Keys {
		if unfold && key.Value != nil {
			unfold = false
			lines = append(lines, "extend "+c.assign(key.Name, key.Value, x.Span))
			key.Value = nil
		}
		keys[i] = c.key(key, x.Span)
		plain = plain && key.Value == nil
	}
	switch {
	case len(aggs) == 0 && len(keys) == 0:
		return nil, emit.No(plan.NotMapped, "aggregate")
	case len(aggs) == 0 && plain:
		return append(lines, "distinct "+strings.Join(keys, ", ")), nil
	}
	text := "summarize"
	if len(aggs) > 0 {
		text += " " + strings.Join(aggs, ", ")
	}
	if len(keys) > 0 {
		text += " by " + strings.Join(keys, ", ")
	}
	return append(lines, text), nil
}

// aggs writes the aggregates of a summarize step.
func (c *speller) aggs(x *plan.Aggregate) ([]string, *emit.Cannot) {
	out := make([]string, len(x.Aggs))
	for i, a := range x.Aggs {
		call, no := c.agg(a)
		if no != nil {
			return nil, no
		}
		if len(a.Names) > 0 {
			names := make([]string, len(a.Names))
			for j, name := range a.Names {
				names[j] = c.column(name, x.Span)
			}
			call = "(" + strings.Join(names, ", ") + ") = " + call
		} else if a.Name != defaultName(call) {
			call = c.column(a.Name, x.Span) + " = " + call
		}
		out[i] = call
	}
	return out, nil
}

// perRow adds each group's aggregates to its rows: the input gets a name, and
// its summary is looked up by the keys, or by a constant when there are none.
func (c *speller) perRow(x *plan.Aggregate) ([]string, *emit.Cannot) {
	if len(x.Aggs) == 0 {
		return nil, emit.No(plan.NotMapped, "aggregate")
	}
	keys := make([]string, len(x.Keys))
	for i, key := range x.Keys {
		if key.Value != nil {
			return nil, emit.No(plan.NotMapped, "aggregate")
		}
		keys[i] = c.column(key.Name, x.Span)
	}
	aggs, no := c.aggs(x)
	if no != nil {
		return nil, no
	}
	name := "_stats" + strconv.Itoa(c.perRowNumber(x))
	inner, on := name, strings.Join(keys, ", ")
	if !x.KeepMissing {
		for _, key := range x.Keys {
			inner += " | where isnotempty(" + c.column(key.Name, x.Span) + ")"
		}
	}
	inner += " | summarize " + strings.Join(aggs, ", ")
	lines := []string{"as " + name}
	if len(keys) > 0 {
		inner += " by " + on
	} else {
		on = perRowKey
		lines = append(lines, "extend "+perRowKey+" = 1")
		inner += " | extend " + perRowKey + " = 1"
	}
	lines = append(lines, "lookup kind=leftouter ("+inner+") on "+on)
	if len(keys) == 0 {
		lines = append(lines, "project-away "+perRowKey)
	}
	if !c.own {
		c.columnNote(x.Span)
	}
	return lines, nil
}

// limit writes the first or the last rows.
func (c *speller) limit(x *plan.Limit) ([]string, *emit.Cannot) {
	if !countRepresentable(x.N) {
		return nil, emit.No(plan.NotMapped, "limit")
	}
	sequences := false
	c.walkStages(func(stages []plan.Stage, i int, st plan.Stage) {
		if st == plan.Stage(x) {
			sequences = afterSequence(stages, i, c.own)
		}
	})
	switch {
	// After a step that was not written there are no sequences to order.
	case sequences && !c.lost:
		return sequenceLimit(x.N, x.Tail, c.timeName(x.Span)), nil
	case x.Tail:
		return nil, emit.No(plan.NotMapped, whatTail)
	}
	return line("take " + x.N)
}

// dedupNumber counts the dedups up to and including x.
func (c *speller) dedupNumber(x *plan.Dedup) int {
	n, found := 0, 0
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		// A dedup kept as text has no number. The first match of a join is
		// read back as a dedup at the end of its right side.
		join, first := st.(*plan.Join)
		dedup, ok := st.(*plan.Dedup)
		if c.refused[st] || !ok && !(first && join.FirstMatch) {
			return
		}
		n++
		if ok && dedup == x || first && join == c.firstOf {
			found = n
		}
	})
	return found
}

// perRowNumber counts the aggregations per row up to and including x.
func (c *speller) perRowNumber(x *plan.Aggregate) int {
	n, found := 0, 0
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		if agg, ok := st.(*plan.Aggregate); ok && agg.Scope == plan.PerRow {
			if n++; agg == x {
				found = n
			}
		}
	})
	return found
}

// walkStages calls visit for every stage of the query, in order.
func (c *speller) walkStages(visit func(stages []plan.Stage, i int, st plan.Stage)) {
	q := c.w.Query()
	var walk func(p *plan.Pipeline)
	walk = func(p *plan.Pipeline) {
		if p == nil {
			return
		}
		if p.Source != nil {
			for _, sub := range p.Source.Sub {
				walk(sub)
			}
		}
		for i, st := range p.Stages {
			for _, sub := range plan.SubPipelines(st) {
				walk(sub)
			}
			visit(p.Stages, i, st)
		}
	}
	for _, let := range q.Lets {
		walk(let.Table)
	}
	walk(q.Root)
}

// wouldTakeKey reports whether the step before the aggregation computes one of
// its plain keys. Reading folds that step into the key, so the computed keys
// are then written as steps of their own, which keeps the assignment before
// them apart.
func (c *speller) wouldTakeKey(x *plan.Aggregate) bool {
	taken := false
	c.walkStages(func(stages []plan.Stage, i int, st plan.Stage) {
		if st != plan.Stage(x) || i == 0 {
			return
		}
		set, ok := stages[i-1].(*plan.Extend)
		if !ok || len(set.Sets) != 1 {
			return
		}
		for _, key := range x.Keys {
			taken = taken || key.Value == nil && key.Name == set.Sets[0].Name
		}
	})
	return taken
}

// defaultName is the column KQL gives an aggregate written without one: the
// reader's own rule.
func defaultName(call string) string {
	q := Read("T | summarize " + call)
	if len(q.Root.Stages) > 0 {
		if a, ok := q.Root.Stages[0].(*plan.Aggregate); ok && len(a.Aggs) == 1 {
			return a.Aggs[0].Name
		}
	}
	return "\x00" // no name of its own
}

var aggregateSpelling = map[string]string{
	plan.AggDCount: "dcount", plan.AggSum: "sum", plan.AggAvg: "avg", plan.AggMin: "min", plan.AggMax: "max",
	plan.AggValues: "make_set", plan.AggList: "make_list", plan.AggAny: "take_any",
	plan.AggFirst: "take_any", plan.AggLast: "take_any",
	plan.AggStdev: "stdev", plan.AggVariance: "variance",
}

var conditionalSpelling = map[string]string{
	plan.AggDCount: "dcountif", plan.AggSum: "sumif", plan.AggAvg: "avgif", plan.AggMin: "minif", plan.AggMax: "maxif",
	plan.AggValues: "make_set_if", plan.AggList: "make_list_if", plan.AggAny: "take_anyif",
	plan.AggStdev: "stdevif", plan.AggVariance: "varianceif",
}

func (c *speller) agg(a plan.Agg) (string, *emit.Cannot) {
	no := emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
	if a.Fn != "" {
		no = emit.No(plan.NotMapped, "fn:"+a.Fn)
	}
	// A sparkline is a drawing inside a cell; a Kusto column holds values.
	if a.Fn == "" && !c.own && strings.EqualFold(a.Native, "sparkline") {
		return "", emit.No(plan.NoEquivalent, "fn:sparkline")
	}
	args := make([]string, len(a.Args))
	for i, arg := range a.Args {
		args[i] = c.value(arg)
	}
	call := func(name string, args ...string) (string, *emit.Cannot) {
		return name + "(" + strings.Join(args, ", ") + ")", nil
	}
	if a.Max != "" && a.Fn != plan.AggValues && a.Fn != plan.AggList {
		return "", no
	}
	switch a.Fn {
	case "":
		if !c.own || a.Cond != nil {
			return "", no
		}
		return call(a.Native, args...)
	case plan.AggEarliest, plan.AggLatest:
		// The earliest and latest event time are the smallest and largest.
		if len(a.Args) != 1 || a.Cond != nil {
			return "", no
		}
		if !isEventTime(a.Args[0]) {
			// The value of another column in the row with the earliest or latest
			// event time is arg_min or arg_max over the event time.
			time := c.eventTime(&plan.EventTime{Span: a.Span})
			c.w.Note(a.Span, "assumed-definition", "The earliest or latest value of a column is written as arg_min or arg_max over the event time.")
			if a.Fn == plan.AggEarliest {
				return call("arg_min", time, args[0])
			}
			return call("arg_max", time, args[0])
		}
		if a.Fn == plan.AggEarliest {
			return call("min", args...)
		}
		return call("max", args...)
	case plan.AggFirst, plan.AggLast:
		if len(args) != 1 || a.Cond != nil {
			return "", no
		}
		c.w.Note(a.Span, "row-order", "KQL take_any keeps any row of the group, not the first or last one.")
		return call("take_any", args...)
	case plan.AggCount:
		var tests []frag
		for _, arg := range a.Args {
			tests = append(tests, c.hasValue(arg))
		}
		if a.Cond != nil {
			tests = append(tests, c.condition(a.Cond))
		}
		if len(tests) == 0 {
			return call("count")
		}
		return call("countif", combine(lvlAnd, tests).String())
	case plan.AggPercentile:
		if len(args) != 2 || a.Cond != nil {
			return "", no
		}
		return call("percentile", args...)
	case plan.AggMedian:
		if len(args) != 1 || a.Cond != nil {
			return "", no
		}
		return call("percentile", args[0], "50")
	case plan.AggArgMax, plan.AggArgMin:
		if len(args) < 2 || a.Cond != nil {
			return "", no
		}
		name := "arg_max"
		if a.Fn == plan.AggArgMin {
			name = "arg_min"
		}
		return call(name, args...)
	}
	name := aggregateSpelling[a.Fn]
	if a.Cond != nil {
		name = conditionalSpelling[a.Fn]
	}
	if name == "" || len(args) != 1 {
		return "", no
	}
	if a.Cond != nil {
		args = append(args, c.condition(a.Cond).String())
	}
	if a.Max != "" {
		args = append(args, a.Max)
	}
	if a.Fn == plan.AggDCount && !c.own {
		c.w.Note(a.Span, "approximate-distinct", "KQL dcount estimates the number of distinct values.")
	}
	return call(name, args...)
}

// isEventTime reports whether e is the time of the event.
func isEventTime(e plan.Expr) bool {
	_, ok := e.(*plan.EventTime)
	return ok
}

// dedup keeps one row for each combination of keys.
func (c *speller) dedup(x *plan.Dedup) ([]string, *emit.Cannot) {
	keys := make([]plan.Key, len(x.Keys))
	names := make([]string, len(x.Keys))
	present := true
	for i, key := range x.Keys {
		name := plan.TimeName
		switch f := key.(type) {
		case *plan.Field:
			name = f.Name
		case *plan.EventTime:
		default:
			return nil, emit.No(plan.NotMapped, "dedup")
		}
		present = present && (name == plan.TimeName || c.presentAt(x, name))
		keys[i] = plan.Key{Name: name}
		names[i] = c.column(name, x.Span)
	}
	if x.N != "" && x.N != "1" {
		if x.KeepMissing && !present {
			return nil, emit.No(plan.NotMapped, "dedup")
		}
		var guards []string
		if !x.KeepMissing {
			guards = c.keyGuards(x, keys)
		}
		lines, no := c.firstOfEach(x, names)
		return append(guards, lines...), no
	}
	by := strings.Join(names, ", ")
	first, ok := c.firstRowOf(x, by)
	if !ok {
		return nil, emit.No(plan.NotMapped, "dedup")
	}
	if first == nil {
		c.w.Note(x.Span, "row-order", "KQL keeps any one row of each combination of keys, not the first one.")
		first = &firstRow{pick: []string{"summarize take_any(*) by " + by}}
	}
	if !x.KeepMissing {
		return slices.Concat(c.keyGuards(x, keys), first.before, first.pick, first.after), nil
	}
	if present {
		return slices.Concat(first.before, first.pick, first.after), nil
	}
	// The rows without a key stay, all of them.
	name := "_dedup" + strconv.Itoa(c.dedupNumber(x))
	lines := append(slices.Clone(first.before), "as "+name)
	missing := make([]string, len(names))
	for i, column := range names {
		lines = append(lines, "where isnotempty("+column+")")
		missing[i] = "isempty(" + column + ")"
	}
	lines = append(append(lines, first.pick...), "union ("+name+" | where "+strings.Join(missing, " or ")+")")
	return append(lines, first.after...), nil
}

func (c *speller) joinKeys(keys []plan.JoinKey) (string, *emit.Cannot) {
	if len(keys) == 0 {
		return "", emit.No(plan.NotMapped, "join")
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		if key.Left == key.Right {
			out[i] = c.field(key.Left)
			continue
		}
		out[i] = "$left." + c.field(key.Left) + " == $right." + c.field(key.Right)
	}
	return strings.Join(out, ", "), nil
}

var joinNames = map[plan.JoinKind]bool{
	plan.JoinInner: true, plan.JoinInnerUnique: true, plan.JoinLeftOuter: true, plan.JoinRightOuter: true,
	plan.JoinFullOuter: true, plan.JoinLeftAnti: true, plan.JoinLeftSemi: true, plan.JoinRightAnti: true,
	plan.JoinRightSemi: true,
}

// firstMatch keeps of the right side the row a join takes that takes the
// first one of each key: the first of the order the side states, and any one
// where it states none.
func (c *speller) firstMatch(x *plan.Join, side *plan.Pipeline) string {
	names := make([]string, len(x.Keys))
	keys := make([]plan.Expr, len(x.Keys))
	for i, key := range x.Keys {
		names[i] = c.column(key.Right, x.Span)
		keys[i] = plan.F(key.Right)
	}
	by := strings.Join(names, ", ")
	if !c.own {
		first := &plan.Dedup{Span: x.Span, Keys: keys}
		c.extra, c.firstOf = append(slices.Clone(side.Stages), first), x
		block, ok := c.firstRowOf(first, by)
		c.extra, c.firstOf = nil, nil
		if ok && block != nil {
			return " | " + strings.Join(slices.Concat(block.before, block.pick, block.after), " | ")
		}
	}
	c.w.Note(x.Span, "row-order", "KQL takes any one matching row of the right side, not the first one.")
	return " | summarize take_any(*) by " + by
}

// columnNote states how KQL treats a column that both sides have.
func (c *speller) columnNote(span plan.Span) {
	c.w.Note(span, "function-nuance", "KQL keeps a column that both sides have twice (the right one gets the suffix 1); the source keeps one.")
}

func (c *speller) join(x *plan.Join) ([]string, *emit.Cannot) {
	if !joinNames[x.Kind] {
		return nil, emit.No(plan.NotMapped, "join")
	}
	side := withoutKeyCopy(x)
	right, no := subquery(side, c.w)
	if no != nil {
		return nil, no
	}
	on, no := c.joinKeys(x.Keys)
	if no != nil {
		return nil, no
	}
	if x.FirstMatch {
		right += c.firstMatch(x, side)
	}
	if c.w.Query().Lang == plan.SPL {
		c.w.Note(x.Span, "missing-values", "KQL joins rows whose key is empty with each other; the source does not.")
		switch x.Kind {
		case plan.JoinLeftAnti, plan.JoinLeftSemi, plan.JoinRightAnti, plan.JoinRightSemi:
		default:
			c.columnNote(x.Span)
		}
	}
	text := "join kind=" + string(x.Kind) + " (" + right + ") on " + on
	if c.restores(x) {
		return c.keptOrder(x, []string{text}), nil
	}
	return line(text)
}

func (c *speller) lookup(x *plan.Lookup) ([]string, *emit.Cannot) {
	if x.Cidr {
		if len(x.Keys) != 1 || x.Out != nil {
			return nil, emit.No(plan.NotMapped, "lookup")
		}
		var table string
		if x.Right != nil {
			var no *emit.Cannot
			if table, no = subquery(x.Right, c.w); no != nil {
				return nil, no
			}
		} else if x.Table != "" {
			table = columnName(x.Table)
		} else {
			return nil, emit.No(plan.NotMapped, "lookup")
		}
		return line("evaluate ipv4_lookup(" + table + ", " + c.column(x.Keys[0].Left, x.Span) + ", " + c.column(x.Keys[0].Right, x.Span) + ", return_unmatched=true)")
	}
	if isProfile(x) {
		return line("invoke " + fileProfile + "(" + c.column(x.Keys[0].Left, x.Span) + ")")
	}
	on, no := c.joinKeys(x.Keys)
	if no != nil {
		return nil, no
	}
	var right string
	if x.Right != nil {
		if right, no = subquery(x.Right, c.w); no != nil {
			return nil, no
		}
	} else {
		right = columnName(x.Table)
		if !c.own {
			c.w.Note(x.Span, "assumed-definition", "The lookup table %s is read as a KQL table of the same name.", x.Table)
		}
	}
	if x.Out != nil {
		var cols []string
		seen := map[string]bool{}
		for _, key := range x.Keys {
			if !seen[key.Right] {
				seen[key.Right] = true
				cols = append(cols, c.column(key.Right, x.Span))
			}
		}
		for _, col := range x.Out {
			switch from := col.From.(type) {
			case nil:
				if !seen[col.Name] {
					cols = append(cols, c.column(col.Name, x.Span))
				}
			case *plan.Field:
				cols = append(cols, c.column(col.Name, x.Span)+" = "+c.field(from.Name))
			default:
				return nil, emit.No(plan.NotMapped, "lookup")
			}
		}
		right += " | project " + strings.Join(cols, ", ")
	}
	if x.Right != nil || x.Out != nil {
		right = "(" + right + ")"
	}
	if !c.own {
		c.columnNote(x.Span)
	}
	return line("lookup kind=leftouter " + right + " on " + on)
}

// extract writes the capture groups of a regular expression as columns.
var groupName = regexp.MustCompile(`^\(\?P<[^>]*>`)

// unnamed removes the names of the capture groups of an RE2 pattern.
func unnamed(pattern string) string {
	var b strings.Builder
	set := false // inside [...]
	for i := 0; i < len(pattern); i++ {
		switch {
		case pattern[i] == '\\' && i+1 < len(pattern):
			b.WriteString(pattern[i : i+2])
			i++
			continue
		case pattern[i] == '[':
			set = true
		case pattern[i] == ']':
			set = false
		case !set:
			if m := groupName.FindString(pattern[i:]); m != "" {
				b.WriteByte('(')
				i += len(m) - 1
				continue
			}
		}
		b.WriteByte(pattern[i])
	}
	return b.String()
}

// captured returns the distinct names of an extraction, in the order of their
// first groups, and the groups of each: the groups of the regular expression
// that have the name, else by position. It returns no name where the groups
// cannot be told.
func captured(re *regexp.Regexp, names []string) ([]string, map[string][]int) {
	var distinct []string
	groups := map[string][]int{}
	for _, name := range names {
		if _, seen := groups[name]; seen {
			continue
		}
		distinct, groups[name] = append(distinct, name), nil
		for i, group := range re.SubexpNames() {
			if i > 0 && group == name {
				groups[name] = append(groups[name], i)
			}
		}
	}
	for _, name := range distinct {
		if len(groups[name]) > 0 {
			continue
		}
		if re.NumSubexp() != len(names) {
			return nil, nil
		}
		clear(groups)
		for i, name := range names {
			groups[name] = append(groups[name], i+1)
		}
		break
	}
	return distinct, groups
}

func (c *speller) extract(x *plan.Extract) ([]string, *emit.Cannot) {
	pattern, outside, repaired := re2(x.Regex)
	if outside {
		return nil, emit.No(plan.NoEquivalent, "regex")
	}
	if repaired {
		c.w.Note(x.Span, plan.NoteRegexDialect, "The regular expression was rewritten for Kusto's RE2 dialect.")
	}
	re := regexp.MustCompile(pattern)
	names, groups := captured(re, x.Names)
	if len(names) == 0 {
		return nil, emit.No(plan.NotMapped, "extract")
	}
	if !c.own {
		// The groups are read by number, and RE2 takes no name twice.
		pattern = unnamed(pattern)
	}
	from := c.value(x.From)
	var items []string
	for _, name := range names {
		var values []string
		for _, group := range groups[name] {
			values = append(values, "extract("+quote(pattern)+", "+strconv.Itoa(group)+", "+from+")")
		}
		value := values[0]
		// A name of several groups has the text of the first that took
		// part: extract gives empty text for the others, which coalesce
		// passes over.
		if len(values) > 1 {
			value = "coalesce(" + strings.Join(values, ", ") + ")"
		}
		items = append(items, c.column(name, x.Span)+" = "+value)
	}
	return line("extend " + strings.Join(items, ", "))
}
