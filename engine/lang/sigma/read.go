// Package sigma reads Sigma detection rules into the shared query plan.
package sigma

import (
	"errors"
	"io"
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
	native "github.com/craftedsignal/sigma-parser"
	"gopkg.in/yaml.v3"
)

const noteAssumed = "assumed-definition"

// Read reads a Sigma rule (one or more YAML documents) into a plan.
func Read(text string) *plan.Query {
	nodes, ok := decode(text)
	if !ok {
		return draft(text)
	}
	src := newSource(text, nodes)
	docs := src.documents(nodes)
	if len(docs) == 0 {
		return draft(text)
	}
	r := &reader{source: src, q: &plan.Query{Lang: plan.Sigma, Text: text}}
	r.q.Root = &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}}
	if !r.documents(docs) {
		return draft(text)
	}
	r.comments()
	r.punctuation()
	sort.SliceStable(r.q.Blocks, func(i, j int) bool { return r.q.Blocks[i].Start < r.q.Blocks[j].Start })
	// Sigma has no field name of its own for the time of the event.
	q := plan.Finish(r.q)
	if q == nil || q.Draft {
		return q
	}
	result := native.ExtractConditions(q.Text)
	if result != nil && result.DetectionKeyTypesRejected {
		return plan.RejectWholeSourceSyntax(q, "detection-key-type")
	}
	return q
}

// reader is the state of one reading.
type reader struct {
	*source
	q *plan.Query
}

// decode parses every document of text. ok is false when the YAML does not
// parse; yaml.v3 can panic on malformed input, which counts as the same.
func decode(text string) (nodes []*yaml.Node, ok bool) {
	defer func() {
		if recover() != nil {
			nodes, ok = nil, false
		}
	}()
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		node := new(yaml.Node)
		switch err := dec.Decode(node); {
		case errors.Is(err, io.EOF):
			return nodes, true
		case err != nil:
			return nil, false
		}
		nodes = append(nodes, node)
	}
}

// draft is the plan of text that cannot be finished: one unreadable step.
func draft(text string) *plan.Query {
	stage := &plan.Opaque{Span: plan.Span{Start: 0, End: len(text)}, Lang: plan.Sigma, Text: text, Reason: plan.Unreadable}
	return &plan.Query{Lang: plan.Sigma, Text: text, Draft: true, Root: &plan.Pipeline{
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{stage},
	}}
}

// opaque makes a node that keeps the text of span.
func (r *reader) opaque(span plan.Span, reason plan.Reason, what string) *plan.Opaque {
	return &plan.Opaque{Span: span, Lang: plan.Sigma, Text: r.slice(span), Reason: reason, What: what}
}

func (r *reader) block(span plan.Span, reason plan.Reason, what string) {
	r.q.Blocks = append(r.q.Blocks, r.opaque(span, reason, what))
}

// assume records an assumption, once per message.
func (r *reader) assume(span plan.Span, message string) {
	for _, note := range r.q.Notes {
		if note.Message == message {
			return
		}
	}
	r.q.Notes = append(r.q.Notes, plan.Note{Code: noteAssumed, Message: message, Span: span})
}

func (r *reader) stage(st ...plan.Stage) { r.q.Root.Stages = append(r.q.Root.Stages, st...) }

// comments turns every run of comment lines into blocks or carried steps.
func (r *reader) comments() {
	for i := 0; i < len(r.commentSpans); {
		j := i + 1
		for j < len(r.commentSpans) && r.wholeLine(r.commentSpans[j-1]) && r.wholeLine(r.commentSpans[j]) &&
			r.lineOf(r.commentSpans[j].Start) == r.lineOf(r.commentSpans[j-1].Start)+1 {
			j++
		}
		run := r.commentSpans[i:j]
		contents := make([]string, len(run))
		for k, span := range run {
			contents[k] = r.text[span.Start+1 : span.End]
		}
		for _, item := range carry.Lines(contents) {
			span := plan.Span{Start: run[item.From].Start, End: run[item.To-1].End}
			if item.Header {
				r.q.Skipped = append(r.q.Skipped, span)
				continue
			}
			node := item.Node
			node.Span = span
			if !node.Carrier {
				node.Lang = plan.Sigma
			}
			if node.Carrier && isStep(node.Reason) && span.Start >= r.q.Root.Source.End {
				r.insert(node)
				continue
			}
			r.q.Blocks = append(r.q.Blocks, node)
		}
		i = j
	}
}

// insert places a carried step before the first step that starts after it.
func (r *reader) insert(node *plan.Opaque) {
	stages := r.q.Root.Stages
	at := len(stages)
	for i, st := range stages {
		if st.Pos().Start > node.Start {
			at = i
			break
		}
	}
	r.q.Root.Stages = append(stages[:at:at], append([]plan.Stage{node}, stages[at:]...)...)
}

// isStep says whether a carried part with this reason is a step.
func isStep(reason plan.Reason) bool {
	return reason != plan.DataSource && reason != plan.Metadata && reason != plan.Comment
}
