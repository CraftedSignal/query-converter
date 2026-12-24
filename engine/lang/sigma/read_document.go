package sigma

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// The top-level keys of a rule that are not metadata.
const (
	keyLogsource   = "logsource"
	keyDetection   = "detection"
	keyFields      = "fields"
	keyCorrelation = "correlation"
	keyCondition   = "condition"
	keyTimeframe   = "timeframe"
	keyTitle       = "title"
	keyName        = "name"
	keyAction      = "action"
	actionGlobal   = "global"
)

// The What names of kept text.
const (
	whatCorrelation  = "correlation"
	whatDocument     = "document"
	whatDuplicateKey = "duplicate-key"
	whatGlobal       = "action:global"
)

// ruleParts are the parts of a rule document before they are ordered.
type ruleParts struct {
	detection, correlation, project, carried []plan.Stage
}

// documents reads the file. It returns false when the file is a draft.
func (r *reader) documents(docs []*document) bool {
	for _, d := range docs {
		r.flowPunctuation(d)
	}
	first := docs[0]
	if action := first.find(keyAction); action != nil && action.value.Value == actionGlobal {
		if r.collection(docs) {
			return true
		}
		r.stage(r.opaque(plan.Span{Start: first.span.Start, End: docs[len(docs)-1].span.End}, plan.NotMapped, whatGlobal))
		return true
	}
	if r.correlation(docs) {
		return true
	}
	rest := docs
	if !isCorrelation(first) {
		if !r.rule(first) {
			return false
		}
		rest = docs[1:]
	}
	if len(rest) > 0 && len(rest) < len(docs) && furtherRules(rest) {
		// Each is a query of its own.
		r.block(plan.Span{Start: rest[0].span.Start, End: rest[len(rest)-1].span.End}, plan.NotMapped, plan.WhatStatement)
		return true
	}
	for _, d := range rest {
		if isCorrelation(d) {
			r.stage(r.opaque(d.span, plan.NotMapped, whatCorrelation))
		} else {
			r.block(d.span, plan.NotMapped, whatDocument)
		}
	}
	return true
}

// collection reads a rule collection: the document with "action: global" is
// merged into every document after it, each of which is a rule, and a match of
// any rule is a match. It reports false, having read nothing, when one of the
// rules is more than an event filter.
func (r *reader) collection(docs []*document) bool {
	global, rest := docs[0], docs[1:]
	if len(rest) == 0 {
		return false
	}
	for _, d := range rest {
		if d.find(keyAction) != nil || d.find(carriedKey) != nil || d.find(keyCorrelation) != nil {
			return false
		}
	}
	if global.find(carriedKey) != nil || global.find(keyCorrelation) != nil {
		return false
	}
	before, beforeSource := *r.q, *r.q.Root.Source
	undo := func() bool {
		*r.q, *r.q.Root.Source = before, beforeSource
		return false
	}
	var filters []plan.Expr
	var unused []*selection
	used := map[int]bool{}
	for _, d := range rest {
		var items []entry
		var section *entry
		for _, doc := range []*document{global, d} {
			e := doc.find(keyDetection)
			if e == nil {
				continue
			}
			m := resolve(e.value)
			if m.Kind != yaml.MappingNode {
				return undo()
			}
			section = e
			own := r.entries(m, e.span)
			// A key of the rule replaces the same key of the global document.
			items = slices.DeleteFunc(items, func(have entry) bool {
				replaced := slices.ContainsFunc(own, func(e entry) bool { return e.name == have.name })
				if replaced {
					unused = append(unused, &selection{entry: have})
				}
				return replaced
			})
			items = append(items, own...)
		}
		if section == nil {
			return undo()
		}
		stages, idle, ok := r.detect(section, items)
		if !ok || len(stages) != 1 {
			return undo()
		}
		filter, plain := stages[0].(*plan.Filter)
		if !plain {
			return undo()
		}
		filters = append(filters, filter.Cond)
		unused = append(unused, idle...)
		for _, item := range items {
			if item.name != keyCondition && item.name != keyTimeframe && !slices.ContainsFunc(idle, func(s *selection) bool { return s.span == item.span }) {
				used[item.span.Start] = true
			}
		}
	}
	// The step stands for every detection section, the global one too.
	var span plan.Span
	for _, d := range docs {
		if e := d.find(keyDetection); e != nil {
			if span.Empty() {
				span = e.span
			}
			span.End = max(span.End, e.span.End)
		}
	}
	for _, s := range unused {
		if !used[s.span.Start] {
			used[s.span.Start] = true
			r.block(s.span, plan.NoEffect, whatUnused)
		}
	}
	var project []plan.Stage
	for _, d := range docs {
		for i := range d.entries {
			switch e := &d.entries[i]; {
			case e.name == keyDetection:
			case e.name == keyAction:
				r.q.Skipped = append(r.q.Skipped, e.span)
			case e.name == keyLogsource:
				r.dataSource(e)
			case e.name == keyFields && d == global:
				project = r.fields(e)
			default:
				r.metadata(e)
			}
		}
	}
	r.stage(&plan.Filter{Span: span, Cond: plan.Simplify(plan.OrOf(filters...))})
	r.stage(project...)
	return true
}

// dataSource reads the log source of one of several rules that are read as
// one query: the first is the source of the plan, a different one is kept
// beside it.
func (r *reader) dataSource(e *entry) {
	src := r.q.Root.Source
	origin := src.Origin
	if emptyMapping(resolve(e.value)) && !src.Span.Empty() {
		r.q.Skipped = append(r.q.Skipped, e.span)
		return
	}
	if origin == nil {
		// An empty log source before this one says nothing.
		if !src.Span.Empty() {
			r.q.Skipped = append(r.q.Skipped, src.Span)
		}
		r.logsource(e)
		return
	}
	if sameText(origin.Text, r.slice(e.span)) {
		r.q.Skipped = append(r.q.Skipped, e.span)
		return
	}
	r.block(e.span, plan.DataSource, "")
	r.assume(e.span, "The rules read different data sources; the search must cover all of them. Each is kept beside the query.")
}

// sameText compares two parts of a rule without their layout.
func sameText(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

// isCorrelation says whether a document is a correlation rule.
func isCorrelation(d *document) bool {
	c := d.find(keyCorrelation)
	return c != nil && d.find(keyDetection) == nil && describesCorrelation(c.value)
}

// describesCorrelation tells a correlation section from a note under the same
// key.
func describesCorrelation(n *yaml.Node) bool {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if key := n.Content[i].Value; key == "type" || key == "rules" {
			return true
		}
	}
	return false
}

// furtherRules says whether every document is a rule that can be read on its
// own.
func furtherRules(docs []*document) bool {
	for _, d := range docs {
		detection := d.find(keyDetection)
		if detection == nil || isCorrelation(d) {
			return false
		}
		m := resolve(detection.value)
		if m.Kind != yaml.MappingNode {
			return false
		}
		finished := false
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value != keyCondition {
				continue
			}
			texts, ok := conditionTexts(resolve(m.Content[i+1]))
			finished = ok
			for _, text := range texts {
				last := words(text)
				if len(last) == 0 {
					return false
				}
				switch strings.ToLower(last[len(last)-1]) {
				case "and", "or", "not", "of", "(", "|":
					finished = false
				}
				if strings.Count(text, "(") > strings.Count(text, ")") {
					finished = false
				}
			}
		}
		if !finished {
			return false
		}
	}
	return true
}

// rule reads a rule document. It returns false when the document has no
// detection mapping with a condition, or a condition that is not finished.
func (r *reader) rule(d *document) bool {
	detection := d.find(keyDetection)
	if detection == nil {
		return false
	}
	var parts ruleParts
	seen := map[string]bool{}
	for i := range d.entries {
		e := &d.entries[i]
		switch e.name {
		case keyLogsource, keyDetection, keyFields, carriedKey:
			if seen[e.name] {
				parts.carried = append(parts.carried, r.opaque(e.span, plan.Unreadable, whatDuplicateKey))
				continue
			}
			seen[e.name] = true
		}
		switch {
		case e.name == keyLogsource:
			r.logsource(e)
		case e.name == keyDetection:
			stages, ok := r.detection(e)
			if !ok {
				return false
			}
			parts.detection = stages
		case e.name == keyFields:
			parts.project = r.fields(e)
		case e.name == carriedKey:
			parts.carried = append(parts.carried, r.carried(e)...)
		case e.name == keyCorrelation && describesCorrelation(e.value):
			parts.correlation = append(parts.correlation, r.opaque(e.span, plan.NotMapped, whatCorrelation))
		default:
			r.metadata(e)
		}
	}
	r.stage(parts.detection...)
	r.stage(parts.correlation...)
	r.stage(parts.project...)
	r.stage(parts.carried...)
	return true
}

// fillerTitle is the title the writer puts on a rule that has none.
const fillerTitle = "Converted query"

// metadata keeps a top-level key beside the query. The writer's filler title
// says nothing and is skipped.
func (r *reader) metadata(e *entry) {
	if e.name == keyTitle && resolve(e.value).Value == fillerTitle {
		r.q.Skipped = append(r.q.Skipped, e.span)
		return
	}
	r.block(e.span, plan.Metadata, e.name)
}

// logsource makes the data source of the rule. An empty one is the
// converter's own placeholder.
func (r *reader) logsource(e *entry) {
	src := r.q.Root.Source
	src.Span = e.span
	n := resolve(e.value)
	if emptyMapping(n) {
		return
	}
	src.Kind = plan.SourceNamed
	src.Origin = r.opaque(e.span, plan.DataSource, "")
}

// emptyMapping says whether a value is a mapping with nothing in it, or none
// at all.
func emptyMapping(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && len(n.Content) == 0 || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// fields reads the output columns.
func (r *reader) fields(e *entry) []plan.Stage {
	n := resolve(e.value)
	if n.Kind == yaml.SequenceNode && len(n.Content) == 0 || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		r.block(e.span, plan.Metadata, e.name)
		return nil
	}
	unreadable := []plan.Stage{r.opaque(e.span, plan.Unreadable, keyFields)}
	if n.Kind != yaml.SequenceNode {
		return unreadable
	}
	project := &plan.Project{Span: e.span, Mode: plan.Keep}
	spans := r.items(n, e.span)
	for i, item := range n.Content {
		item = resolve(item)
		if item.Kind != yaml.ScalarNode || item.ShortTag() == "!!null" || item.Value == "" {
			return unreadable
		}
		project.Cols = append(project.Cols, plan.Col{Span: spans[i], Name: item.Value})
	}
	return []plan.Stage{project}
}
