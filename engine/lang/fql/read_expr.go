package fql

import (
	"regexp"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// maxDepth bounds nesting, as in fql-parser.
const maxDepth = 64

// propertyPath is a property name as fql-parser accepts it: dotted parts that
// start with a letter, each with optional [index] segments, and the Event
// Search "#" prefix.
var propertyPath = regexp.MustCompile(`^#?\pL[\pL\pN_]*(\[[^\[\]]*\])*(\.\pL[\pL\pN_]*(\[[^\[\]]*\])*)*$`)

// reader parses one filter expression. failed means the structure is not
// understood; the whole step is then kept as text.
type reader struct {
	src    string
	tokens []token
	pos    int
	failed bool
	notes  []plan.Note
}

// readFilter reads the filter expression of a query.
func readFilter(q *plan.Query, tokens []token) plan.Stage {
	r := &reader{src: q.Text, tokens: tokens}
	truth := r.or(0)
	span := spanOf(tokens)
	if r.failed || r.pos < len(tokens) {
		return unreadable(span, q.Text[span.Start:span.End])
	}
	q.Notes = append(q.Notes, r.notes...)
	return &plan.Filter{Span: span, Cond: plan.Simplify(plan.Map(plan.Simplify(truth.T), joinMissing))}
}

func (r *reader) peek() token {
	if r.pos < len(r.tokens) {
		return r.tokens[r.pos]
	}
	return token{kind: tokBad, start: len(r.src), end: len(r.src)}
}

func (r *reader) fail() plan.Truth {
	r.failed = true
	r.pos = len(r.tokens)
	return plan.Truth{}
}

// since is the span from the token at index from to the last one read.
func (r *reader) since(from int) plan.Span {
	if r.pos <= from {
		return plan.Span{}
	}
	return spanOf(r.tokens[from:r.pos])
}

// or reads a disjunction: "," and OR bind weaker than "+", AND and a space.
func (r *reader) or(depth int) plan.Truth {
	from := r.pos
	items := []plan.Truth{r.and(depth)}
	for !r.failed {
		if t := r.peek(); t.text != "," && !(isKeyword(t, "or") && !r.atCondition()) {
			break
		}
		r.pos++
		items = append(items, r.and(depth))
	}
	if len(items) == 1 || r.failed {
		return items[0]
	}
	return spanned(plan.TOr(items...), r.since(from))
}

func (r *reader) and(depth int) plan.Truth {
	from := r.pos
	items := []plan.Truth{r.unary(depth)}
	for !r.failed && r.pos < len(r.tokens) {
		t := r.peek()
		if t.text == "+" || isKeyword(t, "and") && !r.atCondition() {
			r.pos++
		} else if !r.startsTerm() {
			break
		} else if t.start == r.tokens[r.pos-1].end {
			return r.fail() // glued operands
		}
		items = append(items, r.unary(depth))
	}
	if len(items) == 1 || r.failed {
		return items[0]
	}
	return spanned(plan.TAnd(items...), r.since(from))
}

// startsTerm reports whether the current token can begin a term, so that a
// space before it means "and".
func (r *reader) startsTerm() bool {
	t := r.peek()
	switch {
	case t.text == "!" || t.text == "(" || t.kind == tokString:
		return true
	case t.kind == tokWord:
		return !isKeyword(t, "or") || r.atCondition()
	}
	return false
}

func (r *reader) unary(depth int) plan.Truth {
	if depth > maxDepth {
		return r.fail()
	}
	from := r.pos
	t := r.peek()
	switch {
	case t.text == "!":
		r.pos++
		if r.atCondition() {
			return r.condition(from, true)
		}
		inner := r.primary(depth + 1)
		return negate(inner, r.since(from))
	case isKeyword(t, "not") && !r.atCondition():
		r.pos++
		inner := r.unary(depth + 1)
		return negate(inner, r.since(from))
	}
	return r.primary(depth)
}

func (r *reader) primary(depth int) plan.Truth {
	from := r.pos
	t := r.peek()
	switch {
	case t.text == "(":
		r.pos++
		inner := r.or(depth + 1)
		if r.failed || r.peek().text != ")" {
			return r.fail()
		}
		r.pos++
		return inner
	case r.atCondition():
		return r.condition(from, false)
	case t.kind == tokString || t.kind == tokWord && !isKeyword(t, "and") && !isKeyword(t, "or") && !isKeyword(t, "not") && !smartQuoted(t.text):
		// A term without a property: its matching depends on the endpoint.
		r.pos++
		return r.kept(r.since(from), "free-text")
	}
	return r.fail()
}

// atCondition reports whether a property name followed by an operator starts
// here; the name and the operator touch.
func (r *reader) atCondition() bool { return r.operatorAt() >= 0 }

func (r *reader) operatorAt() int {
	if r.peek().kind != tokWord {
		return -1
	}
	brackets := 0
	for i := r.pos + 1; i < len(r.tokens); i++ {
		t := r.tokens[i]
		switch {
		case t.start != r.tokens[i-1].end:
			return -1
		case t.kind == tokOperator:
			if brackets != 0 {
				return -1
			}
			return i
		case t.text == "[":
			brackets++
		case t.text == "]" && brackets > 0:
			brackets--
		case t.kind != tokWord:
			return -1
		}
	}
	return -1
}

// joinMissing reads "p is null, or every one of these negations of p holds" as
// the plain negations: each holds where p has no value, and elsewhere means
// what it meant with a value. This is how one null alternative stands for
// several negated tests of a property.
func joinMissing(e plan.Expr) plan.Expr {
	or, ok := e.(*plan.Or)
	if !ok {
		return e
	}
	for i, item := range or.Items {
		null, ok := item.(*plan.IsNull)
		if !ok {
			continue
		}
		field, ok := null.X.(*plan.Field)
		if !ok {
			continue
		}
		for j, other := range or.Items {
			if i == j {
				continue
			}
			negations := []plan.Expr{other}
			if and, ok := other.(*plan.And); ok {
				negations = and.Items
			}
			plain, ok := plainNegations(negations, field.Name)
			if !ok {
				continue
			}
			items := []plan.Expr{plan.AndOf(plain...)}
			for k, rest := range or.Items {
				if k != i && k != j {
					items = append(items, rest)
				}
			}
			return joinMissing(plan.OrOf(items...))
		}
	}
	return e
}

// plainNegations gives the negations of one property that hold without it too.
// ok is false unless every item is a negated test of that property.
func plainNegations(items []plan.Expr, name string) ([]plan.Expr, bool) {
	out := make([]plan.Expr, len(items))
	for i, item := range items {
		not, ok := item.(*plan.Not)
		if !ok {
			return nil, false
		}
		var of plan.Expr
		switch x := not.X.(type) {
		case *plan.Cmp:
			if _, lit := x.R.(*plan.Lit); lit && x.Op == plan.Eq {
				of = x.L
			}
		case *plan.Match:
			if _, lit := x.Pattern.(*plan.Lit); lit || x.Kind == plan.Glob {
				of = x.X
			}
		case *plan.In:
			of = x.X
			for _, value := range x.Items {
				if _, lit := value.(*plan.Lit); !lit {
					of = nil
				}
			}
		case *plan.IsEmpty:
			// "Has a value that is not empty" becomes "is not the empty text".
			if field, ok := x.X.(*plan.Field); ok && field.Name == name && !not.Strict {
				out[i] = &plan.Not{Span: not.Span, X: &plan.Cmp{Span: x.Span, Op: plan.Eq, L: field, R: plan.Str("")}}
				continue
			}
		}
		if field, ok := of.(*plan.Field); !ok || field.Name != name {
			return nil, false
		}
		out[i] = &plan.Not{Span: not.Span, X: not.X}
	}
	return out, true
}
