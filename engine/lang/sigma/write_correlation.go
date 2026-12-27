package sigma

import (
	"fmt"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// correlationDocument is one document of a correlation file.
type correlationDocument struct {
	at    int // the number of the document in the source
	units []string
	rule  int // index of the rule, -1 for the correlation
	// sourced: the kept units hold the log source of the rule.
	sourced bool
	kept    []unit // metadata keys and comments, by source position
}

// correlationRule is one rule that a correlation is over.
type correlationRule struct {
	span plan.Span
	cond plan.Expr
}

// writeCorrelation writes one rule per entry of rules and the correlation,
// whose section body gives for the names of the rules. A plan read from Sigma
// keeps its documents and their keys.
func writeCorrelation(q *plan.Query, rules []correlationRule, body func(names []string) string, meta ruleMeta, comments []unit, list []plan.Carried, w *emit.Writer) (string, *emit.Cannot) {
	docs := make([]*correlationDocument, len(rules)+1)
	for i := range docs {
		docs[i] = &correlationDocument{at: i, rule: i}
	}
	last := docs[len(rules)]
	last.rule = -1
	var kept []unit
	for _, block := range meta.top {
		kept = append(kept, unit{block.Span.Start, block.Text})
	}
	kept = append(kept, comments...)
	sortUnits(kept)
	placed := false
	if q.Lang == plan.Sigma {
		if nodes, ok := decode(q.Text); ok {
			source := newSource(q.Text, nodes).documents(nodes)
			// Put each rule and each kept key back into its document.
			which := func(at int) int {
				i := 0
				for i+1 < len(source) && at >= source[i+1].span.Start {
					i++
				}
				return i
			}
			if len(source) == len(docs) {
				taken := map[int]bool{}
				for i, rule := range rules {
					docs[i].at = which(rule.span.Start)
					taken[docs[i].at] = true
				}
				for at := range source {
					if !taken[at] {
						last.at = at
					}
				}
				for _, u := range kept {
					for _, d := range docs {
						if d.at == which(u.at) {
							d.kept = append(d.kept, u)
						}
					}
				}
				placed = len(taken) == len(rules)
				for _, o := range meta.sources {
					for _, d := range docs[:len(rules)] {
						if placed && d.at == which(o.Start) {
							d.kept = append(d.kept, unit{o.Start, o.Text})
							sortUnits(d.kept)
							d.sourced = true
						}
					}
				}
			}
		}
	}
	if !placed {
		for _, d := range docs {
			d.kept = nil
		}
		for _, o := range meta.sources {
			kept = append(kept, unit{o.Start, carry.Encode(plan.Sigma, plan.CarriedOf(o))})
		}
		sortUnits(kept)
		last.kept = kept
	}
	logsource := emptyLogsource
	if meta.logsource != nil {
		logsource = meta.logsource.Text
	}
	names := make([]string, len(rules))
	for i, d := range docs[:len(rules)] {
		for _, u := range d.kept {
			if what, value, ok := strings.Cut(u.text, ": "); ok && (what == keyName || what == "id" && names[i] == "") {
				names[i] = strings.TrimSpace(value)
			}
		}
		if names[i] == "" {
			names[i] = fmt.Sprintf("rule_%d", i+1)
			d.units = append(d.units, keyName+": "+names[i])
		}
	}
	for _, d := range docs {
		titled := false
		var own []string
		for _, u := range d.kept {
			titled = titled || strings.HasPrefix(u.text, keyTitle+":")
			own = append(own, u.text)
		}
		d.units = append(own, d.units...)
		if !titled {
			// The comments that led the text stay above the filler title.
			lead := 0
			for lead < len(d.units) && strings.HasPrefix(d.units[lead], "#") {
				lead++
			}
			d.units = slices.Insert(d.units, lead, keyTitle+": "+fillerTitle)
		}
		if d.rule < 0 {
			d.units = append(d.units, body(names))
			if len(list) > 0 {
				d.units = append(d.units, carriedText(list))
			}
			continue
		}
		rule := rules[d.rule]
		tree, c := buildCondition(rule.cond, rule.span, timeField(q.TimeField), w)
		if c != nil {
			return "", c
		}
		var b strings.Builder
		b.WriteString(keyDetection + ":")
		for _, sel := range nameSelections(tree, nil, map[string]bool{keyCondition: true, keyTimeframe: true}) {
			writeSelection(&b, sel, indent)
		}
		b.WriteString("\n" + indent + keyCondition + ": " + conditionScalar(conditionText(tree, "")))
		if !d.sourced {
			d.units = append(d.units, logsource)
		}
		d.units = append(d.units, b.String())
	}
	slices.SortStableFunc(docs, func(a, b *correlationDocument) int { return a.at - b.at })
	parts := make([]string, len(docs))
	for i, d := range docs {
		parts[i] = strings.Join(d.units, "\n")
	}
	return strings.Join(parts, "\n---\n"), nil
}

// correlationSection writes the keys a correlation of any type starts with.
func correlationSection(b *strings.Builder, kind string, rules []string) {
	b.WriteString(keyCorrelation + ":\n" + indent + "type: " + kind + "\n" + indent + "rules:")
	writeList(b, indent+indent, rules)
}

func writeList(b *strings.Builder, pad string, items []string) {
	for _, it := range items {
		b.WriteString("\n" + pad + "- " + item(it))
	}
}

// sequenceRules are the rules of a temporal correlation: one per step.
func sequenceRules(x *plan.Sequence) []correlationRule {
	rules := make([]correlationRule, len(x.Steps))
	for i, step := range x.Steps {
		rules[i] = correlationRule{step.Span, step.Cond}
	}
	return rules
}

// sequenceSection writes the temporal correlation. Join fields of the single
// steps are field aliases.
func sequenceSection(x *plan.Sequence, t timeField) func([]string) string {
	return func(rules []string) string {
		var b strings.Builder
		kind := temporal
		if x.Ordered {
			kind = temporalOrdered
		}
		correlationSection(&b, kind, rules)
		// checkSequence has made sure that every name can be written.
		spell := func(name string) string {
			written, _ := t.spell(name)
			return written
		}
		var by []string
		for _, name := range x.By {
			by = append(by, spell(name))
		}
		var aliases strings.Builder
		n := 0
		for column := range x.Steps[0].By {
			alias := ""
			for alias == "" || slices.Contains(by, alias) {
				n++
				alias = fmt.Sprintf("join_%d", n)
			}
			by = append(by, alias)
			aliases.WriteString("\n" + indent + indent + alias + ":")
			for i, step := range x.Steps {
				aliases.WriteString("\n" + indent + indent + indent + key(rules[i]) + ": " + item(spell(step.By[column])))
			}
		}
		if aliases.Len() > 0 {
			b.WriteString("\n" + indent + "aliases:" + aliases.String())
		}
		if len(by) > 0 {
			b.WriteString("\n" + indent + "group-by:")
			writeList(&b, indent+indent, by)
		}
		b.WriteString("\n" + indent + keyTimespan + ": " + x.MaxSpan.Text)
		return b.String()
	}
}

var boundKeys = map[plan.CmpOp]string{plan.Gt: "gt", plan.Ge: "gte", plan.Lt: "lt", plan.Le: "lte", plan.Eq: "eq"}

// countSection writes the correlation that counts the events, or the distinct
// values of a field, in time windows.
func countSection(agg *plan.Aggregate, window string, bounds []bound, t timeField) func([]string) string {
	return aggregateSection(agg, window, bounds, t, false)
}

func sumSection(agg *plan.Aggregate, window string, bounds []bound, t timeField) func([]string) string {
	return aggregateSection(agg, window, bounds, t, true)
}

func aggregateSection(agg *plan.Aggregate, window string, bounds []bound, t timeField, sum bool) func([]string) string {
	return func(rules []string) string {
		var b strings.Builder
		kind, field := eventCount, ""
		if a := agg.Aggs[0]; a.Fn == plan.AggDCount || sum {
			kind = valueCount
			if sum {
				kind = valueSum
			}
			if f, ok := a.Args[0].(*plan.Field); ok {
				field, _ = t.spell(f.Name)
			} else {
				field, _ = t.spell(plan.TimeName)
			}
		}
		correlationSection(&b, kind, rules)
		var by []string
		for _, k := range agg.Keys {
			if k.Value == nil {
				name, _ := t.spell(k.Name)
				by = append(by, name)
			}
		}
		if len(by) > 0 {
			b.WriteString("\n" + indent + "group-by:")
			writeList(&b, indent+indent, by)
		}
		b.WriteString("\n" + indent + keyTimespan + ": " + window + "\n" + indent + keyCondition + ":")
		if field != "" {
			b.WriteString("\n" + indent + indent + "field: " + item(field))
		}
		for _, limit := range bounds {
			key := boundKeys[limit.op]
			if limit.neq {
				key = "neq"
			}
			b.WriteString("\n" + indent + indent + key + ": " + limit.number)
		}
		return b.String()
	}
}

// countRules are the rules a count correlation is over. A rule read from a
// Sigma correlation gets its own rules back; any other count is over one rule
// that holds the whole filter.
func countRules(q *plan.Query, cond plan.Expr, span plan.Span) []correlationRule {
	one := []correlationRule{{span, cond}}
	if q.Lang != plan.Sigma {
		return one
	}
	nodes, ok := decode(q.Text)
	if !ok {
		return one
	}
	s := newSource(q.Text, nodes)
	file, ok := fileCorrelation(s.documents(nodes))
	if !ok {
		return one
	}
	r := &reader{source: s, q: &plan.Query{Lang: plan.Sigma, Text: q.Text, Root: &plan.Pipeline{Source: &plan.Source{}}}}
	var rules []correlationRule
	var conds []plan.Expr
	for _, d := range file.docs {
		e := d.find(keyDetection)
		stages, ok := r.detection(e)
		if !ok || len(stages) != 1 {
			return one
		}
		filter, ok := stages[0].(*plan.Filter)
		if !ok {
			return one
		}
		rules = append(rules, correlationRule{e.span, filter.Cond})
		conds = append(conds, filter.Cond)
	}
	if plan.DumpExpr(plan.Simplify(plan.OrOf(conds...))) != plan.DumpExpr(cond) {
		return one
	}
	return rules
}
