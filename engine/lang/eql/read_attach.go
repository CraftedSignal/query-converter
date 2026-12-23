package eql

import (
	"strings"

	eqlparser "github.com/craftedsignal/eql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// node is a node of the module's tree with the range of its tokens. kids are
// its operands in source order.
type node struct {
	expr eqlparser.Expr
	at   plan.Span
	kids []*node
}

// attach parses the tokens as one expression and finds the range of every
// node. ok is false when the module does not accept them.
func (r *reader) attach(toks []token) (out *node, ok bool) {
	if len(toks) == 0 {
		return nil, false
	}
	parsed, err := eqlparser.ParseExpression(r.slice(span(toks)))
	if err != nil {
		return nil, false
	}
	c := &cursor{toks: toks}
	out = c.node(parsed)
	return out, !c.lost && c.i == len(toks)
}

// cursor walks the tokens in the order in which the tree holds them.
type cursor struct {
	toks []token
	i    int
	lost bool // the tree and the tokens do not line up
}

func (c *cursor) peek() string {
	if c.i < len(c.toks) {
		return strings.ToLower(c.toks[c.i].text)
	}
	return ""
}

func (c *cursor) take(n int) {
	c.i += n
	if c.i > len(c.toks) {
		c.i, c.lost = len(c.toks), true
	}
}

func (c *cursor) expect(text string) {
	if c.peek() != text {
		c.lost = true
	}
	c.take(1)
}

// list reads comma-separated operands and the closing bracket.
func (c *cursor) list(n *node, items []eqlparser.Expr) {
	for i, item := range items {
		if i > 0 {
			c.expect(",")
		}
		n.kids = append(n.kids, c.node(item))
	}
	c.expect(")")
}

func (c *cursor) node(expr eqlparser.Expr) *node {
	n := &node{expr: expr}
	if c.lost || c.i >= len(c.toks) {
		c.lost = true
		return n
	}
	start := c.toks[c.i].start
	kid := func(e eqlparser.Expr) { n.kids = append(n.kids, c.node(e)) }
	switch x := expr.(type) {
	case *eqlparser.Binary:
		kid(x.L)
		c.take(1) // operator
		kid(x.R)
	case *eqlparser.Not:
		c.take(1)
		kid(x.X)
	case *eqlparser.Paren:
		c.expect("(")
		kid(x.X)
		c.expect(")")
	case *eqlparser.Unary:
		c.take(1)
		kid(x.X)
	case *eqlparser.InExpr:
		kid(x.X)
		if x.Negated {
			c.take(1) // not
		}
		c.take(1) // in
		c.expect("(")
		c.list(n, x.List)
	case *eqlparser.PatternExpr:
		kid(x.X)
		c.take(1) // operator
		if x.Parenthesized {
			c.expect("(")
			c.list(n, x.Patterns)
		} else {
			for _, p := range x.Patterns {
				kid(p)
			}
		}
	case *eqlparser.Call:
		c.take(1) // name
		c.expect("(")
		c.list(n, x.Args)
	case *eqlparser.Field:
		if x.Optional {
			c.expect("?")
		}
		for i, seg := range x.Path {
			switch {
			case seg.IsIndex:
				c.take(3) // [n]
			case i > 0:
				c.take(2) // .name
			default:
				c.take(1)
			}
		}
	case *eqlparser.Literal:
		c.take(1)
	case *eqlparser.Lineage:
		c.take(2) // child of
		depth := 0
		for c.i < len(c.toks) {
			t := c.toks[c.i]
			c.take(1)
			if opens(t) {
				depth++
			} else if closes(t) {
				depth--
			}
			if depth == 0 {
				break
			}
		}
	default:
		c.lost = true
	}
	if !c.lost && c.i > 0 {
		n.at = plan.Span{Start: start, End: c.toks[c.i-1].end}
	}
	return n
}
