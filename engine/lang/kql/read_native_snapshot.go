package kql

import (
	"errors"
	"strings"
	"sync/atomic"

	antlr "github.com/antlr4-go/antlr/v4"
	native "github.com/craftedsignal/kql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

type nativeDeclID uint32

var nextNativeDeclID atomic.Uint32

func freshNativeDeclID() nativeDeclID { return nativeDeclID(nextNativeDeclID.Add(1)) }

type nativeBindingKind uint8

const (
	nativeScalarBinding nativeBindingKind = iota + 1
	nativeFunctionBinding
	nativeValueBinding
)

// nativeFrame is an immutable ordered lexical environment. A new declaration
// creates one child; earlier frames remain valid closures for captured bodies.
type nativeFrame struct {
	parent  *nativeFrame
	binding *nativeBinding
}

type nativeBinding struct {
	id       nativeDeclID
	kind     nativeBindingKind
	name     string
	typeName string
	rhs      *nativeSyntax
	function *nativeFunction
	value    node
	captured *nativeFrame
}

type nativeFormal struct {
	id       nativeDeclID
	name     string
	typeName string
	def      *nativeSyntax
}

func (f *nativeFrame) extend(binding *nativeBinding) *nativeFrame {
	return &nativeFrame{parent: f, binding: binding}
}

func (f *nativeFrame) lookup(name string) *nativeBinding {
	for cur := f; cur != nil; cur = cur.parent {
		if cur.binding != nil && cur.binding.name == name {
			return cur.binding
		}
	}
	return nil
}

// nativeSyntax is an owned typed-parse-tree snapshot. Rule and token IDs are
// the SDK's generated grammar IDs; Kids retain every alternative and token in
// authored order. It contains no SDK context, token, stream, or callback.
type nativeSyntax struct {
	rule  int
	token int
	text  string
	span  plan.Span
	kids  []*nativeSyntax
}

func snapshotNativeSyntax(tree antlr.Tree, byteAt func(int) (int, bool), budget *nativeBudget, depth int) (*nativeSyntax, error) {
	if tree == nil || budget == nil || depth > maxDepth {
		return nil, errNativeResource
	}
	if err := budget.Check(); err != nil {
		return nil, err
	}
	if terminal, ok := tree.(antlr.TerminalNode); ok {
		tok := terminal.GetSymbol()
		if tok == nil {
			return nil, errors.New("native terminal has no token")
		}
		text := tok.GetText()
		if err := budget.Reserve(plan.NativeCost{Nodes: 1, Bytes: len(text), Work: 1 + len(text), Depth: depth}); err != nil {
			return nil, err
		}
		start, end := tok.GetStart(), tok.GetStop()+1
		a, okA := byteAt(start)
		b, okB := byteAt(end)
		if !okA || !okB || a > b {
			return nil, errors.New("native terminal has invalid source span")
		}
		return &nativeSyntax{token: tok.GetTokenType(), text: text, span: plan.Span{Start: a, End: b}}, nil
	}
	ctx, ok := tree.(antlr.ParserRuleContext)
	if !ok || ctx.GetStart() == nil || ctx.GetStop() == nil {
		return nil, errors.New("native syntax has unsupported tree node")
	}
	children := ctx.GetChildren()
	if err := budget.Reserve(plan.NativeCost{Nodes: 1, Slots: len(children), Work: 1, Depth: depth}); err != nil {
		return nil, err
	}
	start, end := ctx.GetStart().GetStart(), ctx.GetStop().GetStop()+1
	a, okA := byteAt(start)
	b, okB := byteAt(end)
	if !okA || !okB || a > b {
		return nil, errors.New("native context has invalid source span")
	}
	out := &nativeSyntax{rule: ctx.GetRuleIndex(), span: plan.Span{Start: a, End: b}}
	if len(children) != 0 {
		out.kids = make([]*nativeSyntax, 0, len(children))
		for _, child := range children {
			if err := budget.Check(); err != nil {
				return nil, err
			}
			copy, err := snapshotNativeSyntax(child, byteAt, budget, depth+1)
			if err != nil {
				return nil, err
			}
			out.kids = append(out.kids, copy)
		}
	}
	return out, nil
}

func (s *nativeSyntax) child(rule int) *nativeSyntax {
	if s == nil {
		return nil
	}
	for _, kid := range s.kids {
		if kid != nil && kid.rule == rule {
			return kid
		}
	}
	return nil
}

func (s *nativeSyntax) children(rule int) []*nativeSyntax {
	if s == nil {
		return nil
	}
	var out []*nativeSyntax
	for _, kid := range s.kids {
		if kid != nil && kid.rule == rule {
			out = append(out, kid)
		}
	}
	return out
}

func (s *nativeSyntax) hasToken(token int) bool {
	if s == nil {
		return false
	}
	for _, kid := range s.kids {
		if kid != nil && kid.token == token {
			return true
		}
	}
	return false
}

func (s *nativeSyntax) tokenText() string {
	if s == nil {
		return ""
	}
	for _, kid := range s.kids {
		if kid != nil && kid.token != 0 {
			return kid.text
		}
	}
	return ""
}

func (s *nativeSyntax) tokens() []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, kid := range s.kids {
		if kid != nil && kid.token != 0 {
			out = append(out, kid.text)
		}
	}
	return out
}

func nativeSyntaxText(s *nativeSyntax) string {
	if s == nil {
		return ""
	}
	if s.token != 0 {
		return s.text
	}
	var b strings.Builder
	for _, kid := range s.kids {
		b.WriteString(nativeSyntaxText(kid))
	}
	return b.String()
}

func nativeIdentifierText(s *nativeSyntax) string {
	if s == nil {
		return ""
	}
	id := s.child(native.KQLParserRULE_identifier)
	if id == nil {
		for _, kid := range s.kids {
			if kid != nil && kid.token == native.KQLParserQUOTED_IDENTIFIER {
				id = kid
				break
			}
		}
	}
	name, ok := nativeFunctionName(id)
	if !ok {
		return ""
	}
	return name
}

// nativeCompactBodyToken recognizes only the SDK's exact compact scalar-body
// carrier. The returned terminal is already owned by the syntax snapshot.
func nativeCompactBodyToken(body *nativeSyntax) (*nativeSyntax, bool) {
	if body == nil || body.rule != native.KQLParserRULE_functionBody || len(body.kids) != 1 {
		return nil, false
	}
	token := body.kids[0]
	if token == nil || token.rule != 0 || token.token != native.KQLParserCLIENT_PARAMETER || len(token.kids) != 0 {
		return nil, false
	}
	return token, true
}

// nativeScalarFormalIdentity recognizes only an entire scalar body whose
// typed syntax is a direct reference to exactly one supported scalar formal.
// It deliberately does not walk into calls, operators, or other expressions.
func nativeScalarFormalIdentity(fn *nativeFunction, budget *nativeBudget) (bool, error) {
	if fn == nil || budget == nil || fn.unsupported || fn.invalidDefault || len(fn.formals) == 0 || len(fn.formals) != len(fn.params) {
		return false, nil
	}
	if err := budget.Check(); err != nil {
		return false, err
	}

	body := fn.syntaxBody
	for _, rule := range []int{native.KQLParserRULE_tabularExpression, native.KQLParserRULE_tabularSource, native.KQLParserRULE_tableName} {
		if err := nativeChargeClassifierVisit(budget); err != nil {
			return false, err
		}
		if body == nil || body.token != 0 || body.rule != rule || len(body.kids) != 1 {
			return false, nil
		}
		body = body.kids[0]
	}
	var name string
	if err := nativeChargeClassifierVisit(budget); err != nil {
		return false, err
	}
	if body != nil && body.rule == native.KQLParserRULE_identifier {
		if body.token != 0 || len(body.kids) != 1 {
			return false, nil
		}
		body = body.kids[0]
		if err := nativeChargeClassifierVisit(budget); err != nil {
			return false, err
		}
	}
	if body == nil || body.rule != 0 || len(body.kids) != 0 {
		return false, nil
	}
	switch body.token {
	case native.KQLParserIDENTIFIER:
		name = body.text
	case native.KQLParserQUOTED_IDENTIFIER:
		// Decode the quoted form through the shared typed-token decoder. Charge
		// the bounded scan and any owned decoded text before invoking it.
		if err := budget.Reserve(plan.NativeCost{Bytes: len(body.text), Work: nativeSaturatingStringWork(body.text, "")}); err != nil {
			return false, err
		}
		var ok bool
		name, ok = nativeFunctionName(body)
		if !ok {
			return false, nil
		}
	default:
		return false, nil
	}
	if name == "" {
		return false, nil
	}

	matches := 0
	for i, formal := range fn.formals {
		if err := nativeChargeClassifierVisit(budget); err != nil {
			return false, err
		}
		param := fn.params[i]
		if formal.name == "" || formal.typeName == "" {
			return false, nil
		}
		consistentName, err := nativeMeteredStringEqual(budget, param.Name, formal.name)
		if err != nil {
			return false, err
		}
		if !consistentName {
			return false, nil
		}
		consistentType, err := nativeMeteredStringEqual(budget, param.Type, formal.typeName)
		if err != nil {
			return false, err
		}
		if !consistentType {
			return false, nil
		}
		matchesFormal, err := nativeMeteredStringEqual(budget, name, formal.name)
		if err != nil {
			return false, err
		}
		if matchesFormal {
			matches++
		}
	}
	return matches == 1, nil
}

func nativeChargeClassifierVisit(budget *nativeBudget) error {
	return budget.Reserve(plan.NativeCost{Work: 1})
}

func nativeMeteredStringEqual(budget *nativeBudget, left, right string) (bool, error) {
	if err := budget.Reserve(plan.NativeCost{Work: nativeSaturatingStringWork(left, right)}); err != nil {
		return false, err
	}
	return left == right, nil
}

func nativeSaturatingStringWork(left, right string) int {
	maxInt := int(^uint(0) >> 1)
	if len(left) > maxInt-len(right)-1 {
		return maxInt
	}
	return 1 + len(left) + len(right)
}

// nativeFunctionName decodes the typed identifier token for a call without
// reparsing the surrounding expression. Quoted KQL identifiers retain their
// case, so their decoded spelling participates in exact-case builtin lookup.
func nativeFunctionName(s *nativeSyntax) (string, bool) {
	if s == nil || s.token != native.KQLParserQUOTED_IDENTIFIER && s.rule != native.KQLParserRULE_identifier {
		return "", false
	}
	quoted := s.token == native.KQLParserQUOTED_IDENTIFIER
	if !quoted {
		for _, kid := range s.kids {
			if kid != nil && kid.token == native.KQLParserQUOTED_IDENTIFIER {
				quoted = true
				s = kid
				break
			}
		}
	}
	if quoted {
		kid := s
		if kid == nil || kid.token != native.KQLParserQUOTED_IDENTIFIER {
			return "", false
		}
		raw := strings.TrimSpace(kid.text)
		if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
			return "", false
		}
		name := strings.TrimSpace(raw[1 : len(raw)-1])
		if len(name) >= 2 && (name[0] == '\'' || name[0] == '"') {
			decoded, ok := decodeNativeString(name)
			return decoded, ok
		}
		return name, name != ""
	}
	name := nativeSyntaxText(s)
	return name, name != ""
}

func nativeParamsFromSyntax(s *nativeSyntax) ([]plan.Param, []nativeFormal, bool, bool, bool) {
	if s == nil {
		// A nested helper may omit an empty parameter list in the SDK tree.
		// Keep non-nil empty slices so it remains a zero-argument function.
		return []plan.Param{}, []nativeFormal{}, false, false, false
	}
	if s.rule != native.KQLParserRULE_functionParameters {
		return nil, nil, false, true, false
	}
	params := make([]plan.Param, 0)
	formals := make([]nativeFormal, 0)
	hasDefault, unsupported, invalidDefault := false, false, false
	for _, part := range s.kids {
		if part == nil || part.rule != native.KQLParserRULE_functionParameter {
			continue
		}
		name := nativeIdentifierText(part)
		if name == "" || part.child(native.KQLParserRULE_tabularParameterType) != nil {
			unsupported = true
			continue
		}
		param := plan.Param{Name: name}
		formal := nativeFormal{id: freshNativeDeclID(), name: name}
		if typeSyntax := part.child(native.KQLParserRULE_typeSpecifier); typeSyntax != nil {
			param.Type = nativeSyntaxText(typeSyntax)
			formal.typeName = param.Type
		}
		if def := part.child(native.KQLParserRULE_expression); def != nil {
			hasDefault = true
			formal.def = def
			if literal, ok := nativeLiteralSyntax(def); ok {
				param.Default = literal
			} else {
				unsupported = true
				invalidDefault = true
			}
		}
		params = append(params, param)
		formals = append(formals, formal)
	}
	return params, formals, hasDefault, unsupported, invalidDefault
}

func nativeLiteralSyntax(s *nativeSyntax) (plan.Expr, bool) {
	if s == nil || s.rule != native.KQLParserRULE_expression || len(s.kids) != 1 || s.kids[0].rule != native.KQLParserRULE_orExpression {
		return nil, false
	}
	or := s.kids[0]
	if len(or.kids) != 1 || or.kids[0].rule != native.KQLParserRULE_andExpression {
		return nil, false
	}
	and := or.kids[0]
	if len(and.kids) != 1 || and.kids[0].rule != native.KQLParserRULE_notExpression {
		return nil, false
	}
	not := and.kids[0]
	if len(not.kids) != 1 || not.kids[0].rule != native.KQLParserRULE_comparisonExpression {
		return nil, false
	}
	cmp := not.kids[0]
	if len(cmp.kids) != 1 || cmp.kids[0].rule != native.KQLParserRULE_additiveExpression {
		return nil, false
	}
	return nativeLiteralAdditive(cmp.kids[0])
}

func nativeLiteralAdditive(s *nativeSyntax) (plan.Expr, bool) {
	if s == nil || s.rule != native.KQLParserRULE_additiveExpression || len(s.kids) != 1 || s.kids[0].rule != native.KQLParserRULE_multiplicativeExpression {
		return nil, false
	}
	return nativeLiteralMultiplicative(s.kids[0])
}

func nativeLiteralMultiplicative(s *nativeSyntax) (plan.Expr, bool) {
	if s == nil || s.rule != native.KQLParserRULE_multiplicativeExpression || len(s.kids) != 1 || s.kids[0].rule != native.KQLParserRULE_unaryExpression {
		return nil, false
	}
	return nativeLiteralUnarySyntax(s.kids[0])
}

func nativeLiteralUnarySyntax(s *nativeSyntax) (plan.Expr, bool) {
	if s == nil || s.rule != native.KQLParserRULE_unaryExpression {
		return nil, false
	}
	if child := s.child(native.KQLParserRULE_unaryExpression); child != nil {
		literal, ok := nativeLiteralUnarySyntax(child)
		if !ok {
			return nil, false
		}
		if s.hasToken(native.KQLParserMINUS) {
			if number, ok := literal.(*plan.Lit); ok && (number.Kind == plan.Int || number.Kind == plan.Float) {
				return &plan.Neg{X: number}, true
			}
			return nil, false
		}
		return literal, true
	}
	postfix := s.child(native.KQLParserRULE_postfixExpression)
	if postfix == nil || len(postfix.kids) != 1 {
		return nil, false
	}
	primary := postfix.kids[0]
	if primary.rule != native.KQLParserRULE_primaryExpression || len(primary.kids) != 1 || primary.kids[0].rule != native.KQLParserRULE_literal {
		return nil, false
	}
	return nativeLiteralSyntaxValue(primary.kids[0])
}

func nativeLiteralSyntaxValue(s *nativeSyntax) (plan.Expr, bool) {
	if s == nil || s.rule != native.KQLParserRULE_literal {
		return nil, false
	}
	for _, kid := range s.kids {
		if kid == nil || kid.token == 0 {
			continue
		}
		switch kid.token {
		case native.KQLParserSTRING_LITERAL, native.KQLParserVERBATIM_STRING, native.KQLParserMULTILINE_STRING:
			text, ok := decodeNativeString(nativeSyntaxText(s))
			if !ok {
				return nil, false
			}
			return plan.Str(text), true
		case native.KQLParserINT_NUMBER, native.KQLParserLONG_NUMBER, native.KQLParserHEX_NUMBER:
			return &plan.Lit{Kind: plan.Int, Text: nativeSyntaxText(s)}, true
		case native.KQLParserREAL_NUMBER, native.KQLParserDECIMAL_NUMBER:
			return &plan.Lit{Kind: plan.Float, Text: nativeSyntaxText(s)}, true
		case native.KQLParserNULL:
			return &plan.Lit{Kind: plan.Null}, true
		}
	}
	if s.child(native.KQLParserRULE_booleanLiteral) != nil {
		text := strings.ToLower(nativeSyntaxText(s))
		if text == "true" || text == "false" {
			return &plan.Lit{Kind: plan.Bool, Text: text}, true
		}
	}
	return nil, false
}
