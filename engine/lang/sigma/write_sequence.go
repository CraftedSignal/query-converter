package sigma

import (
	"fmt"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// sequenceDocument is one document of a temporal correlation.
type sequenceDocument struct {
	at     int // the number of the document in the source
	units  []string
	name   string
	rule   int // index of the step, -1 for the correlation
	blocks []*plan.Opaque
}

// writeSequence writes a temporal correlation: one rule per step and the
// correlation. A plan read from Sigma keeps its documents and their keys.
func writeSequence(q *plan.Query, x *plan.Sequence, meta ruleMeta, list []plan.Carried, w *emit.Writer) (string, *emit.Cannot) {
	docs := make([]*sequenceDocument, len(x.Steps)+1)
	for i := range docs {
		docs[i] = &sequenceDocument{at: i, rule: i}
	}
	docs[len(x.Steps)].rule = -1
	if q.Lang == plan.Sigma {
		if nodes, ok := decode(q.Text); ok {
			source := newSource(q.Text, nodes).documents(nodes)
			// Put each step and each kept key back into its document.
			which := func(span plan.Span) int {
				return slices.IndexFunc(source, func(d *document) bool { return span.Start >= d.span.Start && span.Start < d.span.End })
			}
			if len(source) == len(docs) {
				taken := map[int]bool{}
				for i, step := range x.Steps {
					docs[i].at = which(step.Span)
					taken[docs[i].at] = true
				}
				for at := range source {
					if !taken[at] {
						docs[len(x.Steps)].at = at
					}
				}
				for _, block := range meta.top {
					for _, d := range docs {
						if d.at == which(block.Span) {
							d.blocks = append(d.blocks, block)
						}
					}
				}
			}
		}
	}
	placed := 0
	for _, d := range docs {
		placed += len(d.blocks)
	}
	if placed != len(meta.top) {
		docs[len(x.Steps)].blocks = append(docs[len(x.Steps)].blocks, meta.top...)
	}
	logsource := emptyLogsource
	if meta.logsource != nil {
		logsource = meta.logsource.Text
	}
	names := make([]string, len(x.Steps))
	for i, d := range docs[:len(x.Steps)] {
		for _, block := range d.blocks {
			if what, value, ok := strings.Cut(block.Text, ": "); ok && (what == keyName || what == "id" && names[i] == "") {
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
		for _, block := range d.blocks {
			titled = titled || block.What == keyTitle
			own = append(own, block.Text)
		}
		d.units = append(own, d.units...)
		if !titled {
			d.units = append([]string{keyTitle + ": " + fillerTitle}, d.units...)
		}
		if d.rule >= 0 {
			step := x.Steps[d.rule]
			tree, c := buildCondition(step.Cond, step.Span, w)
			if c != nil {
				return "", c
			}
			var b strings.Builder
			b.WriteString(keyDetection + ":")
			for _, sel := range nameSelections(tree, nil, map[string]bool{keyCondition: true, keyTimeframe: true}) {
				writeSelection(&b, sel, indent)
			}
			b.WriteString("\n" + indent + keyCondition + ": " + conditionScalar(conditionText(tree, "")))
			d.units = append(d.units, logsource, b.String())
			continue
		}
		var b strings.Builder
		kind := temporal
		if x.Ordered {
			kind = temporalOrdered
		}
		b.WriteString(keyCorrelation + ":\n" + indent + "type: " + kind + "\n" + indent + "rules:")
		for _, name := range names {
			b.WriteString("\n" + indent + indent + "- " + name)
		}
		if len(x.By) > 0 {
			b.WriteString("\n" + indent + "group-by:")
			for _, field := range x.By {
				b.WriteString("\n" + indent + indent + "- " + item(field))
			}
		}
		b.WriteString("\n" + indent + keyTimespan + ": " + x.MaxSpan.Text)
		d.units = append(d.units, b.String())
		if len(list) > 0 {
			d.units = append(d.units, carriedText(list))
		}
	}
	slices.SortStableFunc(docs, func(a, b *sequenceDocument) int { return a.at - b.at })
	parts := make([]string, len(docs))
	for i, d := range docs {
		parts[i] = strings.Join(d.units, "\n")
	}
	return strings.Join(parts, "\n---\n"), nil
}
