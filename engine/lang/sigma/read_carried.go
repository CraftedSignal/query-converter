package sigma

import (
	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

const carriedKey = carry.SigmaKey

var carriedLanguages = map[string]bool{plan.KQL: true, plan.SPL: true, plan.Sigma: true, plan.EQL: true, plan.LEQL: true, plan.FQL: true}

var carriedReasons = map[plan.Reason]bool{
	plan.NoEquivalent: true, plan.NotMapped: true, plan.Unreadable: true, plan.External: true,
	plan.Metadata: true, plan.Comment: true, plan.DataSource: true, plan.Display: true, plan.NoEffect: true,
	timeRange: true,
}

// timeRange marks a time window that a language sets beside the query. It does
// not make a translation partial.
const timeRange plan.Reason = "time-range"

// carried decodes the list of parts an earlier translation kept. It returns
// the steps; the other entries become blocks. An entry that is not of the
// expected form stays as unreadable text.
func (r *reader) carried(e *entry) []plan.Stage {
	n := resolve(e.value)
	if n.Kind != yaml.SequenceNode {
		return []plan.Stage{r.opaque(e.span, plan.Unreadable, carriedKey)}
	}
	if len(n.Content) == 0 {
		r.block(e.span, plan.NoEffect, carriedKey)
		return nil
	}
	spans := r.items(n, e.span)
	var steps []plan.Stage
	for i, item := range n.Content {
		span := spans[i]
		if !isFlow(n) {
			span.Start = r.dashBefore(span.Start)
		}
		node, ok := decodeCarried(resolve(item))
		if i == 0 {
			if ok {
				// The key of the list is no part of an entry.
				r.q.Skipped = append(r.q.Skipped, plan.Span{Start: e.span.Start, End: span.Start})
			} else {
				span.Start = e.span.Start
			}
		}
		if i == len(n.Content)-1 {
			span.End = e.span.End
		}
		if !ok {
			steps = append(steps, r.opaque(span, plan.Unreadable, carriedKey))
			continue
		}
		node.Span = span
		if isStep(node.Reason) {
			steps = append(steps, node)
		} else {
			r.q.Blocks = append(r.q.Blocks, node)
		}
	}
	return steps
}

func decodeCarried(item *yaml.Node) (*plan.Opaque, bool) {
	if item.Kind != yaml.MappingNode {
		return nil, false
	}
	values := map[string]string{}
	for i := 0; i+1 < len(item.Content); i += 2 {
		key, value := item.Content[i].Value, resolve(item.Content[i+1])
		if _, twice := values[key]; twice || value.Kind != yaml.ScalarNode {
			return nil, false
		}
		switch key {
		case "language", "reason", "what", "text":
			values[key] = value.Value
		default:
			return nil, false
		}
	}
	node := &plan.Opaque{Lang: values["language"], Reason: plan.Reason(values["reason"]), What: values["what"], Text: values["text"], Carrier: true}
	_, hasText := values["text"]
	return node, hasText && carriedLanguages[node.Lang] && carriedReasons[node.Reason]
}
