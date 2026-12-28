// Package spl reads the Splunk Search Processing Language into the shared plan.
package spl

import (
	"regexp"
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// maxDepth bounds the nesting of brackets and parentheses the reader follows.
const maxDepth = 200

type reader struct {
	text string
	// masked is text with every comment replaced by white space, so that
	// offsets stay the same and no later pass has to know about comments.
	masked   string
	q        *plan.Query
	carriers []*plan.Opaque
	// internal has the column lists of fields, which keep the internal fields
	// although they do not name them: true where the list does not name the
	// time, false once it does.
	internal map[*plan.Project]bool
	// foreign are runs of lines written as comments of other languages.
	foreign []plan.Span
	depth   int
	// sequences holds what each sequence read from a transaction was, for
	// the ones that turn out to be none.
	sequences map[*plan.Sequence]*plan.Opaque
	// appended are the unions that append rows behind those there are.
	appended map[*plan.Union]bool
}

// Read reads an SPL query. It returns a plan for every input.
func Read(text string) *plan.Query {
	return admitNativeStatisticalOptionFailures(read(text, true))
}

// read is Read; the forms of emulated functions are made with emulated off.
func read(text string, withEmulated bool) *plan.Query {
	q := &plan.Query{Lang: plan.SPL, Text: text}
	r := &reader{text: text, q: q, sequences: map[*plan.Sequence]*plan.Opaque{}, internal: map[*plan.Project]bool{}, appended: map[*plan.Union]bool{}}
	scan := r.scan()
	q.Draft = scan.open
	rest := r.furtherQuery()
	q.Root = r.pipeline(0, rest.Start, true)
	r.placeCarriers()
	r.placeProse(rest)
	r.dropHeld()
	sort.SliceStable(q.Blocks, func(i, j int) bool { return q.Blocks[i].Start < q.Blocks[j].Start })
	for _, p := range append([]*plan.Pipeline{q.Root}, subPipelines(q.Root, nil)...) {
		namedRenames(p.Stages)
	}
	for _, p := range plan.Pipelines(q) {
		p.Stages = r.joinedSequences(p.Stages)
	}
	idioms(q)
	if withEmulated {
		emulated(q)
	}
	return plan.Finish(q, timeField)
}

type scanResult struct {
	// open: the text ends inside a string, a comment, a macro or a bracket.
	open bool
}

// scan finds comments, masks them and records them as blocks or carriers, and
// tells whether the text ends inside something.
func (r *reader) scan() scanResult {
	masked := []byte(r.text)
	var res scanResult
	brackets, parens := 0, 0
	mask := func(from, to int) {
		for i := from; i < to; i++ {
			if masked[i] != '\n' {
				masked[i] = ' '
			}
		}
	}
	t := r.text
	lineStart := true
	for i := 0; i < len(t); i++ {
		if lineStart && !isSpace(t[i]) {
			lineStart = false
			if end := foreignEnd(t, i); end > i {
				r.addForeign(i, end)
				mask(i, end)
				i = end - 1
				continue
			}
		}
		if t[i] == '\n' {
			lineStart = true
		}
		switch {
		case strings.HasPrefix(t[i:], "```"):
			end := strings.Index(t[i+3:], "```")
			if end < 0 {
				res.open = true
				r.block(carry.Block(t[i+3:]), i, len(t))
				mask(i, len(t))
				i = len(t)
				continue
			}
			stop := i + 3 + end + 3
			// Backticks that end the line with the closing ones close too.
			run := stop
			for run < len(t) && t[run] == '`' {
				run++
			}
			if run == len(t) || t[run] == '\n' {
				stop = run
			}
			r.block(carry.Block(t[i+3:i+3+end]), i, stop)
			mask(i, stop)
			i = stop - 1
		case t[i] == '"':
			end := stringEnd(t, i)
			if end < 0 {
				res.open = true
				i = len(t)
				continue
			}
			i = end - 1
		case t[i] == '`':
			end := macroEnd(t, i)
			if end < 0 {
				res.open = true
				i = len(t)
				continue
			}
			if content, ok := commentMacro(t[i+1 : end-1]); ok {
				r.block(carry.Item{Node: &plan.Opaque{Reason: plan.Comment, Text: content}}, i, end)
				mask(i, end)
			} else if text, ok := remark(t[i+1:end-1], t[:i]); ok {
				r.block(carry.Item{Node: &plan.Opaque{Reason: plan.Comment, Text: text}}, i, end)
				mask(i, end)
			}
			i = end - 1
		case t[i] == '\\' && i+1 < len(t) && strings.IndexByte("\"\\|[]`", t[i+1]) >= 0:
			i++
		case t[i] == '[':
			brackets++
		case t[i] == ']':
			brackets--
		case t[i] == '(':
			parens++
		case t[i] == ')':
			parens--
		}
	}
	r.masked = string(masked)
	res.open = res.open || brackets > 0 || parens > 0
	return res
}

func (r *reader) block(item carry.Item, from, to int) {
	span := plan.Span{Start: from, End: to}
	if item.Header {
		r.q.Skipped = append(r.q.Skipped, span)
		return
	}
	node := item.Node
	node.Span = span
	if node.Lang == "" {
		node.Lang = plan.SPL
	}
	// A space keeps a backtick of a comment from its closing marker.
	if node.Reason == plan.Comment && node.Lang == plan.SPL {
		if strings.HasPrefix(node.Text, " `") {
			node.Text = node.Text[1:]
		}
		if strings.HasSuffix(node.Text, "` ") {
			node.Text = node.Text[:len(node.Text)-1]
		}
	}
	// Prose kept by an earlier translation is written as a comment; it reads
	// back as what it was.
	if node.Reason == plan.Comment && node.What == "" && node.Lang == plan.SPL && proseMarked(node.Text) {
		node.What = whatProse
	}
	switch {
	case node.Carrier && node.Reason != plan.DataSource && node.Reason != plan.Metadata && node.Reason != plan.Comment:
		r.carriers = append(r.carriers, node)
	default:
		r.q.Blocks = append(r.q.Blocks, node)
	}
}

// placeCarriers puts every carried step into the innermost pipeline around
// it. A carrier before the first command, or inside a step, stays a block.
func (r *reader) placeCarriers() {
	first := len(r.text) - len(strings.TrimLeft(r.masked, " \t\r\n\f"))
	for _, c := range r.carriers {
		target := r.q.Root
		// Only pipelines the plan holds: a subsearch read and then kept as
		// text would lose the carrier.
		for _, p := range subPipelines(r.q.Root, nil) {
			if p.Start <= c.Start && c.End <= p.End && p.End-p.Start < target.End-target.Start {
				target = p
			}
		}
		inside := c.Start < first
		at := len(target.Stages)
		for i, st := range target.Stages {
			s := st.Pos()
			if s.Start <= c.Start && c.End <= s.End {
				inside = true
			}
			if s.Start >= c.End && i < at {
				at = i
			}
		}
		if inside {
			r.q.Blocks = append(r.q.Blocks, c)
			continue
		}
		target.Stages = append(target.Stages[:at], append([]plan.Stage{c}, target.Stages[at:]...)...)
	}
}

// subPipelines lists the pipelines below p.
func subPipelines(p *plan.Pipeline, out []*plan.Pipeline) []*plan.Pipeline {
	var below []*plan.Pipeline
	if p.Source != nil {
		below = p.Source.Sub
	}
	for _, st := range p.Stages {
		below = append(below[:len(below):len(below)], plan.SubPipelines(st)...)
	}
	for _, s := range below {
		out = subPipelines(s, append(out, s))
	}
	return out
}

// stringEnd returns the offset behind the quoted string that starts at i, or
// -1 when it does not end.
func stringEnd(t string, i int) int {
	quote := t[i]
	for j := i + 1; j < len(t); j++ {
		switch t[j] {
		case '\\':
			j++
		case quote:
			return j + 1
		}
	}
	return -1
}

// macroEnd returns the offset behind the macro that starts with the backtick
// at i, or -1. Backticks inside quoted arguments do not end it.
func macroEnd(t string, i int) int {
	depth := 0
	for j := i + 1; j < len(t); j++ {
		switch t[j] {
		case '(':
			depth++
		case ')':
			depth--
		case '"':
			if depth > 0 {
				end := stringEnd(t, j)
				if end < 0 {
					return -1
				}
				j = end - 1
			}
		case '`':
			return j + 1
		}
	}
	return -1
}

// remark reads text between backticks that says something in the middle of a
// step: no macro has a space in its name, and a macro named comment: is a
// remark. One that is a whole step is kept as that step.
func remark(body, before string) (string, bool) {
	body = strings.TrimSpace(body)
	text, comment := strings.CutPrefix(body, "comment:")
	name, _, _ := strings.Cut(body, "(")
	if !comment && !strings.ContainsAny(strings.TrimSpace(name), " \t\n") {
		return "", false
	}
	if strings.HasSuffix(strings.TrimSpace(before), "|") {
		return "", false
	}
	return strings.TrimSpace(text), true
}

// commentMacro reads the text of the comment macro.
func commentMacro(body string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(body), "comment(")
	if !ok || !strings.HasSuffix(rest, ")") {
		return "", false
	}
	rest = strings.TrimSpace(strings.TrimSuffix(rest, ")"))
	if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
		rest = evalString(rest[1 : len(rest)-1])
	}
	return rest, true
}

// tagFilter is a LogScale filter on a tag field (#type=x): query text of
// another language, not a comment.
var tagFilter = regexp.MustCompile(`^#[A-Za-z_][A-Za-z0-9_.]*\s*!?=`)

// foreignEnd returns where the comment of another language that starts a line
// at i ends, or i when there is none. SPL has no such comments: the lines are
// not read as search terms.
func foreignEnd(t string, i int) int {
	line := t[i:]
	if n := strings.IndexByte(line, '\n'); n >= 0 {
		line = line[:n]
	}
	line = strings.TrimRight(line, " \t\r")
	marked := func(mark string) bool {
		return line == mark || strings.HasPrefix(line, mark+" ") || strings.HasPrefix(line, mark+"\t")
	}
	switch {
	case tagFilter.MatchString(line):
		return i
	case strings.HasPrefix(line, "/*"):
		if n := strings.Index(t[i+2:], "*/"); n >= 0 {
			return i + 2 + n + 2
		}
	case marked("#"), strings.HasPrefix(line, "##"), strings.HasPrefix(line, "//"), strings.HasPrefix(line, "--"):
		return i + len(line)
	}
	return i
}

// addForeign records a line, joining it to the run before it.
func (r *reader) addForeign(from, to int) {
	if n := len(r.foreign); n > 0 && strings.TrimSpace(r.text[r.foreign[n-1].End:from]) == "" {
		r.foreign[n-1].End = to
		return
	}
	r.foreign = append(r.foreign, plan.Span{Start: from, End: to})
}

// querySelector is how another query starts: with a search of its own.
var querySelector = regexp.MustCompile(`^[(\s]*(search\s|(index|sourcetype|source|eventtype|tag)\s*(=|IN\b))`)

// furtherQuery finds where another query of the same text starts: behind
// lines that are not query text, after query text, with a search of its own.
// The result spans the rest of the text, or is empty.
func (r *reader) furtherQuery() plan.Span {
	end := len(r.text)
	for i, run := range r.foreign {
		if strings.TrimSpace(r.masked[:run.Start]) == "" || !querySelector.MatchString(strings.TrimLeft(r.masked[run.End:], " \t\r\n\f")) {
			continue
		}
		r.foreign = r.foreign[:i]
		return plan.Span{Start: run.Start, End: len(strings.TrimRight(r.text, " \t\r\n\f"))}
	}
	return plan.Span{Start: end, End: end}
}

// placeProse keeps the lines that stand apart from the commands as comments,
// and a further query as one block. Lines inside a command made that command
// unreadable when it was read.
func (r *reader) placeProse(rest plan.Span) {
	noted := false
	for _, run := range r.foreign {
		if inside(r.q.Root, run) {
			continue
		}
		r.q.Blocks = append(r.q.Blocks, &plan.Opaque{Span: run, Lang: plan.SPL, Text: r.text[run.Start:run.End], Reason: plan.Comment, What: whatProse})
		if !noted {
			noted = true
			r.q.Notes = append(r.q.Notes, plan.Note{Code: "not-query-text", Span: run,
				Message: "Lines that are not SPL were kept as comments."})
		}
	}
	if !rest.Empty() {
		r.q.Blocks = append(r.q.Blocks, &plan.Opaque{Span: rest, Lang: plan.SPL, Text: r.text[rest.Start:rest.End], Reason: plan.NotMapped, What: plan.WhatStatement})
	}
}

// dropHeld removes the comments that a kept step holds in its text already.
func (r *reader) dropHeld() {
	kept := r.q.Blocks[:0]
	for _, block := range r.q.Blocks {
		held := false
		if block.Reason == plan.Comment {
			for _, p := range append([]*plan.Pipeline{r.q.Root}, subPipelines(r.q.Root, nil)...) {
				for _, st := range p.Stages {
					o, ok := st.(*plan.Opaque)
					held = held || ok && o.Start <= block.Start && block.End <= o.End && strings.Contains(o.Text, block.Text)
				}
			}
		}
		if !held {
			kept = append(kept, block)
		}
	}
	r.q.Blocks = kept
}

// whatProse marks lines that are not query text.
const whatProse = "prose"

// proseMarked reports whether a comment starts with another syntax's comment
// mark.
func proseMarked(text string) bool {
	for _, mark := range []string{"#", "//", "--", "/*"} {
		if strings.HasPrefix(text, mark) {
			return true
		}
	}
	return false
}

// inside reports whether a step or the data source of p holds span.
func inside(p *plan.Pipeline, span plan.Span) bool {
	holds := func(s plan.Span) bool { return s.Start <= span.Start && span.End <= s.End }
	if p.Source != nil && holds(p.Source.Span) {
		return true
	}
	for _, st := range p.Stages {
		if holds(st.Pos()) {
			return true
		}
	}
	return false
}

// interrupted reports whether such a line stands between the tokens of the
// command in [from, to), outside its subsearches.
func (r *reader) interrupted(from, to int) bool {
	for _, run := range r.foreign {
		if run.Start <= from || run.End >= to {
			continue
		}
		depth := 0
		for i := from; i < run.Start; i++ {
			switch r.masked[i] {
			case '"':
				if end := stringEnd(r.masked, i); end > 0 {
					i = end - 1
				}
			case '\\':
				i++
			case '[':
				depth++
			case ']':
				depth--
			}
		}
		if depth <= 0 {
			return true
		}
	}
	return false
}

// trim narrows [from, to) to its first and last byte that is not white space.
func (r *reader) trim(from, to int) (int, int) {
	for from < to && isSpace(r.masked[from]) {
		from++
	}
	for to > from && isSpace(r.masked[to-1]) {
		to--
	}
	return from, to
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' }

// split returns the offsets of the pipes of [from, to) that are outside
// strings, macros and brackets.
func (r *reader) split(from, to int) []int {
	var pipes []int
	depth := 0
	t := r.masked
	for i := from; i < to; i++ {
		switch t[i] {
		case '"':
			end := stringEnd(t, i)
			if end < 0 {
				return pipes
			}
			i = end - 1
		case '`':
			end := macroEnd(t, i)
			if end < 0 {
				return pipes
			}
			i = end - 1
		case '\\':
			if i+1 < to && strings.IndexByte("\"\\|[]`", t[i+1]) >= 0 {
				i++
			}
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth == 0 {
				pipes = append(pipes, i)
			}
		}
	}
	return pipes
}

// pipeline reads the commands of [from, to).
func (r *reader) pipeline(from, to int, top bool) *plan.Pipeline {
	return r.piped(from, to, top, true, false)
}

// subpipeline reads a list of commands applied to rows there already are: each
// is a command, also the first, and none is a search unless it says so.
func (r *reader) subpipeline(from, to int) *plan.Pipeline {
	return r.piped(from, to, false, false, true)
}

// piped reads commands separated by pipes. first is whether the pipeline starts
// with rows of its own, and command whether its first segment is a command also
// without a pipe in front.
func (r *reader) piped(from, to int, top, first, leading bool) *plan.Pipeline {
	p := &plan.Pipeline{Span: plan.Span{Start: from, End: to}, Source: &plan.Source{Kind: plan.SourceNone}}
	pipes := r.split(from, to)
	start := from
	for i := 0; i <= len(pipes); i++ {
		end := to
		if i < len(pipes) {
			end = pipes[i]
		}
		a, b := r.trim(start, end)
		start = end + 1
		if a >= b {
			if i == len(pipes) && i > 0 && top && strings.TrimSpace(r.text[pipes[i-1]+1:to]) == "" {
				r.q.Draft = true
			}
			if i > 0 {
				first = false
			}
			continue
		}
		c := &command{r: r, p: p, span: plan.Span{Start: a, End: b}, first: first, piped: i > 0 || leading}
		if r.interrupted(a, b) {
			c.keep(plan.Unreadable, "foreign-comment")
		} else {
			c.read()
		}
		if top && i == len(pipes) && c.unfinished() {
			r.q.Draft = true
		}
		first = false
	}
	return p
}
