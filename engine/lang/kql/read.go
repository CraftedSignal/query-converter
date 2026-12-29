// Package kql reads the Kusto Query Language into the shared query plan.
package kql

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"

	native "github.com/craftedsignal/kql-parser"
	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	whatProse     = "prose"
	byteOrderMark = "\ufeff"
)

// Read returns the plan of a KQL query. It never fails: what it cannot read is
// kept as text in the plan.
func Read(text string) *plan.Query {
	return ReadContext(context.Background(), text)
}

// ReadContext returns the plan of a KQL query while bounding native scalar
// function parsing and lowering to the reader lifetime. Unreadable input is
// represented as a typed source block, like Read's compatibility behavior.
func ReadContext(parent context.Context, text string) *plan.Query {
	return readContext(parent, text, nil)
}

func readContext(parent context.Context, text string, hooks *nativeHooks) *plan.Query {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, native.MaxParseTime)
	defer cancel()
	r := &reader{
		q:    &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}}},
		lets: map[string]*plan.Let{}, made: map[string]bool{}, named: map[string]madeColumns{}, order: map[*plan.Dedup][]plan.SortKey{}, placed: map[plan.Stage]bool{}, first: map[plan.Stage]bool{}, ends: map[plan.Stage]bool{}, copies: map[plan.Stage]bool{},
		rest:                -1,
		nativeFuncs:         map[string]*nativeFunction{},
		nativeArities:       map[string]*nativeFunction{},
		nativeBySpan:        map[plan.Span]*nativeFunction{},
		nativeLocalFuncs:    map[string]*nativeFunction{},
		ctx:                 ctx,
		nativeExpansionLeft: 4096,
		nativeBudget:        newNativeBudget(ctx, nativeLimits{Nodes: nativeNodeLimit, Slots: nativeSlotLimit, Bytes: len(text), Work: nativeWorkLimit, Depth: maxDepth}),
		nativeHooks:         hooks,
	}
	r.q.Root.Span = plan.Span{Start: 0, End: len(text)}
	r.scan()
	if r.nativeFault != nil {
		reason, what := plan.Unreadable, "native-function"
		if errors.Is(r.nativeFault, errNativeResource) {
			reason, what = plan.Resource, "native-expansion"
		}
		if errors.Is(r.nativeFault, errNativeInvalidSource) {
			return nativeFailureQuery(text, plan.InvalidSource, "native-builtin-arity")
		}
		if errors.Is(r.nativeFault, errNativeLocalArity) {
			return nativeFailureQuery(text, plan.InvalidSource, "native-function-arity")
		}
		if errors.Is(r.nativeFault, errNativeResource) {
			return nativeFailureQuery(text, reason, what)
		}
		span := r.nativeFaultSpan
		if span.Empty() {
			span = plan.Span{Start: 0, End: len(text)}
		}
		r.q = &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Span: plan.Span{Start: 0, End: len(text)}, Source: &plan.Source{Kind: plan.SourceNone}}, Blocks: []*plan.Opaque{{Span: span, Lang: plan.KQL, Text: text[span.Start:span.End], Reason: reason, What: what}}}
	}
	r.finish()
	if r.nativeBudget == nil || !r.nativeExpanded {
		return plan.Finish(r.q, r.timeNames()...)
	}
	out, err := plan.FinishNative(r.q, r.nativeBudget, r.timeNames()...)
	if err != nil {
		return nativeResourceQuery(text)
	}
	return out
}

type reader struct {
	q    *plan.Query
	lets map[string]*plan.Let
	// comments are placed after everything else is known.
	comments []comment
	prose    []plan.Span
	hasQuery bool
	// queryStart is where the main query statement starts.
	queryStart int
	// headless is set when the query starts with a pipe.
	headless bool
	// repaired is set once the note about typographic quotes is there.
	repaired bool
	// rest is where a further query starts, -1 when there is none.
	rest int
	// made holds the columns the query made so far, for binding and output-name
	// decisions that depend on the columns available at a step.
	made map[string]bool
	// madeAll: a step may have made any column (plan.Defines).
	madeAll bool
	// named are the columns made before each "as" step.
	named map[string]madeColumns
	// params are the parameters of the function whose body is being read, by
	// name and type: they hide bindings of the same name outside it, and a
	// tabular type says the parameter is a table.
	params map[string]string
	// order holds the sort inside the partition that a dedup was read from.
	order map[*plan.Dedup][]plan.SortKey
	// placed are the dedups read from the block that numbers the rows.
	placed map[plan.Stage]bool
	// first are the dedups read from the block of the first row of each key.
	first map[plan.Stage]bool
	// ends are the stages behind which the order ends.
	ends map[plan.Stage]bool
	// copies are the steps that state the key of a join's right side.
	copies map[plan.Stage]bool
	// failed names what made the step being read fail, when that is more
	// precise than its command.
	failed string
	// nativeFuncs contains scalar function bodies already encountered in source order.
	nativeFuncs              map[string]*nativeFunction
	nativeArities            map[string]*nativeFunction
	nativeBySpan             map[plan.Span]*nativeFunction
	nativeLocalFuncs         map[string]*nativeFunction
	nativeDefinition         *nativeFunction
	ctx                      context.Context
	nativeExpansionLeft      int
	nativeHooks              *nativeHooks
	nativeExpansionCount     int
	nativeLowerFailureRule   int
	nativeLowerFailureSpan   plan.Span
	nativeLowerFailureDetail string
	nativeBudget             *nativeBudget
	nativeFrame              *nativeFrame
	nativeTxn                *nativeExpansionTxn
	nativeFault              error
	nativeFaultSpan          plan.Span
	nativePending            map[*nativeFunction]bool
	nativeExpanded           bool
}

func nativeResourceQuery(text string) *plan.Query {
	return nativeFailureQuery(text, plan.Resource, "native-expansion")
}

func nativeFailureQuery(text string, reason plan.Reason, what string) *plan.Query {
	span := plan.Span{Start: 0, End: len(text)}
	return &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Span: span, Source: &plan.Source{Kind: plan.SourceNone}}, Blocks: []*plan.Opaque{{Span: span, Lang: plan.KQL, Text: text, Reason: reason, What: what}}}
}

func (r *reader) block(span plan.Span, reason plan.Reason, what string) {
	r.q.Blocks = append(r.q.Blocks, &plan.Opaque{Span: span, Lang: plan.KQL, Text: r.q.Text[span.Start:span.End], Reason: reason, What: what})
}

// fenceLine reports whether a line is a Markdown fence, with or without a
// language tag.
func fenceLine(line string) bool {
	if !strings.HasPrefix(line, "```") {
		return false
	}
	return !strings.Contains(strings.TrimSpace(line[3:]), "`")
}

// scan splits the text into comments, queries and other text.
func (r *reader) scan() {
	text := r.q.Text
	proseStart, proseEnd := -1, -1
	flush := func() {
		if proseStart >= 0 {
			span := plan.Span{Start: proseStart, End: proseEnd}
			r.prose = append(r.prose, span)
			proseStart = -1
		}
	}
	starts := startFinder{text: text}
	first := 0
	if strings.HasPrefix(text, byteOrderMark) {
		first = len(byteOrderMark)
		r.q.Skipped = append(r.q.Skipped, plan.Span{End: first})
	}
	fenced, afterFence, querySinceFence := false, false, false
	for i := first; i < len(text); {
		if n := isSpaceAt(text, i); n > 0 {
			i += n
			continue
		}
		line := text[i:lineEnd(text, i)]
		trimmed := strings.TrimSpace(line)
		if fenceLine(trimmed) {
			switch {
			case fenced:
				fenced, afterFence = false, true
			case querySinceFence:
				// A fence line after a query closes the fence the text starts in.
				afterFence = true
			default:
				fenced, afterFence = true, false
			}
			querySinceFence = false
			flush()
			end := lineEnd(text, i)
			if proseStart < 0 {
				proseStart = i
			}
			proseEnd = trimRight(text, i, end)
			i = end
			continue
		}
		switch {
		case strings.HasPrefix(text[i:], "//"):
			flush()
			end := lineEnd(text, i)
			r.comments = append(r.comments, comment{start: i, end: commentEnd(text, end), own: ownLine(text, i)})
			i = end
		case strings.HasPrefix(text[i:], "/*"):
			flush()
			end := len(text)
			if n := strings.Index(text[i+2:], "*/"); n >= 0 {
				end = i + n + 4
			} else {
				r.q.Draft = true
			}
			r.prose = append(r.prose, plan.Span{Start: i, End: trimRight(text, i, end)})
			i = end
		case starts.query(i) && !afterFence:
			flush()
			i = r.chunk(i)
			querySinceFence = true
		default:
			end := lineEnd(text, i)
			if proseStart < 0 {
				proseStart = i
			}
			proseEnd = trimRight(text, i, end)
			i = end
		}
	}
	flush()
	if r.rest >= 0 {
		// What follows the further query is part of its block.
		r.prose = before(r.prose, r.rest)
		n := sort.Search(len(r.comments), func(i int) bool { return r.comments[i].start >= r.rest })
		r.comments = r.comments[:n]
	}
}

func before(spans []plan.Span, end int) []plan.Span {
	var out []plan.Span
	for _, span := range spans {
		if span.Start < end {
			out = append(out, span)
		}
	}
	return out
}

// chunk reads the query text that starts at from and returns where it ends.
func (r *reader) chunk(from int) int {
	c := lexChunk(r.q.Text, from)
	if len(c.toks) == 0 {
		return lineEnd(r.q.Text, from) + 1
	}
	if len(c.repaired) > 0 && !r.repaired {
		r.repaired = true
		r.q.Notes = append(r.q.Notes, plan.Notef(c.repaired[0], "repaired-input", "Typographic quotes were read as plain quotes."))
	}
	// Native callbacks are borrowed. Build independent function records before
	// the legacy statement reader consumes this chunk, and discard all of them
	// when the native parser rejects any part of it.
	if len(c.repaired) == 0 && hasNativeFunctionDeclaration(c.toks) {
		found, err := collectNativeFunctions(r.ctx, r.q.Text[from:c.end], from, r)
		if err != nil {
			reason, what := plan.Unreadable, "native-syntax"
			if errors.Is(err, native.ErrSyntaxResource) || errors.Is(err, errNativeResource) {
				reason = plan.Resource
			} else if !errors.Is(err, native.ErrInvalidSyntax) {
				what = "reader-failure"
			}
			span := plan.Span{Start: from, End: c.end}
			r.q.Blocks = append(r.q.Blocks, &plan.Opaque{
				Span: span, Lang: plan.KQL, Text: r.q.Text[span.Start:span.End], Reason: reason,
				What: what, SyntaxFailure: errors.Is(err, native.ErrInvalidSyntax),
			})
			return c.end
		} else {
			r.nativeBySpan = found
		}
	}
	p := newParser(r, c.toks)
	var kept []plan.Span // statements kept as a whole
	for i := 0; i < len(c.toks); {
		j := p.find(i, len(c.toks), ";")
		if j > i {
			span, whole, next := r.statement(p.sub(i, j))
			if whole {
				kept = append(kept, span)
			}
			if next < j {
				i = next
				continue
			}
		}
		i = j + 1
	}
	inKept := func(start int) bool {
		n := sort.Search(len(kept), func(i int) bool { return kept[i].End > start })
		return n < len(kept) && kept[n].Start <= start
	}
	for _, cm := range c.comments {
		if !inKept(cm.start) {
			r.comments = append(r.comments, cm)
		}
	}
	for _, span := range c.blocks {
		if !inKept(span.Start) {
			r.prose = append(r.prose, span)
		}
	}
	rest := strings.TrimSpace(r.q.Text[c.end:])
	if rest == "" || onlyComments(rest) {
		last := c.toks[len(c.toks)-1]
		if c.open || last.text != ";" && expectsOperand(c.toks, r.q.Text) {
			r.q.Draft = true
		}
	}
	return c.end
}

func hasNativeFunctionDeclaration(tokens []token) bool {
	for i := 0; i+3 < len(tokens); i++ {
		if tokens[i].text != "let" {
			continue
		}
		nameEnd := i + 1
		if tokens[nameEnd].kind == tIdent {
			nameEnd++
		} else if tokens[nameEnd].text == "[" && nameEnd+2 < len(tokens) && tokens[nameEnd+1].kind == tString && tokens[nameEnd+2].text == "]" {
			nameEnd += 3
		} else {
			continue
		}
		if nameEnd+1 >= len(tokens) || tokens[nameEnd].text != "=" || tokens[nameEnd+1].text != "(" {
			continue
		}
		depth := 0
		for j := nameEnd + 1; j < len(tokens); j++ {
			switch tokens[j].text {
			case "(":
				depth++
			case ")":
				depth--
				if depth == 0 && j+1 < len(tokens) && tokens[j+1].text == "{" {
					return true
				}
			}
		}
	}
	return false
}

func onlyComments(text string) bool {
	for text != "" {
		if !strings.HasPrefix(text, "//") {
			return false
		}
		text = strings.TrimSpace(text[lineEnd(text, 0):])
	}
	return true
}

// statement reads one statement. whole is true when the statement is kept as
// one block of text, comments included. next is the token where the next
// statement starts; a let statement without a semicolon ends before the tokens
// that follow its value.
func (r *reader) statement(p *parser) (span plan.Span, whole bool, next int) {
	span = p.span(p.pos, p.end)
	first := p.peek()
	switch {
	case r.rest >= 0:
		return span, true, p.end
	case r.hasQuery && first.text == "|":
		// Steps that follow text between two steps go on with the query.
		r.q.Root.Stages = append(r.q.Root.Stages, p.pipeline().Stages...)
	case r.hasQuery:
		starts := startFinder{text: r.q.Text}
		switch {
		case starts.query(span.Start):
			// A further query: the rest of the text is one block.
			r.rest = span.Start
			span.End = trimRight(r.q.Text, span.Start, len(r.q.Text))
			r.block(span, plan.NotMapped, plan.WhatStatement)
		case ownLine(r.q.Text, span.Start):
			r.prose = append(r.prose, span)
		default:
			r.block(span, plan.Unreadable, whatProse)
		}
		return span, true, p.end
	case first.text == "let" && first.kind == tIdent:
		r.let(p)
		return span, false, p.pos
	case first.kind == tIdent && (first.text == "set" || first.text == "declare" || first.text == "alias" || first.text == "restrict"):
		r.block(span, plan.NotMapped, first.text)
		return span, true, p.end
	default:
		r.hasQuery, r.queryStart, r.headless = true, span.Start, first.text == "|"
		root := p.pipeline()
		r.q.Root.Source, r.q.Root.Stages = root.Source, root.Stages
	}
	return span, false, p.end
}

// finish places the comments and the other text, and handles a text in which
// there is no query.
func (r *reader) finish() {
	q := r.q
	if !r.hasQuery && len(q.Lets) == 0 && len(q.Blocks) == 0 && len(r.prose) > 0 {
		q.Root.Stages = []plan.Stage{&plan.Opaque{Span: q.Root.Span, Lang: plan.KQL, Text: q.Text, Reason: plan.Unreadable, What: whatProse}}
		return
	}
	if !r.hasQuery && len(q.Lets) > 0 && len(q.Blocks) == 0 {
		// Bindings without a query: the query is still to come.
		q.Draft = true
	}
	r.textAround()
	r.placeComments()
	sort.SliceStable(q.Blocks, func(i, j int) bool { return q.Blocks[i].Start < q.Blocks[j].Start })
}

// textAround keeps the text that stands around the query as comments.
func (r *reader) textAround() {
	sort.Slice(r.prose, func(i, j int) bool { return r.prose[i].Start < r.prose[j].Start })
	// A query that starts with a pipe has lost its source: a line of text
	// right before it may be that source.
	source := -1
	if r.headless {
		for i, span := range r.prose {
			if c := r.q.Text[span.Start]; span.End <= r.queryStart && c != '#' && c != '/' &&
				strings.Count(r.q.Text[span.End:r.queryStart], "\n") == 1 {
				source = i
			}
		}
	}
	lines, at := 0, plan.Span{}
	for i, span := range r.prose {
		if i == source {
			r.block(span, plan.Unreadable, whatProse)
			continue
		}
		r.block(span, plan.Comment, whatProse)
		lines += 1 + strings.Count(r.q.Text[span.Start:span.End], "\n")
		if at.Empty() {
			at = span
		}
	}
	switch {
	case lines == 1:
		r.q.Notes = append(r.q.Notes, plan.Notef(at, "not-query-text", "1 line that is not KQL is kept as a comment."))
	case lines > 1:
		r.q.Notes = append(r.q.Notes, plan.Notef(at, "not-query-text", "%d lines that are not KQL are kept as comments.", lines))
	}
}

func (r *reader) placeComments() {
	q := r.q
	sort.Slice(r.comments, func(i, j int) bool { return r.comments[i].start < r.comments[j].start })
	// The data source ends here; a carrier after it is a step.
	after := len(q.Text) + 1
	if r.hasQuery {
		if after = r.queryStart; !q.Root.Source.Span.Empty() {
			after = q.Root.Source.End
		}
	}
	units := plan.Units(q)
	ends := make([]int, len(units)) // largest end of the units up to here
	for i, u := range units {
		ends[i] = u.End
		if i > 0 && ends[i-1] > u.End {
			ends[i] = ends[i-1]
		}
	}
	inside := func(at int) bool {
		n := sort.Search(len(units), func(i int) bool { return units[i].Start > at })
		return n > 0 && ends[n-1] > at
	}
	var steps []plan.Stage
	for i := 0; i < len(r.comments); {
		j := i + 1
		for j < len(r.comments) && r.comments[i].own && r.comments[j].own &&
			strings.Count(q.Text[r.comments[j-1].end:r.comments[j].start], "\n") == 1 &&
			strings.TrimSpace(q.Text[r.comments[j-1].end:r.comments[j].start]) == "" {
			j++
		}
		run := r.comments[i:j]
		contents := make([]string, len(run))
		for k, c := range run {
			contents[k] = q.Text[c.start+2 : c.end]
		}
		for _, item := range carry.Lines(contents) {
			span := plan.Span{Start: run[item.From].start, End: run[item.To-1].end}
			if item.Header {
				q.Skipped = append(q.Skipped, span)
				continue
			}
			node := item.Node
			node.Span = span
			if node.Lang == "" {
				node.Lang = plan.KQL
			}
			step := node.Carrier && node.Reason != plan.DataSource && node.Reason != plan.Metadata && node.Reason != plan.Comment
			if step && span.Start >= after && !inside(span.Start) {
				steps = append(steps, node)
				continue
			}
			q.Blocks = append(q.Blocks, node)
		}
		i = j
	}
	if len(steps) > 0 {
		q.Root.Stages = append(q.Root.Stages, steps...)
		sort.SliceStable(q.Root.Stages, func(i, j int) bool { return q.Root.Stages[i].Pos().Start < q.Root.Stages[j].Pos().Start })
	}
}

// Where a query can start: text before it, and after it, is not KQL.
var (
	startLet     = regexp.MustCompile(`^let\s+([\p{L}_$][\p{L}\p{N}_]*|\['[^'\n]*'\]|\["[^"\n]*"\])?\s*(=|$)`)
	startSet     = regexp.MustCompile(`^(set\s+[\w.]+\s*(=[^;\n]*)?;|declare\s+(query_parameters|pattern)\b|(alias|restrict)\s+(database|access)\b)`)
	startPipe    = regexp.MustCompile(`^\|\s*(where|filter|extend|project|summarize|sort|order|top|take|limit|distinct|count|join|union|lookup|mv-expand|mvexpand|mv-apply|parse|search|render|serialize|as|getschema|evaluate|make-series|invoke|partition)\b`)
	startKeyword = regexp.MustCompile(`^((union|search|find|print)(\s|\(|$)|range\s+\w+\s+from\b|(datatable|externaldata|materialize)\s*(\(|$))`)
	startOther   = regexp.MustCompile(`^(\(|\[['"]|(database|cluster|workspace|app|table)\s*\()`)
	startName    = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*\s*`)
)

type startFinder struct {
	text string
	// next caches the first line after nextFrom that is neither empty nor a comment.
	nextAt, nextFrom int
}

// following returns the first text after from that is neither white space nor
// a line comment.
func (s *startFinder) following(from int) string {
	if s.nextAt == 0 || from < s.nextFrom || from > s.nextAt {
		i := from
		for i < len(s.text) {
			if n := isSpaceAt(s.text, i); n > 0 {
				i += n
			} else if strings.HasPrefix(s.text[i:], "//") {
				i = lineEnd(s.text, i)
			} else {
				break
			}
		}
		s.nextFrom, s.nextAt = from, i
	}
	return s.text[s.nextAt:]
}

func (s *startFinder) query(i int) bool {
	end := lineEnd(s.text, i)
	line := strings.TrimRight(s.text[i:end], " \t\r")
	if startLet.MatchString(line) || startSet.MatchString(line) || startPipe.MatchString(line) || startKeyword.MatchString(line) || startOther.MatchString(line) {
		return true
	}
	name := startName.FindString(line)
	if name == "" {
		return false
	}
	rest := line[len(name):]
	if strings.HasPrefix(rest, "(") {
		depth := 0
		for k := 0; k < len(rest); k++ {
			switch rest[k] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					rest = strings.TrimSpace(rest[k+1:])
					k = len(rest) + len(line)
				}
			}
		}
		if depth > 0 {
			return strings.HasSuffix(line, "(") || strings.HasSuffix(line, ",")
		}
	}
	switch {
	case strings.HasPrefix(rest, "|"):
		return startPipe.MatchString(rest)
	case strings.HasPrefix(rest, ";"):
		return true
	case rest == "" || strings.HasPrefix(rest, "//"):
		next := s.following(end)
		if next == "" {
			// A table name alone is a query only when it is all there is.
			return strings.TrimSpace(s.text[:i]) == "" || onlyComments(strings.TrimSpace(s.text[:i]))
		}
		return next[0] == '|' || next[0] == ';'
	}
	return false
}
