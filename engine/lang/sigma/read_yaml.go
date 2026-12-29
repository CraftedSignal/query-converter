package sigma

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// entry is one key of a mapping with the bytes it covers: the key through the
// end of its value.
type entry struct {
	name       string
	key, value *yaml.Node
	span       plan.Span
}

// document is one YAML document with its top-level keys. A document that is
// not a mapping has none.
type document struct {
	root    *yaml.Node
	span    plan.Span
	entries []entry
}

func (d *document) find(name string) *entry {
	for i := range d.entries {
		if d.entries[i].name == name {
			return &d.entries[i]
		}
	}
	return nil
}

// documents splits the parsed nodes into the documents that have content.
func (s *source) documents(nodes []*yaml.Node) []*document {
	var out []*document
	marker := 0
	start := 0
	for _, node := range nodes {
		if len(node.Content) == 0 {
			continue
		}
		root := node.Content[0]
		if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" && root.Value == "" {
			continue
		}
		at := s.offset(root)
		for marker < len(s.markers) && s.markers[marker].Start < at {
			start = s.markers[marker].End
			marker++
		}
		end := len(s.text)
		if marker < len(s.markers) {
			end = s.markers[marker].Start
		}
		d := &document{root: root}
		d.span.Start = s.contentStart(start, end)
		d.span.End = s.contentEnd(d.span.Start, end)
		if root.Kind == yaml.MappingNode {
			d.entries = s.entries(root, d.span)
			if len(d.entries) > 0 && !isFlow(root) {
				d.entries[0].span.Start = d.span.Start
			}
		}
		out = append(out, d)
	}
	return out
}

func isFlow(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

// entries returns the keys of a mapping that lies inside within.
func (s *source) entries(m *yaml.Node, within plan.Span) []entry {
	out := make([]entry, 0, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		key, value := m.Content[i], m.Content[i+1]
		limit := within.End
		if i+2 < len(m.Content) {
			limit = s.offset(m.Content[i+2])
		}
		span := plan.Span{Start: s.offset(key)}
		span.End = s.contentEnd(span.Start, max(limit, span.Start))
		if isFlow(m) {
			span.End = s.trimFlow(span)
		}
		out = append(out, entry{name: key.Value, key: key, value: value, span: span})
	}
	return out
}

// items returns the span of every item of a sequence that lies inside within.
// An item of a block sequence starts after its dash.
func (s *source) items(seq *yaml.Node, within plan.Span) []plan.Span {
	out := make([]plan.Span, len(seq.Content))
	for i, item := range seq.Content {
		limit := within.End
		if i+1 < len(seq.Content) {
			limit = s.offset(seq.Content[i+1])
			if !isFlow(seq) {
				limit = s.dashBefore(limit)
			}
		}
		span := plan.Span{Start: s.offset(item)}
		span.End = s.contentEnd(span.Start, max(limit, span.Start))
		if isFlow(seq) {
			span.End = s.trimFlow(span)
		}
		out[i] = span
	}
	return out
}

// trimFlow drops the comma and the closing brackets of the enclosing flow
// collection from the end of span.
func (s *source) trimFlow(span plan.Span) int {
	end := span.End
	for end > span.Start {
		text := s.text[span.Start:end]
		switch c := text[len(text)-1]; {
		case c == ',' || isSpace(c):
		case c == ']' && strings.Count(text, "[") < strings.Count(text, "]"):
		case c == '}' && strings.Count(text, "{") < strings.Count(text, "}"):
		default:
			return end
		}
		end--
	}
	return end
}

// punctuation accounts for the bytes that are YAML syntax and belong to no
// unit: document markers, the byte order mark and the brackets and commas of a
// document written in flow style.
func (r *reader) punctuation() {
	if strings.HasPrefix(r.text, byteOrderMark) {
		r.q.Skipped = append(r.q.Skipped, plan.Span{End: len(byteOrderMark)})
	}
	r.q.Skipped = append(r.q.Skipped, r.markers...)
}

func (r *reader) flowPunctuation(d *document) {
	if d.root.Kind != yaml.MappingNode || !isFlow(d.root) {
		return
	}
	at := d.span.Start
	for i := 0; i <= len(d.entries); i++ {
		next := d.span.End
		if i < len(d.entries) {
			next = d.entries[i].span.Start
		}
		for ; at < next; at++ {
			if strings.IndexByte("{},", r.text[at]) >= 0 {
				r.q.Skipped = append(r.q.Skipped, plan.Span{Start: at, End: at + 1})
			}
		}
		if i < len(d.entries) {
			at = d.entries[i].span.End
		}
	}
}

// resolve follows an alias to the node it names.
func resolve(n *yaml.Node) *yaml.Node {
	for depth := 0; n != nil && n.Kind == yaml.AliasNode && depth < maxAliasDepth; depth++ {
		n = n.Alias
	}
	return n
}

const maxAliasDepth = 100
