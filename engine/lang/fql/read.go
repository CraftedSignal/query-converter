// Package fql reads and writes CrowdStrike Falcon Query Language (FQL), the
// filter syntax of the Falcon APIs.
package fql

import (
	"strings"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// syntax is the What of text that could not be read.
const syntax = "syntax"

// Read reads an FQL query into a plan. FQL text names no data source: the plan
// is a Filter for the expression followed by one step per pipe.
func Read(text string) *plan.Query {
	q := &plan.Query{Lang: plan.FQL, Text: text, Root: &plan.Pipeline{
		Span:   plan.Span{End: len(text)},
		Source: &plan.Source{Kind: plan.SourceNone},
	}}
	var tokens []token
	if utf8.ValidString(text) {
		tokens = lex(text)
	}
	q.Draft = unfinished(tokens)
	if q.Draft || len(tokens) == 0 {
		q.Root.Stages = []plan.Stage{unreadable(plan.Span{End: len(text)}, text)}
		return finish(q)
	}
	readSteps(q, tokens)
	return finish(q)
}

// finish puts a plan into the shared form: "timestamp" is FQL's name for the
// time of the event. A query that reads that time only through a pipe uses the
// name too.
func finish(q *plan.Query) *plan.Query {
	plan.Finish(q, eventTime)
	q.Notes = oncePerQuery(q.Notes)
	if q.TimeField == "" && readsEventTime(q.Root) {
		q.TimeField = eventTime
	}
	return q
}

// oncePerQuery keeps one of each remark, and of the two on "*" the one that
// says both things.
func oncePerQuery(notes []plan.Note) []plan.Note {
	seen := map[string]bool{}
	for _, note := range notes {
		if note.Message == colonRead {
			seen[anyTextRead] = true
		}
	}
	var out []plan.Note
	for _, note := range notes {
		if !seen[note.Message] {
			seen[note.Message] = true
			out = append(out, note)
		}
	}
	return out
}

func readsEventTime(p *plan.Pipeline) bool {
	found := false
	see := func(e plan.Expr) {
		plan.Walk(e, func(n plan.Expr) {
			if _, ok := n.(*plan.EventTime); ok {
				found = true
			}
		})
	}
	for _, st := range p.Stages {
		switch x := st.(type) {
		case *plan.Filter:
			see(x.Cond)
		case *plan.Sort:
			for _, key := range x.Keys {
				see(key.Value)
			}
		}
	}
	return found
}

// unfinished reports whether the user is still typing: the text ends inside a
// string or a bracket, or with something that needs an operand.
func unfinished(tokens []token) bool {
	depth := 0
	last := -1
	for i, t := range tokens {
		switch {
		case t.kind == tokStray:
			continue
		case t.kind == tokOpenString:
			return true
		case t.text == "(" || t.text == "[":
			depth++
		case t.text == ")" || t.text == "]":
			depth--
		}
		last = i
	}
	if depth > 0 {
		return true
	}
	if last < 0 {
		return false
	}
	t := tokens[last]
	switch {
	case t.kind == tokOperator, t.text == "!", t.text == "+", t.text == ",", t.text == "|":
		return true
	case isKeyword(t, "and"), isKeyword(t, "or"), isKeyword(t, "not"):
		// A keyword in the place of a value ("status:NOT") is a value.
		return last == 0 || tokens[last-1].kind != tokOperator && tokens[last-1].text != "!"
	}
	return false
}

func isKeyword(t token, word string) bool {
	return t.kind == tokWord && strings.EqualFold(t.text, word)
}

func unreadable(span plan.Span, text string) *plan.Opaque {
	return &plan.Opaque{Span: span, Lang: plan.FQL, Text: text, Reason: plan.Unreadable, What: syntax}
}

// spanOf covers the tokens from the first to the last.
func spanOf(tokens []token) plan.Span {
	return plan.Span{Start: tokens[0].start, End: tokens[len(tokens)-1].end}
}

// readSteps splits the text at the pipes and appends the stages. Stray "//"
// text before or after a step is its own unreadable step.
func readSteps(q *plan.Query, tokens []token) {
	depth, from, piped := 0, 0, false
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) {
			switch tokens[i].text {
			case "(":
				depth++
			case ")":
				depth = max(depth-1, 0)
			}
			if tokens[i].text != "|" || depth > 0 {
				continue
			}
		}
		readSegment(q, tokens[from:i], piped)
		from, piped = i, true
	}
}

// readSegment reads the filter expression or, with piped set, one pipe step
// whose first token is the pipe.
func readSegment(q *plan.Query, segment []token, piped bool) {
	strays := func(tokens []token) {
		for _, t := range tokens {
			q.Root.Stages = append(q.Root.Stages, unreadable(plan.Span{Start: t.start, End: t.end}, t.text))
		}
	}
	first, end := 0, len(segment)
	for first < end && segment[first].kind == tokStray {
		first++
	}
	for end > first && segment[end-1].kind == tokStray {
		end--
	}
	strays(segment[:first])
	if body := segment[first:end]; len(body) > 0 {
		if piped {
			q.Root.Stages = append(q.Root.Stages, readPipe(q.Text, body))
		} else {
			q.Root.Stages = append(q.Root.Stages, readFilter(q, body))
		}
	}
	strays(segment[end:])
}
