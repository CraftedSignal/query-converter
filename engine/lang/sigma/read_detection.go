package sigma

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

const whatUnused = "unused-selection"

// selection is one search identifier of a detection section.
type selection struct {
	entry
	duplicate bool
	used      bool
	truth     *plan.Truth
}

// detector reads the detection section of one rule.
type detector struct {
	*reader
	selections []*selection
	byName     map[string]*selection
}

// detection reads the section into one filter step, more when it also
// aggregates. It returns false when there is no condition or the condition is
// not finished.
func (r *reader) detection(e *entry) ([]plan.Stage, bool) {
	m := resolve(e.value)
	if m.Kind != yaml.MappingNode {
		return nil, false
	}
	d := &detector{reader: r, byName: map[string]*selection{}}
	var condition *yaml.Node
	var timeframe *entry
	doubled := false
	for _, item := range r.entries(m, e.span) {
		switch item.name {
		case keyCondition:
			doubled = doubled || condition != nil
			condition = resolve(item.value)
		case keyTimeframe:
			doubled = doubled || timeframe != nil
			timeframe = &item
		default:
			if have := d.byName[item.name]; have != nil {
				have.duplicate = true
				have.span.End = item.span.End
				continue
			}
			s := &selection{entry: item}
			d.byName[item.name] = s
			d.selections = append(d.selections, s)
		}
	}
	texts, ok := conditionTexts(condition)
	if !ok {
		return nil, false
	}
	if doubled {
		return []plan.Stage{r.opaque(e.span, plan.Unreadable, whatDuplicateKey)}, true
	}
	truth, aggregation, state := d.conditions(texts)
	switch state {
	case conditionUnfinished:
		return nil, false
	case conditionUnreadable:
		return []plan.Stage{r.opaque(e.span, plan.Unreadable, keyCondition)}, true
	}
	stages := []plan.Stage{&plan.Filter{Span: e.span, Cond: plan.Simplify(truth.T)}}
	if aggregation != "" {
		stages = append(stages, d.aggregate(e.span, aggregation)...)
		// A selection the aggregation names is part of its text.
		for _, word := range words(aggregation) {
			if s := d.byName[word]; s != nil {
				s.used = true
			}
		}
	}
	if timeframe != nil {
		stages = d.window(e.span, timeframe, stages, aggregation != "")
	}
	for _, s := range d.selections {
		if !s.used {
			r.block(s.span, plan.NoEffect, whatUnused)
		}
	}
	return stages, true
}

// conditionTexts returns the condition or the list of conditions.
func conditionTexts(n *yaml.Node) ([]string, bool) {
	if n == nil {
		return nil, false
	}
	items := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		items = n.Content
	}
	var out []string
	for _, item := range items {
		item = resolve(item)
		if item.Kind != yaml.ScalarNode || item.ShortTag() == "!!null" || strings.TrimSpace(item.Value) == "" {
			return nil, false
		}
		out = append(out, item.Value)
	}
	return out, len(out) > 0
}

// selected reads a selection once and marks it used.
func (d *detector) selected(s *selection) plan.Truth {
	s.used = true
	if s.truth == nil {
		var t plan.Truth
		if s.duplicate {
			t = d.kept(s.span, plan.Unreadable, whatDuplicateKey)
		} else {
			t = d.search(s.value, s.span, true)
		}
		s.truth = &t
	}
	return *s.truth
}

// kept is a test that stays text.
func (d *detector) kept(span plan.Span, reason plan.Reason, what string) plan.Truth {
	return plan.Known(&plan.OpaqueExpr{Span: span, Lang: plan.Sigma, Text: d.slice(span), Reason: reason, What: what})
}

// search reads the value of a search identifier: a mapping is all of its
// entries, a list is any of its items and a scalar is a keyword.
func (d *detector) search(n *yaml.Node, span plan.Span, top bool) plan.Truth {
	n = resolve(n)
	switch n.Kind {
	case yaml.MappingNode:
		if len(n.Content) == 0 {
			break
		}
		entries := d.entries(n, span)
		seen := map[string]bool{}
		for _, item := range entries {
			if seen[item.name] {
				return d.kept(span, plan.Unreadable, whatDuplicateKey)
			}
			seen[item.name] = true
		}
		items := make([]plan.Truth, len(entries))
		for i, item := range entries {
			items[i] = d.field(item)
		}
		return plan.TAnd(items...)
	case yaml.SequenceNode:
		if len(n.Content) == 0 || !top {
			break
		}
		spans := d.items(n, span)
		var items []plan.Truth
		var keywords []*yaml.Node
		var keywordSpans []plan.Span
		for i, item := range n.Content {
			if item = resolve(item); item.Kind == yaml.ScalarNode {
				keywords, keywordSpans = append(keywords, item), append(keywordSpans, spans[i])
				continue
			}
			items = append(items, d.search(item, spans[i], false))
		}
		if len(keywords) > 0 {
			items = append(items, d.values(fieldSpec{}, keywords, keywordSpans, span))
		}
		return plan.TOr(items...)
	case yaml.ScalarNode:
		if n.ShortTag() == "!!null" {
			break
		}
		return d.values(fieldSpec{}, []*yaml.Node{n}, []plan.Span{span}, span)
	}
	return d.kept(span, plan.Unreadable, whatNested)
}

// window applies a time frame. It is the time bucket of an aggregation; with
// no aggregation it changes no event match and is metadata. A near condition
// or an aggregation that stays text already holds it.
func (d *detector) window(span plan.Span, timeframe *entry, stages []plan.Stage, aggregated bool) []plan.Stage {
	if !aggregated {
		d.block(timeframe.span, plan.Metadata, keyTimeframe)
		return stages
	}
	for _, st := range stages {
		agg, ok := st.(*plan.Aggregate)
		if !ok {
			continue
		}
		value := resolve(timeframe.value)
		if !timespan.MatchString(value.Value) {
			return append(stages, d.opaque(span, plan.NotMapped, keyTimeframe))
		}
		agg.Keys = append(agg.Keys, d.bucket(timeframe.span, value.Value))
	}
	return stages
}

// timeKey is the name of the time bucket of an aggregation.
const timeKey = "_time"

// bucket makes the key that splits an aggregation into fixed time windows.
func (r *reader) bucket(span plan.Span, size string) plan.Key {
	r.assume(span, "The timeframe is read as fixed windows of that length.")
	return plan.Key{Span: span, Name: timeKey, Value: &plan.Call{Span: span, Fn: plan.FnBin, Native: keyTimeframe, Lang: plan.Sigma,
		Args: []plan.Expr{&plan.EventTime{Span: span}, &plan.Lit{Span: span, Kind: plan.Duration, Text: size}}}}
}
