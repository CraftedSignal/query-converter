package sigma

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// The correlation types that the plan says.
const (
	temporal        = "temporal"
	temporalOrdered = "temporal_ordered"
	eventCount      = "event_count"
	valueCount      = "value_count"
)

var timespan = regexp.MustCompile(`^[0-9]+[smhdw]$`)

// placeholderName is the rule name the writer gives to the rules of a
// sequence that have none.
var placeholderName = regexp.MustCompile(`^rule_[0-9]+$`)

// The operators of a correlation condition, in the order they are read.
var thresholds = []struct {
	key string
	op  plan.CmpOp
}{{"gt", plan.Gt}, {"gte", plan.Ge}, {"lt", plan.Lt}, {"lte", plan.Le}, {"eq", plan.Eq}}

// correlationRules is a file that is one correlation over rules of the same
// file.
type correlationRules struct {
	docs     []*document // the correlated rules, in the order of the correlation
	kind     string
	by       []string
	timespan string
	field    string     // the counted field of value_count
	aliases  [][]string // for each aliased group field, the field of each rule
	bounds   []plan.Expr
}

// fileCorrelation returns the correlation of a file that the plan can say: one
// correlation whose rules are all the other documents, plain event filters
// over one and the same data source.
func fileCorrelation(docs []*document) (*correlationRules, bool) {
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
		for _, key := range []string{keyName, "id"} {
			if e := d.find(key); e != nil {
				if _, twice := named[e.value.Value]; twice {
					return nil, false
				}
				named[e.value.Value] = d
			}
		}
	}
	if correlation == nil || rules == 0 || correlation.find(keyLogsource) != nil {
		return nil, false
	}
	var section map[string]any
	if correlation.find(keyCorrelation).value.Decode(&section) != nil {
		return nil, false
	}
	out := &correlationRules{}
	var names []string
	var condition map[string]any
	var aliases map[string]any
	for key, value := range section {
		ok := false
		switch key {
		case "type":
			out.kind, ok = value.(string)
		case "rules":
			names, ok = stringList(value)
		case "group-by":
			out.by, ok = stringList(value)
		case keyTimespan:
			out.timespan, ok = value.(string)
			ok = ok && timespan.MatchString(out.timespan)
		case "generate":
			ok = value == false
		case "aliases":
			aliases, ok = value.(map[string]any)
		case keyCondition:
			condition, ok = value.(map[string]any)
		}
		if !ok {
			return nil, false
		}
	}
	switch out.kind {
	case temporal, temporalOrdered:
		if condition != nil || rules < 2 {
			return nil, false
		}
	case eventCount, valueCount:
		if !out.readCondition(condition) {
			return nil, false
		}
	default:
		return nil, false
	}
	if out.timespan == "" || len(names) != rules {
		return nil, false
	}
	if aliases != nil && (out.kind != temporal && out.kind != temporalOrdered || !out.readAliases(aliases, names)) {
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

// readAliases takes the aliased group fields out of the shared ones: each
// rule joins them under a field of its own. An alias must name a field for
// every rule and be grouped by.
func (c *correlationRules) readAliases(aliases map[string]any, rules []string) bool {
	var shared []string
	used := 0
	for _, name := range c.by {
		value, aliased := aliases[name]
		if !aliased {
			shared = append(shared, name)
			continue
		}
		fields, ok := value.(map[string]any)
		if !ok || len(fields) != len(rules) {
			return false
		}
		column := make([]string, len(rules))
		for i, rule := range rules {
			if column[i], ok = fields[rule].(string); !ok || column[i] == "" {
				return false
			}
		}
		c.aliases = append(c.aliases, column)
		used++
	}
	c.by = shared
	return used == len(aliases)
}

// readCondition reads the bounds of a count, and the field of a value count.
func (c *correlationRules) readCondition(condition map[string]any) bool {
	known := 0
	for _, t := range thresholds {
		value, ok := condition[t.key]
		if !ok {
			continue
		}
		known++
		number, err := json.Marshal(value)
		if err != nil || !decimalInt.Match(number) {
			return false
		}
		c.bounds = append(c.bounds, &plan.Cmp{Op: t.op, L: &plan.Field{Name: plan.AggCount}, R: &plan.Lit{Kind: plan.Int, Text: string(number)}})
	}
	if c.kind == valueCount {
		field, ok := condition["field"].(string)
		if !ok || field == "" {
			return false
		}
		c.field = field
		known++
	}
	return len(c.bounds) > 0 && known == len(condition)
}

const keyTimespan = "timespan"

// plainRule says whether a rule is one event filter and nothing else.
func plainRule(d *document) bool {
	detection := d.find(keyDetection)
	if detection == nil || d.find(carriedKey) != nil || d.find(keyCorrelation) != nil || d.find("action") != nil {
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

// correlation reads a file that is one correlation. It reports false, having
// read nothing, when the plan would not say the same.
func (r *reader) correlation(docs []*document) bool {
	rules, ok := fileCorrelation(docs)
	if !ok {
		return false
	}
	before, beforeSource := *r.q, *r.q.Root.Source
	start, end := len(r.text), 0
	cover := func(span plan.Span) { start, end = min(start, span.Start), max(end, span.End) }
	var filters []plan.Expr
	var steps []plan.SeqStep
	for i, d := range rules.docs {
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
		filters = append(filters, filter.Cond)
		step := plan.SeqStep{Span: detection.span, Cond: filter.Cond}
		for _, column := range rules.aliases {
			step.By = append(step.By, column[i])
		}
		steps = append(steps, step)
	}
	sequence := rules.kind == temporal || rules.kind == temporalOrdered
	sourced := false
	var carried []*entry
	var window plan.Span
	for _, d := range docs {
		for i := range d.entries {
			e := &d.entries[i]
			switch {
			case e.name == keyDetection:
			case e.name == keyCorrelation:
				cover(e.span)
				window = e.span
			case e.name == keyFields:
				// The fields a rule lists do not change what is correlated.
				r.block(e.span, plan.Metadata, e.name)
			case e.name == carriedKey:
				carried = append(carried, e)
			case e.name == keyLogsource:
				// The other data sources are the same and lie inside the step.
				if !sourced {
					r.logsource(e)
					sourced = true
				}
			case e.name == keyName && placeholderName.MatchString(e.value.Value):
				r.q.Skipped = append(r.q.Skipped, e.span)
			default:
				r.metadata(e)
			}
		}
	}
	// Each data source after the first must lie inside the step.
	for _, d := range docs {
		if e := d.find(keyLogsource); e != nil && e.span != r.q.Root.Source.Span {
			cover(e.span)
		}
	}
	span := plan.Span{Start: start, End: end}
	if sequence {
		r.stage(&plan.Sequence{Span: span, Ordered: rules.kind == temporalOrdered, By: rules.by,
			MaxSpan: &plan.Lit{Kind: plan.Duration, Text: rules.timespan}, Steps: steps})
	} else {
		var keys []plan.Key
		for _, name := range rules.by {
			keys = append(keys, plan.Key{Name: name})
		}
		keys = append(keys, r.bucket(window, rules.timespan))
		agg := plan.Agg{Span: window, Name: plan.AggCount, Fn: plan.AggCount, Native: rules.kind}
		if rules.kind == valueCount {
			agg.Fn, agg.Args = plan.AggDCount, []plan.Expr{&plan.Field{Name: rules.field}}
		}
		r.stage(
			&plan.Filter{Span: span, Cond: plan.Simplify(plan.OrOf(filters...))},
			&plan.Aggregate{Span: span, Keys: keys, Aggs: []plan.Agg{agg}},
			&plan.Filter{Span: span, Cond: plan.AndOf(rules.bounds...)},
		)
	}
	for _, e := range carried {
		r.stage(r.carried(e)...)
	}
	return true
}
