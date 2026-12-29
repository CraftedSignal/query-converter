package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// node is a parsed eval or where expression.
type node struct {
	// op is one of or, xor, and, not, cmp, like, in, + - * / % ., neg,
	// field, str, num, call, macro, sub.
	op         string
	name       string // operator of cmp, function name, field name, literal text
	kids       []*node
	start, end int
	sub        token // the subsearch token of a sub node
}

func (n *node) span() plan.Span { return plan.Span{Start: n.start, End: n.end} }

type evalParser struct {
	r     *reader
	toks  []token
	i     int
	depth int
	xors  int
}

// maxXOR bounds the XOR operators of one expression.
const maxXOR = 4

func (p *evalParser) peek() token {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return token{}
}

func (p *evalParser) next() token {
	t := p.peek()
	p.i++
	return t
}

func (p *evalParser) accept(op string) bool {
	if p.peek().op(op) {
		p.i++
		return true
	}
	return false
}

// boolean operators of where and eval are written in capitals.
func (p *evalParser) keyword(w string) bool { return p.peek().is(tWord, w) }

func join(op string, a, b *node) *node {
	return &node{op: op, kids: []*node{a, b}, start: a.start, end: b.end}
}

func (p *evalParser) expression() (*node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, errSyntax
	}
	left, err := p.conjunction()
	for err == nil && (p.keyword("OR") || p.keyword("XOR")) {
		op := strings.ToLower(p.next().text)
		if op == "xor" {
			// Each XOR writes both operands twice.
			if p.xors++; p.xors > maxXOR {
				return nil, errSyntax
			}
		}
		var right *node
		if right, err = p.conjunction(); err == nil {
			left = join(op, left, right)
		}
	}
	return left, err
}

func (p *evalParser) conjunction() (*node, error) {
	left, err := p.negation()
	for err == nil && p.keyword("AND") {
		p.i++
		var right *node
		if right, err = p.negation(); err == nil {
			left = join("and", left, right)
		}
	}
	return left, err
}

func (p *evalParser) negation() (*node, error) {
	if !p.keyword("NOT") {
		return p.comparison()
	}
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, errSyntax
	}
	t := p.next()
	x, err := p.negation()
	if err != nil {
		return nil, err
	}
	return &node{op: "not", kids: []*node{x}, start: t.start, end: x.end}, nil
}

func (p *evalParser) comparison() (*node, error) {
	left, err := p.sum()
	if err != nil {
		return nil, err
	}
	switch t := p.peek(); {
	case t.kind == tOp && isComparison(t.text):
		p.i++
		right, err := p.sum()
		if err != nil {
			return nil, err
		}
		n := join("cmp", left, right)
		n.name = t.text
		return n, nil
	case t.word("LIKE"):
		p.i++
		right, err := p.sum()
		if err != nil {
			return nil, err
		}
		return join("like", left, right), nil
	case t.word("NOT") && p.i+1 < len(p.toks) && p.toks[p.i+1].word("IN"):
		p.i++
		x, err := p.membership(left)
		if err != nil {
			return nil, err
		}
		return &node{op: "not", kids: []*node{x}, start: x.start, end: x.end}, nil
	case t.word("IN"):
		return p.membership(left)
	}
	return left, nil
}

// membership reads "IN (...)" behind its subject.
func (p *evalParser) membership(left *node) (*node, error) {
	p.i++
	if t := p.peek(); t.kind == tSub {
		p.i++
		return &node{op: "sub", kids: []*node{left}, name: t.text, start: left.start, end: t.end, sub: t}, nil
	}
	if !p.accept("(") {
		return nil, errSyntax
	}
	items, end, err := p.arguments()
	if err != nil {
		return nil, err
	}
	return &node{op: "in", kids: append([]*node{left}, items...), start: left.start, end: end}, nil
}

// arguments reads a comma-separated list up to its closing parenthesis.
func (p *evalParser) arguments() ([]*node, int, error) {
	var out []*node
	for {
		if t := p.peek(); t.op(")") {
			p.i++
			return out, t.end, nil
		}
		if len(out) > 0 && !p.accept(",") {
			return nil, 0, errSyntax
		}
		x, err := p.expression()
		if err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
}

func (p *evalParser) sum() (*node, error) {
	left, err := p.product()
	for err == nil {
		t := p.peek()
		if !t.op("+") && !t.op("-") && !t.op(".") {
			break
		}
		p.i++
		var right *node
		if right, err = p.product(); err == nil {
			left = join(t.text, left, right)
		}
	}
	return left, err
}

func (p *evalParser) product() (*node, error) {
	left, err := p.unary()
	for err == nil {
		t := p.peek()
		if !t.op("*") && !t.op("/") && !t.op("%") {
			break
		}
		p.i++
		var right *node
		if right, err = p.unary(); err == nil {
			left = join(t.text, left, right)
		}
	}
	return left, err
}

func (p *evalParser) unary() (*node, error) {
	t := p.next()
	leaf := func(op, name string) *node { return &node{op: op, name: name, start: t.start, end: t.end} }
	switch {
	case t.op("-"):
		p.depth++
		defer func() { p.depth-- }()
		if p.depth > maxDepth {
			return nil, errSyntax
		}
		x, err := p.unary()
		if err != nil {
			return nil, err
		}
		return &node{op: "neg", kids: []*node{x}, start: t.start, end: x.end}, nil
	case t.op("("):
		x, err := p.expression()
		if err != nil || !p.accept(")") {
			return nil, errSyntax
		}
		return x, nil
	case t.kind == tNumber:
		return leaf("num", t.text), nil
	case t.kind == tString:
		return leaf("str", evalString(t.inner())), nil
	case t.kind == tQuoted:
		return leaf("field", t.name()), nil
	case t.kind == tMacro:
		return leaf("macro", t.text), nil
	case t.kind == tSub:
		return &node{op: "sub", name: t.text, start: t.start, end: t.end, sub: t}, nil
	case t.kind == tWord:
		if t.text == "AND" || t.text == "OR" || t.text == "NOT" || t.text == "XOR" {
			return nil, errSyntax
		}
		if !p.accept("(") {
			return leaf("field", t.text), nil
		}
		args, end, err := p.arguments()
		if err != nil {
			return nil, err
		}
		return &node{op: "call", name: t.text, kids: args, start: t.start, end: end}, nil
	}
	return nil, errSyntax
}

// parseEval reads the whole token list as one expression.
func (r *reader) parseEval(toks []token) (*node, error) {
	p := &evalParser{r: r, toks: toks}
	n, err := p.expression()
	if err == nil && p.i < len(p.toks) {
		err = errSyntax
	}
	return n, err
}
