package spl

// The stages that Kusto's newer operators and SPL's own commands read into:
// bag_unpack, make-series, mv-apply, top-nested and union with a source
// column. SPL has no command for the first four; each is written with the
// SPL steps that say it, and a note names what the spelling does not say.

import (
	"fmt"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// bagUnpack writes bag_unpack: spath in auto-extract mode reads the keys of a
// JSON object as columns ("If you don't specify a path, the command runs in
// auto-extract mode and finds and extracts all the fields from the first
// 5,000 characters in the input field"; https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/spath).
// bag_unpack "unpacks a single column of type dynamic, by treating each
// property bag top-level slot as a column" and removes the source column
// (https://learn.microsoft.com/en-us/kusto/query/bag-unpack-plugin).
func (p *printer) bagUnpack(x *plan.BagUnpack) (string, *emit.Cannot) {
	if x.Column == "" {
		return "", emit.No(plan.NotMapped, "bag-unpack")
	}
	text := "spath input=" + column(x.Column)
	if p.foreign() {
		if x.Prefix != "" {
			p.note(x.Span, "result-shape", fmt.Sprintf("SPL's spath extracts the JSON keys as column names without the prefix; bag_unpack prefixes them with %q.", x.Prefix))
		}
		p.note(x.Span, "result-shape", "SPL's spath keeps the source column and reads only the first 5,000 characters; bag_unpack removes the source column and takes every top-level slot.")
	}
	return text, nil
}

// makeSeries writes make-series as timechart: "each distinct value of the
// split-by field becomes a series in the chart" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/timechart),
// where make-series "Create[s] series of specified aggregated values along a
// specified axis" and returns one row per key with arrays of the values and
// the time axis (https://learn.microsoft.com/en-us/kusto/query/make-series-operator).
func (p *printer) makeSeries(x *plan.MakeSeries) (string, *emit.Cannot) {
	if len(x.Aggs) == 0 {
		return "", emit.No(plan.NotMapped, "make-series")
	}
	aggs, after, no := p.aggregates(&plan.Aggregate{Span: x.Span, Scope: plan.PerGroup, Aggs: x.Aggs})
	if no != nil {
		return "", no
	}
	var keys []string
	for _, k := range x.Keys {
		if k.Value != nil && !sameField(k.Value, k.Name) {
			return "", emit.No(plan.NotMapped, "make-series")
		}
		keys = append(keys, column(k.Name))
	}
	span := ""
	if x.Step != nil {
		if x.Step.Kind != plan.Duration || !relativeUnit.MatchString(x.Step.Text) {
			return "", emit.No(plan.NotMapped, "make-series")
		}
		span = x.Step.Text
	}
	var lines []string
	if len(keys) == 0 {
		// Without a key the series is one row per time bin: the aggregate form
		// is what the reader of timechart gives back.
		if span != "" {
			lines = append(lines, "bin span="+span+" "+timeField)
		}
		lines = append(lines, "stats "+aggs+" BY "+timeField)
	} else {
		text := "timechart"
		if span != "" {
			text += " span=" + span
		}
		text += " " + aggs + " by " + strings.Join(keys, " ")
		lines = append(lines, text)
	}
	lines = append(lines, after...)
	if p.foreign() {
		if len(keys) == 0 {
			p.note(x.Span, "result-shape", "SPL's stats BY _time puts one row per time bin; make-series puts one row with arrays of the values and the time axis.")
		} else {
			p.note(x.Span, "result-shape", "SPL's timechart puts one column per key and one row per time bin; make-series puts one row per key with arrays of the values and the time axis.")
		}
		if x.From != nil || x.To != nil {
			p.note(x.Span, "assumed-definition", "timechart uses the search time range; make-series's from and to are not written.")
		}
		if x.Default != nil {
			p.note(x.Span, "assumed-definition", fmt.Sprintf("timechart fills gaps with its own default; make-series fills missing bins with %s.", plan.DumpExpr(x.Default)))
		}
		if x.TimeColumn != plan.TimeName && x.TimeColumn != "" {
			if len(keys) == 0 {
				p.note(x.Span, "assumed-definition", fmt.Sprintf("stats BY _time bins the event time; make-series bins %s.", x.TimeColumn))
			} else {
				p.note(x.Span, "assumed-definition", fmt.Sprintf("timechart bins the event time; make-series bins %s.", x.TimeColumn))
			}
		}
	}
	return strings.Join(lines, p.br()), nil
}

func mvApplyName(x *plan.MvApply) string {
	name := x.Name
	if name == "" {
		if f, ok := fieldName(x.Value); ok {
			name = f
		} else if c, ok := x.Value.(*plan.Call); ok && len(c.Args) == 1 {
			if f, ok := fieldName(c.Args[0]); ok {
				name = f
			}
		}
	}
	return name
}

// mvApply writes mv-apply as mvexpand followed by the sub-pipeline: mv-apply
// "Uses the mv-expand operator to expand each record in the input into
// subtables" and applies the subquery to each subtable
// (https://learn.microsoft.com/en-us/kusto/query/mv-apply-operator); mvexpand
// "Expands the values of a multivalue field into separate events, one event
// for each value in the multivalue field"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/mvexpand).
func (p *printer) mvApply(x *plan.MvApply) (string, *emit.Cannot) {
	name := mvApplyName(x)
	if x.Sub == nil || name == "" {
		return "", emit.No(plan.NotMapped, "mv-apply")
	}
	var lines []string
	// The value is written into the item column unless it is that column.
	expand := false
	if f, ok := fieldName(x.Value); ok && f == name {
		expand = true
	} else if text, no := p.value(x.Value); no == nil && text.text == reference(name) {
		expand = true
	}
	if !expand {
		step, no := p.extend(&plan.Extend{Span: x.Span, Sets: []plan.Assign{{Span: x.Span, Name: name, Value: x.Value}}})
		if no != nil {
			return "", no
		}
		lines = append(lines, step)
	}
	lines = append(lines, "mvexpand "+column(name))
	sub, no := p.mvSub(x)
	if no != nil {
		return "", no
	}
	lines = append(lines, sub...)
	if p.foreign() {
		p.note(x.Span, "result-shape", "SPL writes mv-apply as mvexpand followed by the sub-pipeline; read back, it is an expansion and the steps.")
		for _, st := range x.Sub.Stages {
			switch st.(type) {
			case *plan.Aggregate:
				p.note(x.Span, "result-shape", "SPL's stats aggregates across all rows; mv-apply summarizes the items of each row.")
			case *plan.Sort:
				p.note(x.Span, "result-shape", "SPL's sort orders all rows; mv-apply sorts the items of each row.")
			}
		}
	}
	return strings.Join(lines, p.br()), nil
}

// mvSub writes the steps of an mv-apply sub-pipeline. mv-apply adds the
// source columns to the subquery's result, so a project keeps them: only its
// computed columns are written, as eval.
func (p *printer) mvSub(x *plan.MvApply) ([]string, *emit.Cannot) {
	var lines []string
	_, no := p.kinds.mvApplied(x, func(st plan.Stage, k kinds) *emit.Cannot {
		text, no := p.stageWithKinds(st, k)
		if no != nil {
			return no
		}
		lines = append(lines, text)
		return nil
	})
	return lines, no
}

// mvSubStage is the row-local spelling used both by writing and kind inference.
// A keep projection adds its computed columns; it does not drop the outer row.
func mvSubStage(st plan.Stage) plan.Stage {
	if x, ok := st.(*plan.Project); ok && x.Mode == plan.Keep {
		var sets []plan.Assign
		for _, c := range x.Cols {
			if c.From != nil && !sameField(c.From, c.Name) {
				sets = append(sets, plan.Assign{Span: c.Span, Name: c.Name, Value: c.From})
			}
		}
		if len(sets) == 0 {
			return nil
		}
		return &plan.Extend{Span: x.Span, Sets: sets}
	}
	return st
}

// topNested writes top-nested as one stats over the levels' fields followed
// by sort and dedup for each level with a limit: top-nested "performs
// hierarchical aggregation and value selection" and returns "two columns for
// each clause" (https://learn.microsoft.com/en-us/kusto/query/top-nested-operator);
// dedup "retains multiple events for each combination when you specify N"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/dedup).
func (p *printer) topNested(x *plan.TopNested) (string, *emit.Cannot) {
	if len(x.Levels) == 0 {
		return "", emit.No(plan.NotMapped, "top-nested")
	}
	var aggs []plan.Agg
	var of []string
	for _, level := range x.Levels {
		aggs = append(aggs, level.By...)
		of = append(of, level.Of...)
	}
	if len(aggs) == 0 || len(of) == 0 {
		return "", emit.No(plan.NotMapped, "top-nested")
	}
	aggText, after, no := p.aggregates(&plan.Aggregate{Span: x.Span, Scope: plan.PerGroup, Aggs: aggs})
	if no != nil {
		return "", no
	}
	var keys []string
	for _, name := range of {
		keys = append(keys, column(name))
	}
	lines := append([]string{"stats " + aggText + " BY " + strings.Join(keys, " ")}, after...)
	var parent []string
	for _, level := range x.Levels {
		if level.N != "" && len(level.By) > 0 {
			var sortKeys []plan.SortKey
			for _, name := range parent {
				sortKeys = append(sortKeys, plan.SortKey{Value: &plan.Field{Span: x.Span, Name: name}})
			}
			for _, agg := range level.By {
				sortKeys = append(sortKeys, plan.SortKey{Value: &plan.Field{Span: x.Span, Name: agg.Name}, Desc: true})
			}
			text, no := p.ordered(x.Span, sortKeys, "0")
			if no != nil {
				return "", no
			}
			lines = append(lines, text)
			if len(parent) > 0 {
				lines = append(lines, "dedup "+level.N+" "+strings.Join(parent, " "))
			} else {
				lines = append(lines, "head "+level.N)
			}
		}
		parent = append(parent, level.Of...)
	}
	if p.foreign() {
		p.note(x.Span, "result-shape", "SPL's stats computes every level's aggregation over the full combination of the levels' fields and dedup keeps the top rows per parent; top-nested computes each level's aggregation over its own partition.")
	}
	return strings.Join(lines, p.br()), nil
}
