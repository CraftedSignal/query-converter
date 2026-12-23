package sigma

import (
	"reflect"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// The correlation types that a sequence says exactly.
const (
	temporal        = "temporal"
	temporalOrdered = "temporal_ordered"
)

var timespan = regexp.MustCompile(`^[0-9]+[smhdw]$`)

// correlationRules is a file that is one temporal correlation over rules of
// the same file.
type correlationRules struct {
	docs     []*document // the correlated rules, in the order of the correlation
	ordered  bool
	by       []string
	timespan string
}

// temporalRules returns the correlation of a file that a sequence can say: one
// temporal correlation whose rules are all the other documents, plain event
// filters over one and the same data source.
func temporalRules(docs []*document) (*correlationRules, bool) {
	var correlation *document
	named := map[string]*document{}
	rules := 0
	for _, d := range docs {
		if isCorrelation(d) {
			if correlation != nil {
				return nil, false
			}
			correlation = d
			continue
		}
		if !plainRule(d) {
			return nil, false
		}
		rules++
		for _, key := range []string{"name", "id"} {
			if e := d.find(key); e != nil {
				if _, twice := named[e.value.Value]; twice {
					return nil, false
				}
				named[e.value.Value] = d
			}
		}
	}
	if correlation == nil || rules < 2 || correlation.find(keyLogsource) != nil || correlation.find(keyFields) != nil || correlation.find(carriedKey) != nil {
		return nil, false
	}
	var section map[string]any
	if correlation.find(keyCorrelation).value.Decode(&section) != nil {
		return nil, false
	}
	out := &correlationRules{}
	var names []string
	for key, value := range section {
		ok := false
		switch key {
		case "type":
			out.ordered = value == temporalOrdered
			ok = value == temporal || value == temporalOrdered
		case "rules":
			names, ok = stringList(value)
		case "group-by":
			out.by, ok = stringList(value)
		case "timespan":
			out.timespan, ok = value.(string)
			ok = ok && timespan.MatchString(out.timespan)
		case "generate":
			ok = value == false
		}
		if !ok {
			return nil, false
		}
	}
	if section["type"] == nil || out.timespan == "" || len(names) != rules {
		return nil, false
	}
	used := map[*document]bool{}
	for _, name := range names {
		d := named[name]
		if d == nil || used[d] {
			return nil, false
		}
		used[d] = true
		out.docs = append(out.docs, d)
		if !reflect.DeepEqual(decodedSource(d), decodedSource(out.docs[0])) {
			return nil, false
		}
	}
	return out, true
}

// plainRule says whether a rule is one event filter and nothing else.
func plainRule(d *document) bool {
	detection := d.find(keyDetection)
	if detection == nil || d.find(keyFields) != nil || d.find(carriedKey) != nil || d.find(keyCorrelation) != nil || d.find("action") != nil {
		return false
	}
	m := resolve(detection.value)
	if m.Kind != yaml.MappingNode {
		return false
	}
	condition := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		switch m.Content[i].Value {
		case keyTimeframe:
			return false
		case keyCondition:
			texts, ok := conditionTexts(resolve(m.Content[i+1]))
			if !ok || strings.Contains(strings.Join(texts, " "), "|") {
				return false
			}
			condition = true
		}
	}
	return condition
}

func decodedSource(d *document) any {
	var out any
	if e := d.find(keyLogsource); e != nil && e.value.Decode(&out) != nil {
		return nil
	}
	return out
}

// stringList accepts a string or a list of strings.
func stringList(value any) ([]string, bool) {
	if s, ok := value.(string); ok {
		return []string{s}, true
	}
	list, ok := value.([]any)
	out := make([]string, len(list))
	for i, item := range list {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, ok && len(out) > 0
}

// sequence reads a file that is one temporal correlation as a sequence step.
// It reports false, having read nothing, when a sequence would not say the
// same.
func (r *reader) sequence(docs []*document) bool {
	rules, ok := temporalRules(docs)
	if !ok {
		return false
	}
	before := *r.q
	beforeSource := *r.q.Root.Source
	seq := &plan.Sequence{Ordered: rules.ordered, By: rules.by, MaxSpan: &plan.Lit{Kind: plan.Duration, Text: rules.timespan}}
	start, end := len(r.text), 0
	cover := func(span plan.Span) { start, end = min(start, span.Start), max(end, span.End) }
	for _, d := range rules.docs {
		detection := d.find(keyDetection)
		stages, ok := r.detection(detection)
		filter, plain := (*plan.Filter)(nil), false
		if ok && len(stages) == 1 {
			filter, plain = stages[0].(*plan.Filter)
		}
		if !plain {
			*r.q, *r.q.Root.Source = before, beforeSource
			return false
		}
		cover(detection.span)
		seq.Steps = append(seq.Steps, plan.SeqStep{Span: detection.span, Cond: filter.Cond})
	}
	sourced := false
	for _, d := range docs {
		for i := range d.entries {
			e := &d.entries[i]
			switch {
			case e.name == keyDetection:
			case e.name == keyCorrelation:
				cover(e.span)
			case e.name == keyLogsource:
				// The other data sources are the same and lie inside the step.
				if !sourced {
					r.logsource(e)
					sourced = true
				}
			default:
				r.block(e.span, plan.Metadata, e.name)
			}
		}
	}
	// Each data source after the first must lie inside the step.
	for _, d := range docs {
		if e := d.find(keyLogsource); e != nil && e.span != r.q.Root.Source.Span {
			cover(e.span)
		}
	}
	seq.Span = plan.Span{Start: start, End: end}
	r.stage(seq)
	return true
}
