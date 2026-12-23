package sigma

import (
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
	if action := first.find("action"); action != nil && action.value.Value == "global" {
		r.stage(r.opaque(plan.Span{Start: first.span.Start, End: docs[len(docs)-1].span.End}, plan.NotMapped, whatGlobal))
		return true
	}
	if r.sequence(docs) {
		return true
	}
	rest := docs
	if !isCorrelation(first) {
		if !r.rule(first) {
			return false
		}
		rest = docs[1:]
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
			r.block(e.span, plan.Metadata, e.name)
		}
	}
	r.stage(parts.detection...)
	r.stage(parts.correlation...)
	r.stage(parts.project...)
	r.stage(parts.carried...)
	return true
}

// logsource makes the data source of the rule. An empty one is the
// converter's own placeholder.
func (r *reader) logsource(e *entry) {
	src := r.q.Root.Source
	src.Span = e.span
	n := resolve(e.value)
	if n.Kind == yaml.MappingNode && len(n.Content) == 0 || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return
	}
	src.Kind = plan.SourceNamed
	src.Origin = r.opaque(e.span, plan.DataSource, "")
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
