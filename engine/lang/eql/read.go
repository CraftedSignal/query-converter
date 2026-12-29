// Package eql reads Elastic Event Query Language into the shared query plan.
//
// The expression syntax is the eql-parser module's. Its tree has no positions,
// so the reader splits the query into its steps with a lexer of its own,
// parses each condition with the module and attaches the tree's nodes to the
// tokens (read_attach.go).
package eql

import (
	"slices"
	"sort"
	"strings"

	eqlparser "github.com/craftedsignal/eql-parser"
	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// reader holds the state of one Read.
type reader struct {
	q    *plan.Query
	toks []token // without comments
	// close[i] is the index of the bracket that closes toks[i], or -1.
	close []int
}

// assume states once what the reader takes for granted where the EQL reference
// is silent.
func (r *reader) assume(at plan.Span, message string) { r.say(at, "assumed-definition", message) }

// say notes once what a reader of the query has to know.
func (r *reader) say(at plan.Span, code, message string) {
	if slices.ContainsFunc(r.q.Notes, func(n plan.Note) bool { return n.Message == message }) {
		return
	}
	r.q.Notes = append(r.q.Notes, plan.Notef(at, code, "%s", message))
}

// Read reads one EQL query. It never fails: what it cannot read stays in the
// plan as text.
func Read(text string) *plan.Query {
	lexed := lex(text)
	q := &plan.Query{Lang: plan.EQL, Text: text, Root: &plan.Pipeline{
		Span:   plan.Span{End: len(text)},
		Source: &plan.Source{Kind: plan.SourceNone},
	}}
	r := &reader{q: q, toks: lexed.toks}
	r.close = matchBrackets(r.toks)
	q.Draft = lexed.unterminated || r.unfinished()

	if len(r.toks) > 0 {
		segments := r.segments()
		r.body(segments[0])
		for i := 1; i < len(segments); i++ {
			r.pipe(segments[i], segments[i+1:])
		}
	}
	r.comments(lexed.comments)

	if len(q.Root.Stages) == 0 && len(q.Blocks) == 0 && len(q.Skipped) == 0 {
		span := plan.Span{End: len(text)}
		q.Root.Stages = []plan.Stage{r.opaque(span, plan.Unreadable, "")}
	}
	q.Root = plan.MapPipeline(q.Root, func(e plan.Expr) plan.Expr { return members(notEmptyText(e)) })
	finished := plan.Finish(q, eventTimeField)
	if finished.Draft {
		return finished
	}
	if native := eqlparser.AnalyzeQuery(text); native != nil && native.TrailingCallCommaUsed {
		return plan.RejectWholeSourceSyntax(finished, "elastic-trailing-call-comma", eventTimeField)
	}
	return finished
}

func (r *reader) add(st ...plan.Stage) { r.q.Root.Stages = append(r.q.Root.Stages, st...) }

func (r *reader) slice(span plan.Span) string { return r.q.Text[span.Start:span.End] }

// span is the range of a non-empty run of tokens.
func span(toks []token) plan.Span {
	if len(toks) == 0 {
		return plan.Span{}
	}
	return plan.Span{Start: toks[0].start, End: toks[len(toks)-1].end}
}

func (r *reader) opaque(at plan.Span, reason plan.Reason, what string) *plan.Opaque {
	return &plan.Opaque{Span: at, Lang: plan.EQL, Text: r.slice(at), Reason: reason, What: what}
}

// segments splits the tokens at the top-level pipes: the body, then one
// segment per pipe (without its "|").
func (r *reader) segments() [][]token {
	var out [][]token
	start := 0
	for i := 0; i < len(r.toks); i++ {
		if end := r.close[i]; end > i {
			i = end
			continue
		}
		if r.toks[i].text == "|" {
			out = append(out, r.toks[start:i])
			start = i + 1
		}
	}
	return append(out, r.toks[start:])
}

// operandWanted are the last tokens after which a query is unfinished.
var operandWanted = set("|", ",", "==", "!=", "<", "<=", ">", ">=", ":", "=", "+", "-", "*", "/", "%", ".", "?",
	"&&", "||", "and", "or", "not", "in", "in~", "like", "like~", "regex", "regex~", "where", "by", "with",
	"maxspan", "until", "of", "sequence", "sample", "join")

// argumentPipes are the pipes that need an argument.
var argumentPipes = set("head", "tail", "unique", "unique_count", "sort", "filter")

func set(items ...string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

// unfinished reports whether the tokens end inside a bracket or a step.
func (r *reader) unfinished() bool {
	n := len(r.toks)
	if n == 0 {
		return false
	}
	depth := 0
	for _, t := range r.toks {
		switch {
		case opens(t):
			depth++
		case closes(t) && depth > 0:
			depth--
		}
	}
	last := r.toks[n-1].text
	return depth > 0 || operandWanted[last] || (n > 1 && r.toks[n-2].text == "|" && argumentPipes[strings.ToLower(last)])
}

// comments turns every comment into a block, or into a step when it carries a
// step of an earlier translation.
func (r *reader) comments(all []comment) {
	var steps []plan.Stage
	place := func(item carry.Item, at plan.Span) {
		if item.Header {
			r.q.Skipped = append(r.q.Skipped, at)
			return
		}
		node := item.Node
		node.Span = at
		if node.Lang == "" {
			node.Lang = plan.EQL
		}
		afterSource := len(r.toks) > 0 && at.Start > r.toks[0].start
		if node.Carrier && afterSource && node.Reason != plan.DataSource && node.Reason != plan.Metadata && node.Reason != plan.Comment {
			steps = append(steps, node)
			return
		}
		r.q.Blocks = append(r.q.Blocks, node)
	}
	for i := 0; i < len(all); {
		c := all[i]
		if c.block {
			// A block comment is never a carrier: its content is the comment.
			for _, line := range commentLines(c) {
				place(carry.Item{Node: &plan.Opaque{Text: line.content, Reason: plan.Comment}}, line.span)
			}
			i++
			continue
		}
		j := i + 1
		for j < len(all) && !all[j].block && adjacentLines(r.q.Text[all[j-1].span.End:all[j].span.Start]) {
			j++
		}
		contents := make([]string, j-i)
		for k := range contents {
			contents[k] = all[i+k].content
		}
		for _, item := range carry.Lines(contents) {
			place(item, plan.Span{Start: all[i+item.From].span.Start, End: all[i+item.To-1].span.End})
		}
		i = j
	}
	if len(steps) > 0 {
		r.add(steps...)
		stages := r.q.Root.Stages
		sort.SliceStable(stages, func(a, b int) bool { return stages[a].Pos().Start < stages[b].Pos().Start })
	}
}

// commentLines gives a block comment as one comment per line that has text, so
// that it reads the same when it is written back as "//" lines. A comment of
// one line, or without any text, stays whole.
func commentLines(c comment) []comment {
	if !strings.Contains(c.content, "\n") || strings.TrimSpace(c.content) == "" {
		return []comment{c}
	}
	var out []comment
	at := c.span.Start + len("/*")
	for _, line := range strings.Split(c.content, "\n") {
		if text := strings.TrimRight(line, "\r"); strings.TrimSpace(text) != "" {
			out = append(out, comment{span: plan.Span{Start: at, End: at + len(text)}, content: text, block: true})
		}
		at += len(line) + 1
	}
	// The first and last line with text own the delimiters.
	out[0].span.Start, out[len(out)-1].span.End = c.span.Start, c.span.End
	return out
}

// adjacentLines reports whether the text between two comments is one line
// break and indentation.
func adjacentLines(between string) bool {
	return strings.TrimSpace(between) == "" && strings.Count(between, "\n") == 1
}

// notEmptyText reads "?f == null or f != \"\"" as the one test it is, the
// negation of f == "" that also holds when f is missing. The "!=" alone does
// not: it needs the field.
func notEmptyText(e plan.Expr) plan.Expr {
	or, ok := e.(*plan.Or)
	if !ok {
		return e
	}
	missing := map[string]int{}
	for i, item := range or.Items {
		if null, ok := item.(*plan.IsNull); ok {
			if f, ok := null.X.(*plan.Field); ok {
				missing[f.Name] = i
			}
		}
	}
	items := append([]plan.Expr(nil), or.Items...)
	drop := map[int]bool{}
	for i, item := range items {
		not, ok := item.(*plan.Not)
		if !ok {
			continue
		}
		empty, ok := not.X.(*plan.IsEmpty)
		if !ok {
			continue
		}
		f, ok := empty.X.(*plan.Field)
		if !ok {
			continue
		}
		if at, ok := missing[f.Name]; ok {
			blank := &plan.Lit{Span: empty.Span, Kind: plan.String}
			items[i] = &plan.Not{Span: not.Span, X: &plan.Cmp{Span: empty.Span, Op: plan.Eq, L: empty.X, R: blank}}
			drop[at] = true
		}
	}
	if len(drop) == 0 {
		return e
	}
	var out []plan.Expr
	for i, item := range items {
		if !drop[i] {
			out = append(out, item)
		}
	}
	return plan.OrOf(out...)
}

// members adds what a negated test of an array member says without words: the
// member has a value. A strict negation asks that of fields only.
func members(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.Not:
		if !x.Strict {
			return e
		}
		items := []plan.Expr{}
		plan.Walk(x.X, func(n plan.Expr) {
			if at, ok := n.(*plan.Index); ok {
				items = append(items, &plan.Not{Span: at.Span, X: &plan.IsNull{Span: at.Span, X: at}})
			}
		})
		if len(items) > 0 {
			return &plan.And{Span: x.Span, Items: append(items, x)}
		}
	case *plan.And:
		// The text may name the guard itself.
		seen := map[string]bool{}
		var items []plan.Expr
		changed := false
		for _, item := range x.Items {
			inner := []plan.Expr{item}
			if and, ok := item.(*plan.And); ok {
				inner, changed = and.Items, true
			}
			for _, one := range inner {
				if name, ok := guarded(one); ok {
					if seen[name] {
						changed = true
						continue
					}
					seen[name] = true
				}
				items = append(items, one)
			}
		}
		if changed {
			return plan.AndOf(items...)
		}
	case *plan.Or:
		// Beside "the member is missing" the guard says nothing.
		missing := map[string]bool{}
		for _, item := range x.Items {
			if null, ok := item.(*plan.IsNull); ok {
				if name, ok := memberName(null.X); ok {
					missing[name] = true
				}
			}
		}
		if len(missing) == 0 {
			return e
		}
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = item
			and, ok := item.(*plan.And)
			if !ok {
				continue
			}
			var rest []plan.Expr
			for _, one := range and.Items {
				if name, ok := guarded(one); !ok || !missing[name] {
					rest = append(rest, one)
				}
			}
			items[i] = plan.AndOf(rest...)
		}
		return plan.OrOf(items...)
	}
	return e
}

// guarded returns the member e says has a value.
func guarded(e plan.Expr) (string, bool) {
	not, ok := e.(*plan.Not)
	if !ok {
		return "", false
	}
	null, ok := not.X.(*plan.IsNull)
	if !ok {
		return "", false
	}
	return memberName(null.X)
}

func memberName(e plan.Expr) (string, bool) {
	at, ok := e.(*plan.Index)
	if !ok {
		return "", false
	}
	return indexName(at)
}
