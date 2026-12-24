package sigma

import (
	"slices"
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
	stages, unused, ok := r.detect(e, r.entries(m, e.span))
	for _, s := range unused {
		r.block(s.span, plan.NoEffect, whatUnused)
	}
	return stages, ok
}

// detect reads the entries of a detection section, and names the searches
// that nothing uses.
func (r *reader) detect(e *entry, items []entry) (stages []plan.Stage, unused []*selection, ok bool) {
	d := &detector{reader: r, byName: map[string]*selection{}}
	var condition *yaml.Node
	var conditionSpan plan.Span
	var timeframe *entry
	doubled := false
	for _, item := range items {
		switch item.name {
		case keyCondition:
			doubled = doubled || condition != nil
			condition = resolve(item.value)
			conditionSpan = item.span
		case keyTimeframe:
			doubled = doubled || timeframe != nil
			timeframe = &item
		default:
			r.loadedKey(item.key, item.span, "search name")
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
		return nil, nil, false
	}
	if doubled {
		return []plan.Stage{r.opaque(e.span, plan.Unreadable, whatDuplicateKey)}, nil, true
	}
	truth, aggregation, state := d.conditions(texts)
	switch state {
	case conditionUnfinished:
		return nil, nil, false
	case conditionUnreadable:
		return []plan.Stage{r.opaque(e.span, plan.Unreadable, keyCondition)}, nil, true
	}
	filter := plan.Simplify(truth.T)
	stages = []plan.Stage{&plan.Filter{Span: e.span, Cond: filter}}
	var unread *plan.Opaque
	if sequence, ok := d.near(e.span, filter, aggregation, timeframe); ok {
		stages, aggregation, timeframe = []plan.Stage{sequence}, "", nil
	} else if aggregation != "" {
		span := d.aggregationSpan(e, conditionSpan, condition)
		var steps []plan.Stage
		steps, unread = d.aggregate(span, aggregation, timeframe != nil)
		stages = append(stages, steps...)
	}
	if timeframe != nil {
		stages = d.window(*timeframe, stages, unread)
	}
	if unread != nil {
		// A selection only the aggregation names is part of what is not read.
		named := words(aggregation)
		for _, s := range d.selections {
			if !s.used && slices.Contains(named, s.name) {
				s.used = true
				stages = append(stages, d.opaque(s.span, unread.Reason, unread.What))
			}
		}
	}
	for _, s := range d.selections {
		if !s.used {
			unused = append(unused, s)
		}
	}
	return stages, unused, true
}

// near reads "near a and b" of the first Sigma version: an event of each
// named search, in any order, within the time frame of the events the
// condition selects. Any other form stays unread.
func (d *detector) near(span plan.Span, first plan.Expr, aggregation string, timeframe *entry) (*plan.Sequence, bool) {
	list := words(aggregation)
	if len(list) < 2 || len(list)%2 != 0 || !strings.EqualFold(list[0], whatNear) {
		return nil, false
	}
	sequence := &plan.Sequence{Span: span, Steps: []plan.SeqStep{{Span: span, Cond: first}}}
	var named []*selection
	for i := 1; i < len(list); i += 2 {
		s := d.byName[list[i]]
		if s == nil || i+1 < len(list) && !strings.EqualFold(list[i+1], "and") {
			return nil, false
		}
		named = append(named, s)
	}
	if timeframe != nil {
		value := resolve(timeframe.value)
		if !timespan.MatchString(value.Value) {
			return nil, false
		}
		sequence.MaxSpan = &plan.Lit{Span: timeframe.span, Kind: plan.Duration, Text: value.Value}
	}
	for _, s := range named {
		sequence.Steps = append(sequence.Steps, plan.SeqStep{Span: s.span, Cond: plan.Simplify(d.selected(s).T)})
	}
	return sequence, true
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
		entries := d.loadedKeys(d.entries(n, span))
		seen := map[string]bool{}
		for _, item := range entries {
			if seen[item.name] {
				return d.kept(span, plan.Unreadable, whatDuplicateKey)
			}
			seen[item.name] = true
		}
		items := make([]plan.Truth, len(entries))
		for i, item := range entries {
			if item.name == keywordEntry {
				items[i] = d.keywords(item)
				continue
			}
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
	if n.Kind != yaml.AliasNode && len(n.Content) == 0 && (n.Kind != yaml.ScalarNode || n.ShortTag() == "!!null") {
		return d.kept(span, plan.Unreadable, whatNoSearch)
	}
	return d.kept(span, plan.Unreadable, whatNested)
}

// aggregationSpan is the part of the condition from its "|" on. Where the "|"
// is not written as itself it is the whole detection.
func (d *detector) aggregationSpan(e *entry, item plan.Span, condition *yaml.Node) plan.Span {
	if condition.Kind != yaml.ScalarNode {
		return e.span
	}
	from := d.afterProperties(d.offset(condition))
	to := item.End
	switch {
	case condition.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		// The header of a block scalar holds a "|" of its own.
		from = d.lineEnd(from)
	case condition.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0:
		to = closingQuote(d.text, from, d.text[from]) - 1
	}
	if from < item.Start || from > to || to > item.End {
		return e.span
	}
	pipe := strings.IndexByte(d.text[from:to], '|')
	if pipe < 0 {
		return e.span
	}
	start := from + pipe
	return plan.Span{Start: start, End: d.contentEnd(start, to)}
}

// window applies a time frame. It is the time bucket of an aggregation; with
// no aggregation it changes no event match and is metadata. Beside an
// aggregation nobody read it is kept as that is.
func (d *detector) window(timeframe entry, stages []plan.Stage, unread *plan.Opaque) []plan.Stage {
	if unread != nil {
		return append(stages, d.opaque(timeframe.span, unread.Reason, keyTimeframe))
	}
	for _, st := range stages {
		agg, ok := st.(*plan.Aggregate)
		if !ok {
			continue
		}
		value := resolve(timeframe.value)
		if !timespan.MatchString(value.Value) {
			return append(stages, d.opaque(timeframe.span, plan.NotMapped, keyTimeframe))
		}
		agg.Keys = append(agg.Keys, d.bucket(timeframe.span, value.Value))
		return stages
	}
	d.block(timeframe.span, plan.Metadata, keyTimeframe)
	return stages
}

// bucket makes the key that splits an aggregation into fixed time windows.
func (r *reader) bucket(span plan.Span, size string) plan.Key {
	r.assume(span, "The timeframe is read as fixed windows of that length.")
	return plan.Key{Span: span, Name: plan.TimeName, Value: &plan.Call{Span: span, Fn: plan.FnBin, Native: keyTimeframe, Lang: plan.Sigma,
		Args: []plan.Expr{&plan.EventTime{Span: span}, &plan.Lit{Span: span, Kind: plan.Duration, Text: size}}}}
}
