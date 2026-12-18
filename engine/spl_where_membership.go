package converter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	spl "github.com/craftedsignal/spl-parser"
)

const splWhereMembershipUnsupported = "This SPL WHERE scalar needs complete owned typed Boolean and finite numeric membership semantics."

func splWhereMembershipFailure() error { return fmt.Errorf("%s", splWhereMembershipUnsupported) }

// The native query must already be complete. This is a consumer lowering of an
// owned eval Scalar, never a recovery parser for incomplete SEARCH. Established
// condition-only stages keep their existing adapter path.
func splOwnedWhereFilter(ctx context.Context, q *spl.SemanticQuery, stage spl.DataflowStage) (*filter, bool, error) {
	w := splWhereMembershipWork{ctx: ctx, coverage: newSPLSearchCoverage(ctx), stage: stage}
	if err := w.charge(1); err != nil {
		return nil, true, err
	}
	if q == nil || q.ExpressionIncomplete || len(q.Errors) != 0 || q.Dataflow == nil || !q.Dataflow.Complete {
		return nil, true, splWhereMembershipFailure()
	}
	if err := w.text(stage.ID, stage.Command, stage.Source, stage.OutputScopeID); err != nil {
		return nil, true, err
	}
	hasScalar, err := w.hasScalar(q.Expression, map[*spl.SemanticExpression]bool{}, 0)
	if err != nil {
		return nil, true, err
	}
	if !hasScalar {
		return nil, false, nil
	}
	native, _, err := w.tree(q.Expression, map[*spl.SemanticExpression]bool{}, 0)
	if err != nil {
		return nil, true, err
	}
	if stage.ID == "" || stage.Command != "where" || stage.Effect != "filter" || stage.Pipeline != 0 || len(stage.Inputs) != 1 || stage.Inputs[0].QueryPath != "" || stage.Inputs[0].ScopeID == "" || stage.OutputScopeID == "" {
		return nil, true, splWhereMembershipFailure()
	}
	matches, input, output := 0, 0, 0
	for _, s := range q.Dataflow.Stages {
		if err := w.charge(1); err != nil {
			return nil, true, err
		}
		if err := w.text(s.ID, s.Source); err != nil {
			return nil, true, err
		}
		if s.ID == stage.ID {
			matches++
			if s.Command != stage.Command || s.Pipeline != stage.Pipeline || s.PipeStage != stage.PipeStage || strings.TrimSpace(s.Source) != strings.TrimSpace(stage.Source) || s.OutputScopeID != stage.OutputScopeID || len(s.Inputs) != 1 || s.Inputs[0] != stage.Inputs[0] {
				return nil, true, splWhereMembershipFailure()
			}
		}
	}
	for _, s := range q.Dataflow.Scopes {
		if err := w.charge(1); err != nil {
			return nil, true, err
		}
		if s.Pipeline == 0 && s.ID == stage.Inputs[0].ScopeID {
			input++
		}
		if s.Pipeline == 0 && s.ID == stage.OutputScopeID {
			output++
			if s.ParentID != stage.Inputs[0].ScopeID || s.Mode != "inherit" {
				return nil, true, splWhereMembershipFailure()
			}
		}
	}
	if matches != 1 || input != 1 || output != 1 || native == nil {
		return nil, true, splWhereMembershipFailure()
	}
	tokens, err := w.lex(stage.Source)
	if err != nil {
		return nil, true, err
	}
	if len(tokens) == 0 || tokens[0].kind != "WHERE" {
		return nil, true, splWhereMembershipFailure()
	}
	authored, err := w.parse(tokens[1:])
	if err != nil {
		return nil, true, err
	}
	a, err := w.formula(authored, 0)
	if err != nil {
		return nil, true, err
	}
	b, err := w.formula(native, 0)
	if err != nil {
		return nil, true, err
	}
	if err := w.charge(1); err != nil {
		return nil, true, err
	}
	if err := w.coverage.compare(a, b); err != nil {
		return nil, true, splWhereMembershipFailureOrResource(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	return native, true, nil
}
func splWhereMembershipFailureOrResource(err error) error {
	if _, ok := err.(*conversionResourceError); ok {
		return err
	}
	if err == context.Canceled || err == context.DeadlineExceeded {
		return err
	}
	return splWhereMembershipFailure()
}

type splWhereMembershipWork struct {
	ctx      context.Context
	coverage *splSearchCoverageWork
	stage    spl.DataflowStage
}

func (w *splWhereMembershipWork) charge(nodes int) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if nodes < 0 {
		return splSearchCoverageResource()
	}
	for i := 0; i < nodes; i++ {
		if err := w.coverage.spend(); err != nil {
			return err
		}
	}
	return nil
}
func (w *splWhereMembershipWork) text(values ...string) error {
	if err := w.charge(0); err != nil {
		return err
	}
	for _, value := range values {
		if err := w.coverage.chargeBytes(len(value)); err != nil {
			return err
		}
		if !utf8.ValidString(value) {
			return splWhereMembershipFailure()
		}
	}
	return nil
}

func (w *splWhereMembershipWork) lex(source string) ([]splSearchCoverageToken, error) {
	if err := w.charge(1); err != nil {
		return nil, err
	}
	ts, err := w.coverage.lex(source)
	if err != nil {
		return nil, splWhereMembershipFailureOrResource(err)
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	return ts, nil
}
func (w *splWhereMembershipWork) parse(tokens []splSearchCoverageToken) (*filter, error) {
	p := splWhereMembershipParser{work: w, tokens: tokens}
	f, err := p.or(0)
	if err != nil {
		return nil, err
	}
	if p.at != len(tokens) {
		return nil, splWhereMembershipFailure()
	}
	return f, nil
}
func (w *splWhereMembershipWork) source(source string) (*filter, error) {
	ts, err := w.lex(source)
	if err != nil {
		return nil, err
	}
	return w.parse(ts)
}

// Only AND may combine leaves from different pipeline stages. No flattened
// Conditions list, normalized query, or reparsed standalone stage proves this.
func (w *splWhereMembershipWork) tree(n *spl.SemanticExpression, path map[*spl.SemanticExpression]bool, depth int) (*filter, bool, error) {
	if err := w.charge(1); err != nil {
		return nil, false, err
	}
	if depth > 128 {
		return nil, false, splSearchCoverageResource()
	}
	if n == nil || path[n] {
		return nil, false, splWhereMembershipFailure()
	}
	path[n] = true
	defer delete(path, n)
	if n.Condition != nil {
		if n.Scalar != nil || len(n.Children) != 0 || n.Operator != spl.BooleanCondition {
			return nil, false, splWhereMembershipFailure()
		}
		c := n.Condition
		if c.StageID != w.stage.ID {
			if c.PipeStage == w.stage.PipeStage {
				return nil, false, splWhereMembershipFailure()
			}
			return nil, false, nil
		}
		if len(w.stage.Inputs) != 1 || c.Context != spl.PredicateEval || c.InputScopeID != w.stage.Inputs[0].ScopeID || c.PipeStage != w.stage.PipeStage || c.LHS == nil || c.LHS.Kind != spl.OperandField || c.LHS.Value != c.Field || c.FieldBinding == nil || c.FieldBinding.ScopeID != c.InputScopeID || c.LHS.FieldBinding == nil || c.LHS.FieldBinding.ScopeID != c.InputScopeID {
			return nil, false, splWhereMembershipFailure()
		}
		f, err := w.condition(c)
		return f, false, err
	}
	if n.Scalar != nil {
		if len(n.Children) != 0 || string(n.Operator) != "scalar" {
			return nil, false, splWhereMembershipFailure()
		}
		s := n.Scalar
		if s.StageID != w.stage.ID {
			if s.PipeStage == w.stage.PipeStage {
				return nil, false, splWhereMembershipFailure()
			}
			return nil, false, nil
		}
		if len(w.stage.Inputs) != 1 || s.InputScopeID != w.stage.Inputs[0].ScopeID || s.PipeStage != w.stage.PipeStage || s.Context != spl.PredicateEval {
			return nil, true, splWhereMembershipFailure()
		}
		f, err := w.source(s.Expression)
		if err != nil {
			return nil, true, err
		}
		if s.Negated {
			if err := w.charge(2); err != nil {
				return nil, true, err
			}
			f = group("not", f)
		}
		return f, true, nil
	}
	op := string(n.Operator)
	if (op != "and" && op != "or" && op != "not") || len(n.Children) == 0 || op == "not" && len(n.Children) != 1 {
		return nil, false, splWhereMembershipFailure()
	}
	if err := w.charge(len(n.Children)); err != nil {
		return nil, false, err
	}
	children := make([]*filter, 0, len(n.Children))
	scalar := false
	for _, child := range n.Children {
		f, s, err := w.tree(child, path, depth+1)
		if err != nil {
			return nil, scalar || s, err
		}
		scalar = scalar || s
		if f != nil {
			children = append(children, f)
		}
	}
	if len(children) == 0 {
		return nil, scalar, nil
	}
	if len(children) != len(n.Children) && op != "and" {
		return nil, scalar, splWhereMembershipFailure()
	}
	if len(children) == 1 && op != "not" {
		return children[0], scalar, nil
	}
	return group(op, children...), scalar, nil
}

// Check raw operand identity as well as native typed values. The full authored
// stage is parsed separately and compared below; a raw fragment alone never
// establishes either Boolean scope or completeness.
func (w *splWhereMembershipWork) condition(c *spl.Condition) (*filter, error) {
	lhs, err := w.lex(c.LHS.Source)
	if err != nil {
		return nil, err
	}
	field, ok := splWhereField(lhs)
	if !ok || field != c.Field {
		return nil, splWhereMembershipFailure()
	}
	if err := w.text(c.Field, c.Operator, c.InputScopeID); err != nil {
		return nil, err
	}
	op := strings.ToLower(c.Operator)
	if op == "isnull" || op == "isnotnull" {
		f, err := w.source(op + "(" + c.LHS.Source + ")")
		if err != nil {
			return nil, err
		}
		if c.Negated {
			f = group("not", f)
		}
		return f, nil
	}
	if c.RHS == nil {
		return nil, splWhereMembershipFailure()
	}
	if err := w.charge(1 + len(c.RHS.Items)); err != nil {
		return nil, err
	}
	if c.RHS.Kind == spl.OperandList {
		if op != "in" && op != "=" && op != "==" || len(c.RHS.Items) == 0 {
			return nil, splWhereMembershipFailure()
		}
		members := make([]operand, 0, len(c.RHS.Items))
		for i := range c.RHS.Items {
			o, err := w.operand(&c.RHS.Items[i], c.InputScopeID)
			if err != nil {
				return nil, err
			}
			if o.kind != "number" {
				return nil, splWhereMembershipFailure()
			}
			members = append(members, o)
		}
		if c.RHS.Source != "" {
			ts, err := w.lex(c.RHS.Source)
			if err != nil {
				return nil, err
			}
			p := splWhereMembershipParser{work: w, tokens: ts}
			for i, o := range members {
				if i != 0 && !p.take("COMMA") {
					return nil, splWhereMembershipFailure()
				}
				parsed, err := p.number()
				if err != nil || parsed.text != o.text {
					return nil, splWhereMembershipFailure()
				}
			}
			if p.at != len(ts) {
				return nil, splWhereMembershipFailure()
			}
		}
		return withTruthPolicy(predicate(field, "in", operand{kind: "list", items: members}, false, c.Negated, c.PipeStage), "spl"), nil
	}
	rhs, err := w.operand(c.RHS, c.InputScopeID)
	if err != nil {
		return nil, err
	}
	if (rhs.kind == "field") != (c.ValueReference != "") || rhs.kind == "field" && rhs.text != c.ValueReference {
		return nil, splWhereMembershipFailure()
	}
	switch op {
	case "=", "==", "!=", "<", "<=", ">", ">=":
	default:
		return nil, splWhereMembershipFailure()
	}
	return withTruthPolicy(predicate(field, op, rhs, false, c.Negated, c.PipeStage), "spl"), nil
}
func (w *splWhereMembershipWork) operand(o *spl.Operand, scope string) (operand, error) {
	if o == nil || len(o.Items) != 0 {
		return operand{}, splWhereMembershipFailure()
	}
	if err := w.text(o.Value, string(o.Kind)); err != nil {
		return operand{}, err
	}
	ts, err := w.lex(o.Source)
	if err != nil {
		return operand{}, err
	}
	p := splWhereMembershipParser{work: w, tokens: ts}
	v, err := p.operand()
	if err != nil || p.at != len(ts) {
		return operand{}, splWhereMembershipFailureOrResource(err)
	}
	if v.kind != string(o.Kind) {
		return operand{}, splWhereMembershipFailure()
	}
	if v.kind == "number" {
		if normalizeNumber(o.Value) != v.text {
			return operand{}, splWhereMembershipFailure()
		}
	} else if v.text != o.Value {
		return operand{}, splWhereMembershipFailure()
	}
	if v.kind == "field" && (o.FieldBinding == nil || o.FieldBinding.ScopeID != scope) {
		return operand{}, splWhereMembershipFailure()
	}
	return v, nil
}
func splWhereField(ts []splSearchCoverageToken) (string, bool) {
	if len(ts) != 1 {
		return "", false
	}
	t := ts[0]
	if t.kind == "IDENTIFIER" && fieldName.MatchString(t.text) {
		return t.text, true
	}
	if t.kind == "SINGLE_QUOTED_STRING" || t.kind == "QUOTED_STRING" && strings.HasPrefix(t.text, "'") {
		x, ok := parseScalar(t.text, "spl")
		if ok && x.kind == "field" {
			return x.text, true
		}
	}
	return "", false
}

// WHERE uses ordinary AND-before-OR precedence, unlike SEARCH. All input is
// tokenized by the pinned public lexer, and no unknown token is skipped.
type splWhereMembershipParser struct {
	work   *splWhereMembershipWork
	tokens []splSearchCoverageToken
	at     int
}

func (p *splWhereMembershipParser) take(kind string) bool {
	if p.at < len(p.tokens) && p.tokens[p.at].kind == kind {
		p.at++
		return true
	}
	return false
}
func (p *splWhereMembershipParser) or(depth int) (*filter, error) {
	a, err := p.and(depth)
	if err != nil {
		return nil, err
	}
	var children []*filter
	for p.take("OR") {
		if err := p.work.charge(3); err != nil {
			return nil, err
		}
		if children == nil {
			children = []*filter{a}
		}
		if err := p.work.charge(1); err != nil {
			return nil, err
		}
		b, err := p.and(depth)
		if err != nil {
			return nil, err
		}
		children = append(children, b)
	}
	if children != nil {
		return group("or", children...), nil
	}
	return a, nil
}
func (p *splWhereMembershipParser) and(depth int) (*filter, error) {
	a, err := p.atom(depth)
	if err != nil {
		return nil, err
	}
	var children []*filter
	for p.take("AND") {
		if err := p.work.charge(3); err != nil {
			return nil, err
		}
		if children == nil {
			children = []*filter{a}
		}
		if err := p.work.charge(1); err != nil {
			return nil, err
		}
		b, err := p.atom(depth)
		if err != nil {
			return nil, err
		}
		children = append(children, b)
	}
	if children != nil {
		return group("and", children...), nil
	}
	return a, nil
}
func (p *splWhereMembershipParser) atom(depth int) (*filter, error) {
	if err := p.work.charge(1); err != nil {
		return nil, err
	}
	if depth > 128 {
		return nil, splSearchCoverageResource()
	}
	if p.take("NOT") {
		f, err := p.atom(depth + 1)
		return group("not", f), err
	}
	if p.take("LPAREN") {
		f, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if !p.take("RPAREN") {
			return nil, splWhereMembershipFailure()
		}
		return f, nil
	}
	if p.at >= len(p.tokens) {
		return nil, splWhereMembershipFailure()
	}
	if p.tokens[p.at].kind == "IN" {
		p.at++
		if !p.take("LPAREN") {
			return nil, splWhereMembershipFailure()
		}
		field, err := p.field()
		if err != nil || !p.take("COMMA") {
			return nil, splWhereMembershipFailure()
		}
		return p.members(field)
	}
	name := strings.ToLower(p.tokens[p.at].text)
	if (name == "true" || name == "false" || name == "isnull" || name == "isnotnull") && p.at+1 < len(p.tokens) && p.tokens[p.at+1].kind == "LPAREN" {
		p.at += 2
		if name == "true" || name == "false" {
			if !p.take("RPAREN") {
				return nil, splWhereMembershipFailure()
			}
			return &filter{op: "constant", kind: "bool", value: name, stage: p.work.stage.PipeStage, truthPolicy: "spl"}, nil
		}
		field, err := p.field()
		if err != nil || !p.take("RPAREN") {
			return nil, splWhereMembershipFailure()
		}
		f := &filter{op: "isnull", field: field, stage: p.work.stage.PipeStage, truthPolicy: "spl"}
		if name == "isnotnull" {
			return group("not", f), nil
		}
		return f, nil
	}
	field, err := p.field()
	if err != nil {
		return nil, err
	}
	if p.take("IN") {
		if !p.take("LPAREN") {
			return nil, splWhereMembershipFailure()
		}
		return p.members(field)
	}
	if p.at == len(p.tokens) {
		return nil, splWhereMembershipFailure()
	}
	op := p.tokens[p.at].text
	p.at++
	switch op {
	case "=", "==", "!=", "<", "<=", ">", ">=":
	default:
		return nil, splWhereMembershipFailure()
	}
	rhs, err := p.operand()
	if err != nil {
		return nil, err
	}
	return withTruthPolicy(predicate(field, op, rhs, false, false, p.work.stage.PipeStage), "spl"), nil
}
func (p *splWhereMembershipParser) field() (string, error) {
	if p.at >= len(p.tokens) {
		return "", splWhereMembershipFailure()
	}
	field, ok := splWhereField(p.tokens[p.at : p.at+1])
	if !ok {
		return "", splWhereMembershipFailure()
	}
	p.at++
	return field, nil
}
func (p *splWhereMembershipParser) number() (operand, error) {
	if err := p.work.charge(1); err != nil {
		return operand{}, err
	}
	sign := ""
	if p.take("MINUS") {
		sign = "-"
	} else if p.take("PLUS") {
		sign = "+"
	}
	if p.at >= len(p.tokens) || p.tokens[p.at].kind != "NUMBER" {
		return operand{}, splWhereMembershipFailure()
	}
	text := sign + p.tokens[p.at].text
	p.at++
	if _, ok := decimalKey(text); !ok {
		return operand{}, splWhereMembershipFailure()
	}
	return operand{kind: "number", text: normalizeNumber(text)}, nil
}
func (p *splWhereMembershipParser) operand() (operand, error) {
	if p.at == len(p.tokens) {
		return operand{}, splWhereMembershipFailure()
	}
	t := p.tokens[p.at]
	if t.kind == "NUMBER" || t.kind == "MINUS" || t.kind == "PLUS" {
		return p.number()
	}
	if t.kind == "QUOTED_STRING" && strings.HasPrefix(t.text, "\"") {
		p.at++
		x, ok := parseScalar(t.text, "spl")
		if !ok || x.kind != "string" {
			return operand{}, splWhereMembershipFailure()
		}
		return operand{kind: "string", text: x.text}, nil
	}
	if (strings.EqualFold(t.text, "true") || strings.EqualFold(t.text, "false")) && p.at+2 < len(p.tokens) && p.tokens[p.at+1].kind == "LPAREN" && p.tokens[p.at+2].kind == "RPAREN" {
		p.at += 3
		return operand{kind: "bool", text: strings.ToLower(t.text)}, nil
	}
	field, err := p.field()
	return operand{kind: "field", text: field}, err
}
func (p *splWhereMembershipParser) members(field string) (*filter, error) {
	if err := p.work.charge(1); err != nil {
		return nil, err
	}
	var children []*filter
	for {
		if err := p.work.charge(2); err != nil {
			return nil, err
		}
		member, err := p.number()
		if err != nil {
			return nil, err
		}
		children = append(children, withTruthPolicy(predicate(field, "eq", member, false, false, p.work.stage.PipeStage), "spl"))
		if p.take("RPAREN") {
			break
		}
		if !p.take("COMMA") {
			return nil, splWhereMembershipFailure()
		}
	}
	if len(children) == 1 {
		return children[0], nil
	}
	return group("or", children...), nil
}
func (w *splWhereMembershipWork) formula(f *filter, depth int) (*splSearchCoverageExpr, error) {
	if err := w.charge(1); err != nil {
		return nil, err
	}
	if depth > 128 {
		return nil, splSearchCoverageResource()
	}
	if f == nil {
		return nil, splWhereMembershipFailure()
	}
	if f.op == "and" || f.op == "or" || f.op == "not" {
		if len(f.children) == 0 || f.op == "not" && len(f.children) != 1 {
			return nil, splWhereMembershipFailure()
		}
		if err := w.charge(len(f.children)); err != nil {
			return nil, err
		}
		n := &splSearchCoverageExpr{op: f.op, children: make([]*splSearchCoverageExpr, 0, len(f.children))}
		for _, child := range f.children {
			x, err := w.formula(child, depth+1)
			if err != nil {
				return nil, err
			}
			n.children = append(n.children, x)
		}
		return n, nil
	}
	if f.op == "unsupported" || len(f.children) != 0 || len(f.items) != 0 || len(f.pattern) != 0 || f.ci || f.truthPolicy != "spl" {
		return nil, splWhereMembershipFailure()
	}
	for _, part := range []string{f.op, f.field, f.kind, f.value} {
		if err := w.coverage.chargeBytes(2 + 6*len(part)); err != nil {
			return nil, err
		}
	}
	key := strconv.Quote(f.op) + strconv.Quote(f.field) + strconv.Quote(f.kind) + strconv.Quote(f.value)
	return &splSearchCoverageExpr{op: "atom", atom: key}, nil
}

// Bounded discovery leaves unrelated established typed-condition adapters alone.
func (w *splWhereMembershipWork) hasScalar(n *spl.SemanticExpression, path map[*spl.SemanticExpression]bool, depth int) (bool, error) {
	if err := w.charge(1); err != nil {
		return false, err
	}
	if depth > 128 {
		return false, splSearchCoverageResource()
	}
	if n == nil || path[n] {
		return false, splWhereMembershipFailure()
	}
	path[n] = true
	defer delete(path, n)
	if n.Condition != nil {
		if n.Scalar != nil || len(n.Children) != 0 || n.Operator != spl.BooleanCondition {
			return false, splWhereMembershipFailure()
		}
		return false, nil
	}
	if n.Scalar != nil {
		if len(n.Children) != 0 || string(n.Operator) != "scalar" {
			return false, splWhereMembershipFailure()
		}
		return n.Scalar.StageID == w.stage.ID || n.Scalar.PipeStage == w.stage.PipeStage, nil
	}
	op := string(n.Operator)
	if (op != "and" && op != "or" && op != "not") || len(n.Children) == 0 || op == "not" && len(n.Children) != 1 {
		return false, splWhereMembershipFailure()
	}
	found := false
	if err := w.charge(len(n.Children)); err != nil {
		return false, err
	}
	for _, child := range n.Children {
		x, err := w.hasScalar(child, path, depth+1)
		if err != nil {
			return false, err
		}
		found = found || x
	}
	return found, nil
}
