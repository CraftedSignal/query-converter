package sigma

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// unit is a piece of the document with the source position it had.
type unit struct {
	at   int
	text string
}

func sortUnits(units []unit) {
	sort.SliceStable(units, func(i, j int) bool { return units[i].at < units[j].at })
}

func sortCarried(c []plan.Carried) {
	sort.SliceStable(c, func(i, j int) bool { return c[i].Span.Start < c[j].Span.Start })
}

// ruleMeta are the parts of Sigma rules that the plan holds beside its steps.
type ruleMeta struct {
	top, inDetection, documents []*plan.Opaque
	logsource                   *plan.Opaque
	sources                     []*plan.Opaque // further log sources of rules read as one
	carried                     []*plan.Opaque // carriers of a Sigma rule
	empty                       []*plan.Opaque // an empty carried list
}

func sortMeta(q *plan.Query) ruleMeta {
	var m ruleMeta
	if o := q.Root.Source.Origin; o != nil && o.Lang == plan.Sigma && o.Reason != plan.Unreadable {
		m.logsource = o
	}
	for _, block := range q.Blocks {
		if block.Lang != plan.Sigma || block.Reason == plan.Comment || block.Reason == plan.Unreadable {
			continue // the skeleton carries these
		}
		switch {
		case block.Carrier && q.Lang == plan.Sigma:
			m.carried = append(m.carried, block)
		case block.Reason == plan.DataSource && m.logsource == nil:
			m.logsource = block
		case block.Reason == plan.DataSource && !block.Carrier:
			m.sources = append(m.sources, block)
		case block.What == keyTimeframe || block.What == whatUnused:
			m.inDetection = append(m.inDetection, block)
		case block.What == whatDocument || block.What == plan.WhatStatement:
			m.documents = append(m.documents, block)
		case block.What == carriedKey:
			m.empty = append(m.empty, block)
		default:
			m.top = append(m.top, block)
		}
	}
	return m
}

// singleRuleMetadata keeps only fragments that can be emitted as one safe,
// unique top-level block mapping. Rejected fragments remain opaque carriers.
func singleRuleMetadata(blocks []*plan.Opaque, reserved map[string]bool) (native, carried []*plan.Opaque, titled bool) {
	seen := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		key, ok := singleRuleMetadataKey(block)
		if !ok || reserved[key] || seen[key] {
			carried = append(carried, block)
			continue
		}
		seen[key] = true
		native = append(native, block)
		titled = titled || key == keyTitle
	}
	return native, carried, titled
}

const (
	metadataScaffoldBefore = "x-craftedsignal-metadata-before"
	metadataScaffoldAfter  = "x-craftedsignal-metadata-after"
)

func singleRuleMetadataKey(block *plan.Opaque) (string, bool) {
	text := metadataScaffoldBefore + ": null\n" + block.Text + "\n" + metadataScaffoldAfter + ": null\n"
	nodes, ok := decode(text)
	if !ok || len(nodes) != 1 || len(nodes[0].Content) != 1 {
		return "", false
	}
	root := nodes[0].Content[0]
	if root.Kind != yaml.MappingNode || root.Style&yaml.FlowStyle != 0 || len(root.Content) != 6 {
		return "", false
	}
	before, key, after := root.Content[0], root.Content[2], root.Content[4]
	if !metadataScaffoldKey(before, metadataScaffoldBefore) || !metadataScaffoldKey(after, metadataScaffoldAfter) {
		return "", false
	}
	if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value != block.What {
		return "", false
	}
	return key.Value, true
}

func metadataScaffoldKey(node *yaml.Node, want string) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str" && node.Value == want
}

const emptyLogsource = "logsource: {}"

// render writes the document for the taken steps.
func (r *ruleWriter) render(q *plan.Query, taken [][]plan.Stage, carried []plan.Carried, w *emit.Writer) (string, int, *emit.Cannot) {
	var filters []plan.Expr
	var filterSpan, aggregateSpan plan.Span
	var agg *plan.Aggregate
	var project *plan.Project
	var sequence *plan.Sequence
	var head aggregation
	var bounds []bound
	var metricSum bool
	aggregateAt := -1
	for i, group := range taken {
		for _, st := range group {
			switch x := st.(type) {
			case *plan.Filter:
				if agg != nil {
					bounds, _ = thresholdsOf(agg, x)
					if metric, ok := sumThresholds(agg, x, r.inputBytes); ok && sumInWindows(agg, metric, r.time) {
						bounds = metric
						metricSum = true
					}
					continue
				}
				// A test that always holds keeps every event.
				if x.Cond != nil && !always(x.Cond) {
					filters = append(filters, x.Cond)
					if filterSpan.Empty() {
						filterSpan = x.Span
					}
				}
			case *plan.Aggregate:
				agg, aggregateAt, aggregateSpan = x, i, x.Span
				text, c := aggregationText(x, r.time, w)
				if c != nil {
					return "", i, c
				}
				head = text
			case *plan.Project:
				project = x
			case *plan.Sequence:
				sequence = x
			}
		}
	}
	if agg != nil && len(bounds) == 0 {
		return "", aggregateAt, no(whatAggregate)
	}
	meta := sortMeta(q)

	// Everything that is not written as a rule part goes to the carried list.
	var list []plan.Carried
	held := func(span plan.Span) bool {
		return slices.ContainsFunc(carried, func(c plan.Carried) bool { return c.Reason != plan.Comment && c.Holds(span) })
	}
	for _, c := range carried {
		if c.Reason != plan.Comment {
			list = append(list, c)
		}
	}
	r.placed = nil
	for _, block := range meta.carried {
		list = append(list, plan.CarriedOf(block))
		r.placed = append(r.placed, plan.CarriedOf(block))
	}
	sortCarried(list)

	// Comments that a verbatim part holds are written with it.
	verbatim := append(append(append([]*plan.Opaque{}, meta.top...), meta.inDetection...), meta.documents...)
	if meta.logsource != nil {
		verbatim = append(verbatim, meta.logsource)
	}
	var comments []unit
	for _, c := range r.comments {
		r.placed = append(r.placed, plan.CarriedOf(c))
		inside := held(c.Span) || slices.ContainsFunc(verbatim, func(o *plan.Opaque) bool {
			return !o.Carrier && o.Span.Start <= c.Span.Start && c.Span.End <= o.Span.End
		})
		if !inside {
			comments = append(comments, unit{c.Span.Start, carry.Encode(plan.Sigma, plan.CarriedOf(c))})
		}
	}

	own := q.Lang == plan.Sigma
	// A further log source of rules read as one query stays a comment, except
	// that a sequence gives it back to the rule it was read from.
	further := func(o *plan.Opaque) unit {
		return unit{o.Start, carry.Encode(plan.Sigma, plan.CarriedOf(o))}
	}
	for _, o := range meta.sources {
		r.placed = append(r.placed, plan.CarriedOf(o))
		if sequence == nil {
			comments = append(comments, further(o))
		}
	}
	correlation := func(rules []correlationRule, body func([]string) string) (string, int, *emit.Cannot) {
		text, c := writeCorrelation(q, rules, body, meta, comments, list, w)
		if c != nil {
			return "", 0, c
		}
		return text, 0, nil
	}
	if sequence != nil {
		return correlation(sequenceRules(sequence), sequenceSection(sequence, r.time))
	}
	if len(filters) == 0 {
		if len(taken) > 0 {
			return "", 0, no("rule-without-filter")
		}
		return "", -1, nil
	}
	cond := plan.Simplify(plan.AndOf(filters...))
	tree, c := buildCondition(cond, filterSpan, r.time, w)
	if c != nil {
		return "", 0, c
	}
	if agg != nil {
		if agg.KeepMissing && !plan.KeysPresent(q.Root.Stages, slices.Index(q.Root.Stages, plan.Stage(agg))) {
			w.Note(aggregateSpan, noteMissing, "Sigma does not say whether rows without the group field form a group of their own.")
		}
		a := agg.Aggs[0]
		name := resultName(a.Fn)
		if metricSum {
			name = sumResultName(agg)
		}
		if a.Name != name {
			w.Note(aggregateSpan, plan.NoteColumnName, "Sigma cannot name the result of an aggregation: it is called %s here.", name)
		}
		if head.window != "" {
			w.Note(aggregateSpan, noteAssumed, "The timeframe is written for fixed windows of that length; a Sigma engine may use a sliding one.")
		}
	}

	if agg != nil && metricSum {
		return correlation(countRules(q, cond, filterSpan), sumSection(agg, head.window, bounds, r.time))
	}

	// A count in time windows that was a correlation, or that has several
	// bounds, is written as one.
	if agg != nil && countsInWindows(agg, bounds, r.time) {
		if native := agg.Aggs[0].Native; len(bounds) > 1 || q.Lang == plan.Sigma && (native == eventCount || native == valueCount) {
			return correlation(countRules(q, cond, filterSpan), countSection(agg, head.window, bounds, r.time))
		}
	}

	reserved := map[string]bool{keyCondition: true, keyTimeframe: true}
	for _, block := range meta.inDetection {
		name, _, _ := strings.Cut(block.Text, ":")
		reserved[strings.Trim(name, `'"`)] = true
	}
	if agg != nil {
		for _, key := range agg.Keys {
			reserved[key.Name] = true
		}
		for _, a := range agg.Aggs {
			for _, arg := range a.Args {
				if f, ok := arg.(*plan.Field); ok {
					reserved[f.Name] = true
				}
			}
		}
	}
	var originals []originalName
	if own {
		originals = originalNames(q.Text)
	}
	selections := nameSelections(tree, originals, reserved)

	// The kept selections set the indentation, so that they stay as written.
	pad := indent
	for _, block := range meta.inDetection {
		if block.What == whatUnused {
			if n := columnOf(q.Text, block.Span); n > 0 {
				pad = strings.Repeat(" ", n)
			}
		}
	}
	var d strings.Builder
	d.WriteString(keyDetection + ":")
	for _, sel := range selections {
		writeSelection(&d, sel, pad)
	}
	for _, block := range meta.inDetection {
		if block.What == whatUnused {
			d.WriteString("\n" + pad + block.Text)
		}
	}
	threshold := ""
	if len(bounds) > 0 {
		threshold = " " + compareSigns[bounds[0].op] + " " + bounds[0].number
	}
	d.WriteString("\n" + pad + keyCondition + ": " + conditionScalar(conditionText(tree, "")+aggregationSuffix(head, threshold)))
	if head.window != "" {
		d.WriteString("\n" + pad + keyTimeframe + ": " + head.window)
	}
	for _, block := range meta.inDetection {
		if block.What == keyTimeframe && head.window == "" {
			d.WriteString("\n" + pad + block.Text)
		}
	}

	topReserved := map[string]bool{
		keyDetection:   true,
		keyLogsource:   true,
		carry.SigmaKey: true,
	}
	if project != nil {
		topReserved[keyFields] = true
	}
	nativeTop, carriedTop, titled := singleRuleMetadata(meta.top, topReserved)
	for _, block := range carriedTop {
		list = append(list, plan.CarriedOf(block))
		r.placed = append(r.placed, plan.CarriedOf(block))
	}
	for _, block := range meta.empty {
		if block.Reason == plan.NoEffect {
			continue
		}
		list = append(list, plan.CarriedOf(block))
		r.placed = append(r.placed, plan.CarriedOf(block))
	}
	sortCarried(list)

	// A rule keeps the order of its keys; any other plan uses the fixed one.
	var units []unit
	end := len(q.Text) + 1
	at := func(span plan.Span, fixed int) int {
		if own && !span.Empty() {
			return span.Start
		}
		return fixed
	}
	if !titled {
		// A rule that carried the filler title keeps its place.
		titleAt := -1
		for _, span := range q.Skipped {
			if own && strings.HasPrefix(q.Text[span.Start:span.End], keyTitle+":") {
				titleAt = span.Start
			}
		}
		units = append(units, unit{titleAt, keyTitle + ": " + fillerTitle})
	}
	logsource := emptyLogsource
	if meta.logsource != nil {
		logsource = meta.logsource.Text
	}
	detectionAt := at(filterSpan, 0)
	for _, block := range nativeTop {
		units = append(units, unit{at(block.Span, -1), block.Text})
	}
	sourceSpan := plan.Span{}
	if o := q.Root.Source.Origin; o != nil || own {
		sourceSpan = q.Root.Source.Span
	}
	sourceAt := at(sourceSpan, 0)
	if own && sourceSpan.Empty() {
		sourceAt = detectionAt
	}
	// Comments that stood before a kept detection part stay before detection.
	for i, c := range comments {
		for _, block := range meta.inDetection {
			if own && c.at > detectionAt && c.at < block.Span.Start {
				comments[i].at = detectionAt
			}
		}
	}
	units = append(units, unit{sourceAt, logsource})
	if own {
		units = append(units, comments...)
	}
	units = append(units, unit{detectionAt, d.String()})
	if project != nil {
		var b strings.Builder
		b.WriteString(keyFields + ":")
		for _, col := range project.Cols {
			name, _ := r.time.spell(col.Name)
			// The result of the count has the rule's name for it here too.
			if agg != nil && col.Name == agg.Aggs[0].Name {
				name = resultName(agg.Aggs[0].Fn)
			}
			b.WriteString("\n" + indent + "- " + item(name))
		}
		units = append(units, unit{at(project.Span, 1), b.String()})
	}
	if len(list) > 0 {
		units = append(units, unit{end, carriedText(list)})
	} else {
		for _, block := range meta.empty {
			units = append(units, unit{at(block.Span, end), block.Text})
		}
	}
	for _, block := range meta.documents {
		units = append(units, unit{end + 1, "---\n" + block.Text})
	}
	if own {
		sortUnits(units)
	}
	parts := make([]string, len(units))
	for i, u := range units {
		parts[i] = u.text
	}
	return strings.Join(parts, "\n"), 0, nil
}

// conditionScalar quotes a condition that YAML would not read as this text.
func conditionScalar(condition string) string {
	if strings.Contains(condition, ": ") || strings.Contains(condition, " #") || strings.ContainsAny(condition[:1], "*&!|>%@`'\"[]{},#?:-") {
		return quote(condition)
	}
	return condition
}

func aggregationSuffix(a aggregation, threshold string) string {
	if a.head == "" {
		return ""
	}
	return " | " + a.head + a.by + threshold
}

// columnOf returns the number of spaces before span on its line, 0 when
// something else stands there.
func columnOf(text string, span plan.Span) int {
	start := strings.LastIndexByte(text[:span.Start], '\n') + 1
	if strings.Trim(text[start:span.Start], " ") != "" {
		return 0
	}
	return span.Start - start
}

// carriedText writes the list of carried parts.
func carriedText(list []plan.Carried) string {
	var b strings.Builder
	b.WriteString(carry.SigmaKey + ":")
	for _, c := range list {
		entry := carry.SigmaEntry{Language: c.Lang, Reason: string(c.Reason), What: c.What, Text: c.Text}
		fmt.Fprintf(&b, "\n%s- language: %s\n%s  reason: %s", indent, item(entry.Language), indent, item(entry.Reason))
		if entry.What != "" {
			fmt.Fprintf(&b, "\n%s  what: %s", indent, quote(entry.What))
		}
		fmt.Fprintf(&b, "\n%s  text: %s", indent, blockText(entry.Text, indent+indent))
	}
	return b.String()
}

// blockText writes text of several lines as a literal block when that keeps
// it exactly.
func blockText(text, pad string) string {
	literal := strings.Contains(text, "\n") && !strings.HasSuffix(text, "\n") && !unicode.IsSpace(rune(text[0]))
	for _, line := range strings.Split(text, "\n") {
		literal = literal && plainText(line)
	}
	if !literal {
		return quote(text)
	}
	return "|-\n" + pad + strings.ReplaceAll(text, "\n", "\n"+pad)
}

func writeSelection(b *strings.Builder, sel *node, pad string) {
	b.WriteString("\n" + pad + item(sel.name) + ":")
	inner := pad + indent
	list := func(prefix string, values []string) {
		for _, v := range values {
			b.WriteString("\n" + prefix + "- " + v)
		}
	}
	if first := sel.entries[0]; len(sel.entries) == 1 && first.keyword() && first.mods == "" && !first.all {
		list(inner, first.values)
		return
	}
	for _, e := range sel.entries {
		name := e.field + e.mods
		if e.all {
			name += "|all"
		}
		b.WriteString("\n" + inner + key(name) + ":")
		if len(e.values) == 1 {
			b.WriteString(" " + e.values[0])
			continue
		}
		list(inner+indent, e.values)
	}
}

func conditionText(n *node, parent string) string {
	switch n.op {
	case "":
		return n.name
	case opNot:
		return "not " + conditionText(n.kids[0], opNot)
	}
	parts := make([]string, len(n.kids))
	for i, kid := range n.kids {
		parts[i] = conditionText(kid, n.op)
	}
	text := strings.Join(parts, " "+n.op+" ")
	if parent == opNot || parent == opAnd && n.op == opOr {
		return "(" + text + ")"
	}
	return text
}
