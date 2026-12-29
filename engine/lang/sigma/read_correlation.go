package sigma

import (
	"encoding/json"
	"regexp"
	"strconv"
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
	valueSum        = "value_sum"
)

// Metric decimal expansion may add text to a short source. This bounds only
// that new text; the source and native parser budgets have their own owners.
const metricExpansionMinBytes = 1024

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
	result   string     // the generated result name of value_sum
	aliases  [][]string // for each aliased group field, the field of each rule
	bounds   []plan.Expr
}

// fileCorrelation returns the correlation of a file that the plan can say: one
// correlation whose rules are all the other documents, plain event filters
// over any data sources.
func fileCorrelation(docs []*document) (*correlationRules, bool) {
	// The writer's existing count lookup has no source text to expand.
	return fileCorrelationInput(docs, 0)
}

// fileCorrelationInput is the reader's lookup with the full source byte count
// available for exact metric-number expansion. A zero count retains the
// existing writer lookup's correlation profile.
func fileCorrelationInput(docs []*document, inputBytes int) (*correlationRules, bool) {
	var correlation *document
	named := map[string]*document{}
	rules := 0
	for _, d := range docs {
		if isCorrelation(d) || inputBytes > 0 && isValueSumCorrelation(d) {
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
			ok = value == false || loadsFalse(correlation.find(keyCorrelation).value, key)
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
	case valueSum:
		if inputBytes <= 0 || !out.readMetricCondition(correlation.find(keyCorrelation).value, inputBytes) {
			return nil, false
		}
	default:
		return nil, false
	}
	if out.timespan == "" || len(names) != rules {
		return nil, false
	}
	if aliases != nil {
		switch out.kind {
		case temporal, temporalOrdered:
			if !out.readAliases(aliases, names) {
				return nil, false
			}
		case eventCount:
			if !out.readIdentityAliases(aliases, names) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	used := map[*document]bool{}
	for _, name := range names {
		d := named[name]
		if d == nil || used[d] {
			return nil, false
		}
		used[d] = true
		out.docs = append(out.docs, d)
	}
	return out, true
}

// isValueSumCorrelation recognizes a metric whose identifying keys come from
// a merge. The shared classifier keeps its existing profile for other types.
func isValueSumCorrelation(d *document) bool {
	section := d.find(keyCorrelation)
	if section == nil || d.find(keyDetection) != nil {
		return false
	}
	mapping := resolve(section.value)
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	var values map[string]yaml.Node
	if mapping.Decode(&values) != nil {
		return false
	}
	kind, ok := values["type"]
	if !ok {
		return false
	}
	node := resolve(&kind)
	return node != nil && node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" && node.Value == valueSum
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

// readIdentityAliases admits only no-op event-count group aliases. readAliases
// validates the complete mapping shape and records one field vector per alias;
// matching each vector to its authored key lets this profile restore the full
// group order without retaining alias metadata in the plan.
func (c *correlationRules) readIdentityAliases(aliases map[string]any, rules []string) bool {
	groupBy := append([]string(nil), c.by...)
	if !c.readAliases(aliases, rules) {
		return false
	}
	aliasIndex := 0
	for _, key := range groupBy {
		if _, aliased := aliases[key]; !aliased {
			continue
		}
		if aliasIndex >= len(c.aliases) || len(c.aliases[aliasIndex]) != len(rules) {
			return false
		}
		for _, field := range c.aliases[aliasIndex] {
			if field != key {
				return false
			}
		}
		aliasIndex++
	}
	if aliasIndex != len(c.aliases) {
		return false
	}
	c.by = groupBy
	c.aliases = nil
	return true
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

// readMetricCondition selects the effective YAML nodes at both mapping levels.
// Decoding into nodes retains merge winners and scalar tags/text without using
// the rounded numeric values of the legacy decoded condition map.
func (c *correlationRules) readMetricCondition(section *yaml.Node, inputBytes int) bool {
	var sections map[string]yaml.Node
	if section.Decode(&sections) != nil {
		return false
	}
	condition, ok := sections[keyCondition]
	if !ok {
		return false
	}
	mapping := resolve(&condition)
	if mapping == nil || mapping.Kind != yaml.MappingNode || mapping.ShortTag() != "!!map" {
		return false
	}
	var values map[string]yaml.Node
	if mapping.Decode(&values) != nil || len(values) < 2 || len(values) > 3 {
		return false
	}
	field, ok := values["field"]
	if !ok {
		return false
	}
	f := resolve(&field)
	if f == nil || f.Kind != yaml.ScalarNode || f.ShortTag() != "!!str" || f.Value == "" {
		return false
	}
	c.field, c.result = f.Value, c.metricResultName()
	known := 1
	bound := func(node yaml.Node, op plan.CmpOp, negated bool) bool {
		number, ok := metricNumberLit(resolve(&node), inputBytes)
		if !ok {
			return false
		}
		var comparison plan.Expr = &plan.Cmp{Op: op, L: &plan.Field{Name: c.result}, R: number}
		if negated {
			comparison = &plan.Not{X: comparison}
		}
		c.bounds = append(c.bounds, comparison)
		known++
		return true
	}
	for _, t := range thresholds {
		if node, exists := values[t.key]; exists && !bound(node, t.op, false) {
			return false
		}
	}
	if node, exists := values["neq"]; exists && !bound(node, plan.Eq, true) {
		return false
	}
	return len(c.bounds) >= 1 && len(c.bounds) <= 2 && known == len(values)
}

// metricResultName is the one owner of the alias used by the sum and all its
// bounds. Group keys are authored output columns and must keep their names.
func (c *correlationRules) metricResultName() string {
	used := make(map[string]bool, len(c.by))
	for _, name := range c.by {
		used[name] = true
	}
	return metricResultName(used)
}

func metricResultName(used map[string]bool) string {
	name := plan.AggSum
	for suffix := 1; used[name]; suffix++ {
		name = plan.AggSum + strconv.Itoa(suffix)
	}
	return name
}

var metricDecimalFloat = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// metricNumberLit reuses the scalar literal owner for integer values. A typed
// Float gets exact decimal spelling before either writer sees it, avoiding a
// writer's float64 exponent fallback and retaining an integral Float as .0.
func metricNumberLit(node *yaml.Node, inputBytes int) (*plan.Lit, bool) {
	if node == nil || node.Kind != yaml.ScalarNode {
		return nil, false
	}
	switch node.ShortTag() {
	case "!!int":
		return numberLit(node, plan.Span{})
	case "!!float":
	default:
		return nil, false
	}
	text := strings.ReplaceAll(node.Value, "_", "")
	if !metricDecimalFloat.MatchString(text) {
		return nil, false
	}
	exponent := 0
	if at := strings.IndexAny(text, "eE"); at >= 0 {
		var err error
		exponent, err = strconv.Atoi(text[at+1:])
		if err != nil {
			return nil, false
		}
		text = text[:at]
	}
	sign := ""
	if text[0] == '-' {
		sign, text = "-", text[1:]
	} else if text[0] == '+' {
		text = text[1:]
	}
	whole := len(text)
	if dot := strings.IndexByte(text, '.'); dot >= 0 {
		whole = dot
		text = text[:dot] + text[dot+1:]
	}
	// Adding a nonnegative digit count cannot underflow. Check the possible
	// positive overflow before forming the new decimal-point position.
	if exponent > 0 && whole > int(^uint(0)>>1)-exponent {
		return nil, false
	}
	point := whole + exponent
	budget := max(inputBytes, metricExpansionMinBytes)
	available := budget - len(sign)
	var length, padding int
	switch {
	case point <= 0:
		if len(text) > available-2 {
			return nil, false
		}
		// Compare before negating point, which may be the minimum int.
		if point < -(available - 2 - len(text)) {
			return nil, false
		}
		padding = -point
		length = len(sign) + 2 + padding + len(text)
	case point >= len(text):
		if point > available-2 {
			return nil, false
		}
		padding = point - len(text)
		length = len(sign) + point + 2 // includes Float's .0 suffix
	default:
		if len(text) > available-1 {
			return nil, false
		}
		length = len(sign) + len(text) + 1
	}
	// Every allocation of zero padding or expanded text follows the checked
	// final-length calculation, including sign, point and Float suffix.
	var decimal strings.Builder
	decimal.Grow(length)
	decimal.WriteString(sign)
	switch {
	case point <= 0:
		decimal.WriteString("0.")
		decimal.WriteString(strings.Repeat("0", padding))
		decimal.WriteString(text)
	case point >= len(text):
		decimal.WriteString(text)
		decimal.WriteString(strings.Repeat("0", padding))
		decimal.WriteString(".0")
	default:
		decimal.WriteString(text[:point])
		decimal.WriteByte('.')
		decimal.WriteString(text[point:])
	}
	copy := *node
	copy.Value = decimal.String()
	return numberLit(&copy, plan.Span{})
}

const keyTimespan = "timespan"

// plainRule says whether a rule is one event filter and nothing else.
func plainRule(d *document) bool {
	detection := d.find(keyDetection)
	if detection == nil || d.find(carriedKey) != nil || d.find(keyCorrelation) != nil || d.find(keyAction) != nil {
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
	rules, ok := fileCorrelationInput(docs, len(r.text))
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
				r.dataSource(e)
			case e.name == keyName && placeholderName.MatchString(e.value.Value):
				r.q.Skipped = append(r.q.Skipped, e.span)
			default:
				r.metadata(e)
			}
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
		} else if rules.kind == valueSum {
			agg.Name, agg.Fn, agg.Args = rules.result, plan.AggSum, []plan.Expr{&plan.Field{Name: rules.field}}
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
