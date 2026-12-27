package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// maxDepth bounds the nesting of brackets, operators and sub-queries.
const maxDepth = 600

// failure stops the parse of one step or item.
type failure struct{ reason plan.Reason }

// parser reads a range of the tokens of one chunk.
type parser struct {
	r        *reader
	src      string
	toks     []token
	match    []int // for an opening bracket, the index of its closing one
	pos, end int
	depth    int
	// search reads the predicate of a search step.
	search, searchCS bool
	// aggregateExpression discovers built-in aggregate calls while reading a
	// summarize expression. It belongs to the local parser copy, not the reader.
	aggregateExpression bool
}

func newParser(r *reader, toks []token) *parser {
	match := make([]int, len(toks))
	var open []int
	for i, t := range toks {
		match[i] = i
		if t.kind != tOp {
			continue
		}
		switch t.text {
		case "(", "[", "{":
			match[i] = len(toks)
			open = append(open, i)
		case ")", "]", "}":
			if len(open) > 0 {
				match[open[len(open)-1]] = i
				open = open[:len(open)-1]
			}
		}
	}
	return &parser{r: r, src: r.q.Text, toks: toks, match: match, end: len(toks)}
}

// sub returns a parser for the tokens [i, j).
func (p *parser) sub(i, j int) *parser {
	c := *p
	if j < i {
		j = i
	}
	c.pos, c.end = i, j
	return &c
}

func (p *parser) peekAt(k int) token {
	if i := p.pos + k; i >= 0 && i < p.end {
		return p.toks[i]
	}
	return token{kind: tEOF}
}

func (p *parser) peek() token { return p.peekAt(0) }

func (p *parser) done() bool { return p.pos >= p.end }

func (p *parser) next() token {
	t := p.peek()
	if t.kind == tEOF {
		p.fail()
	}
	p.pos++
	return t
}

func (p *parser) fail()      { panic(failure{plan.Unreadable}) }
func (p *parser) notMapped() { panic(failure{plan.NotMapped}) }

// is reports whether the next token is this word or operator.
func (p *parser) is(text string) bool {
	t := p.peek()
	return (t.kind == tIdent || t.kind == tOp) && t.text == text
}

func (p *parser) accept(text string) bool {
	if p.is(text) {
		p.pos++
		return true
	}
	return false
}

func (p *parser) expect(text string) {
	if !p.accept(text) {
		p.fail()
	}
}

func (p *parser) span(i, j int) plan.Span {
	if i >= j || i >= len(p.toks) {
		return plan.Span{}
	}
	return plan.Span{Start: p.toks[i].start, End: p.toks[j-1].end}
}

// since is the span from token i to the last one read.
func (p *parser) since(i int) plan.Span { return p.span(i, p.pos) }

func (p *parser) text(i, j int) string {
	s := p.span(i, j)
	return p.src[s.Start:s.End]
}

// find returns the index of the first of the words or operators in [i, j)
// that is not inside brackets, or j.
func (p *parser) find(i, j int, texts ...string) int {
	for k := i; k < j; k++ {
		t := p.toks[k]
		if t.kind != tOp && t.kind != tIdent {
			continue
		}
		for _, text := range texts {
			if t.text == text {
				return k
			}
		}
		if p.match[k] > k {
			k = p.match[k]
		}
	}
	return j
}

// split cuts [i, j) at every separator outside brackets.
func (p *parser) split(i, j int, sep string) [][2]int {
	var out [][2]int
	for {
		k := p.find(i, j, sep)
		out = append(out, [2]int{i, k})
		if k >= j {
			return out
		}
		i = k + 1
	}
}

// group returns the inside of the bracket at the next token and moves past it.
func (p *parser) group() *parser {
	if t := p.peek(); t.kind != tOp || t.text != "(" && t.text != "[" && t.text != "{" {
		p.fail()
	}
	close := p.match[p.pos]
	if close >= p.end {
		p.fail()
	}
	inner := p.sub(p.pos+1, close)
	inner.depth++
	if inner.depth > maxDepth {
		p.fail()
	}
	p.pos = close + 1
	return inner
}

// word reads a command name, joining the parts of a hyphenated one
// (project-away, mv-expand).
func (p *parser) word() string {
	t := p.peek()
	if t.kind != tIdent {
		return ""
	}
	p.pos++
	out := t.text
	for {
		dash, part := p.peek(), p.peekAt(1)
		if dash.text != "-" || dash.kind != tOp || part.kind != tIdent ||
			p.toks[p.pos-1].end != dash.start || dash.end != part.start {
			return out
		}
		out += "-" + part.text
		p.pos += 2
	}
}

// name reads a column or table name: an identifier or ['a quoted name'].
func (p *parser) name() string {
	t := p.peek()
	if t.kind == tIdent || t.kind == tSpan || t.kind == tNumber {
		p.pos++
		return t.text
	}
	if t.text == "[" && p.peekAt(1).kind == tString && p.peekAt(2).text == "]" {
		p.pos += 3
		return p.toks[p.pos-2].text
	}
	p.fail()
	return ""
}

// columnName reads a name as a step result: a member path a.b names the
// column a_b, a quoted name stays as written.
func (p *parser) columnName() string {
	if p.peek().kind != tIdent {
		return p.name()
	}
	name := p.name()
	for p.accept(".") {
		name += "_" + p.name()
	}
	return name
}

// pattern reads a name with wildcards (Processes*, *_s).
func (p *parser) pattern() (string, bool) {
	if p.is("[") {
		return p.name(), false
	}
	var b strings.Builder
	glob := false
	last := -1
	for {
		t := p.peek()
		if last >= 0 && t.start != last {
			break
		}
		if t.kind == tOp && t.text == "*" {
			glob = true
		} else if t.kind == tOp && t.text == "." && last >= 0 {
		} else if t.kind != tIdent && t.kind != tNumber && t.kind != tSpan {
			break
		}
		b.WriteString(p.src[t.start:t.end])
		last = t.end
		p.pos++
		if p.done() {
			break
		}
	}
	if b.Len() == 0 {
		p.fail()
	}
	return b.String(), glob
}

// try runs fn and returns why it failed, "" when it did not.
func try(fn func()) (reason plan.Reason) {
	defer func() {
		if v := recover(); v != nil {
			f, ok := v.(failure)
			if !ok {
				panic(v)
			}
			reason = f.reason
		}
	}()
	fn()
	return ""
}
