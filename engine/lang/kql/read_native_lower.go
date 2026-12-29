package kql

import (
	"errors"
	"strings"

	native "github.com/craftedsignal/kql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

var errNativeUnsupported = errors.New("unsupported native scalar syntax")

func nativeLocalArityMismatch(fn *nativeFunction, argCount int) bool {
	if fn == nil || fn.unsupported || fn.invalidDefault || len(fn.formals) != len(fn.params) {
		return false
	}
	_, ok := plan.SelectArgumentSlots(fn.params, argCount)
	return !ok
}

type nativeLowered struct {
	node     node
	typeName string
}

type nativeEvaluator struct {
	r             *reader
	active        map[nativeDeclID]bool
	owner         *nativeFunction
	depth         int
	failureRule   int
	failureSpan   plan.Span
	failureDetail string
}

func (r *reader) instantiateNativeFunction(fn *nativeFunction, args []node, span plan.Span, depth int) (nativeLowered, error) {
	if r.nativeTxn != nil && r.nativeTxn.noteErr != nil {
		return nativeLowered{}, r.nativeTxn.noteErr
	}
	if fn == nil || fn.syntaxBody == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	if fn.invalidDefault {
		return nativeLowered{}, errNativeStrictRefusal
	}
	if fn.unsupported {
		return nativeLowered{}, errNativeStrictRefusal
	}
	if r.nativeBudget == nil || r.nativeBudget.Check() != nil || depth >= maxDepth {
		return nativeLowered{}, errNativeResource
	}
	if r.nativePending == nil {
		r.nativePending = map[*nativeFunction]bool{}
	}
	if r.nativePending[fn] {
		return nativeLowered{}, errNativeResource
	}
	r.nativePending[fn] = true
	defer delete(r.nativePending, fn)

	slots, ok := plan.SelectArgumentSlots(fn.params, len(args))
	if !ok {
		if nativeLocalArityMismatch(fn, len(args)) {
			return nativeLowered{}, errNativeLocalArity
		}
		return nativeLowered{}, errNativeStrictRefusal
	}
	if len(slots) != len(fn.formals) {
		return nativeLowered{}, errNativeStrictRefusal
	}
	if err := r.nativeBudget.Reserve(plan.NativeCost{Slots: len(slots), Work: len(slots), Depth: depth + 1}); err != nil {
		return nativeLowered{}, err
	}
	eval := &nativeEvaluator{r: r, active: map[nativeDeclID]bool{}, owner: fn, depth: depth + 1}
	env := fn.captured
	for i, slot := range slots {
		if err := r.nativeBudget.Check(); err != nil {
			return nativeLowered{}, err
		}
		formal := fn.formals[i]
		var value node
		if slot.UseDefault {
			lit, valid := nativeLiteralSyntax(formal.def)
			if !valid {
				return nativeLowered{}, errNativeUnsupported
			}
			value = nativeNodeForLiteral(lit)
		} else {
			if slot.ArgIndex < 0 || slot.ArgIndex >= len(args) {
				return nativeLowered{}, errNativeUnsupported
			}
			copy, err := cloneNativeNode(args[slot.ArgIndex], r.nativeBudget, true, depth+1)
			if err != nil {
				return nativeLowered{}, err
			}
			value = copy
		}
		env = env.extend(&nativeBinding{id: formal.id, kind: nativeValueBinding, name: formal.name, typeName: formal.typeName, value: value, captured: env})
	}

	body := fn.syntaxBody
	for _, local := range body.kids {
		if local == nil || local.rule != native.KQLParserRULE_functionBodyLet {
			continue
		}
		if err := r.nativeBudget.Check(); err != nil {
			return nativeLowered{}, err
		}
		name := nativeIdentifierText(local)
		if name == "" {
			return nativeLowered{}, errNativeUnsupported
		}
		params := local.child(native.KQLParserRULE_functionParameters)
		nestedBody := local.child(native.KQLParserRULE_functionBody)
		if nestedBody == nil && params != nil {
			nestedBody = local.child(native.KQLParserRULE_tabularExpression)
			if nestedBody == nil {
				nestedBody = local.child(native.KQLParserRULE_expression)
			}
		}
		if nestedBody != nil && params != nil {
			planParams, formals, _, unsupported, invalidDefault := nativeParamsFromSyntax(params)
			helper := &nativeFunction{name: name, id: freshNativeDeclID(), syntaxBody: nestedBody, syntaxParams: params, params: planParams, formals: formals, unsupported: unsupported, invalidDefault: invalidDefault, captured: env, reader: r, dependencies: map[*nativeFunction]bool{}}
			env = env.extend(&nativeBinding{id: helper.id, kind: nativeFunctionBinding, name: name, function: helper, captured: env})
			continue
		}
		rhs := local.child(native.KQLParserRULE_expression)
		if rhs == nil {
			rhs = local.child(native.KQLParserRULE_tabularExpression)
		}
		if rhs == nil {
			return nativeLowered{}, errNativeUnsupported
		}
		env = env.extend(&nativeBinding{id: freshNativeDeclID(), kind: nativeScalarBinding, name: name, rhs: rhs, captured: env})
	}

	var bodyExpr *nativeSyntax
	if _, compact := nativeCompactBodyToken(fn.syntaxBody); compact {
		bodyExpr = fn.syntaxBody
	} else if fn.syntaxBody.rule == native.KQLParserRULE_expression || fn.syntaxBody.rule == native.KQLParserRULE_tabularExpression {
		// Some scalar function declarations are exposed by the native grammar
		// as a direct tabularExpression child. Keep the whole typed wrapper so
		// lowerTabularScalar can certify the no-pipe scalar-compatible shape.
		bodyExpr = fn.syntaxBody
	} else {
		bodyExpr = body.child(native.KQLParserRULE_expression)
		if bodyExpr == nil {
			bodyExpr = body.child(native.KQLParserRULE_tabularExpression)
		}
	}
	if bodyExpr == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	previousOwner := r.nativeDefinition
	r.nativeDefinition = fn
	defer func() { r.nativeDefinition = previousOwner }()
	out, err := eval.lower(bodyExpr, env)
	if err != nil {
		if r.nativeLowerFailureRule == 0 && eval.failureRule != 0 {
			r.nativeLowerFailureRule, r.nativeLowerFailureSpan = eval.failureRule, eval.failureSpan
		}
		if r.nativeLowerFailureDetail == "" {
			r.nativeLowerFailureDetail = eval.failureDetail
		}
		return nativeLowered{}, err
	}
	return out, nil
}

func (e *nativeEvaluator) lower(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	if e.r.nativeTxn != nil && e.r.nativeTxn.noteErr != nil {
		return nativeLowered{}, e.r.nativeTxn.noteErr
	}
	out, err := e.lowerNode(s, env)
	if err == nil && e.r.nativeTxn != nil && e.r.nativeTxn.noteErr != nil {
		err = e.r.nativeTxn.noteErr
	}
	if err != nil && e.failureRule == 0 && s != nil {
		e.failureRule, e.failureSpan = s.rule, s.span
	}
	return out, err
}

func (e *nativeEvaluator) lowerNode(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	if s == nil || e.r.nativeBudget == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	if e.depth >= maxDepth {
		return nativeLowered{}, errNativeResource
	}
	if err := e.r.nativeBudget.Check(); err != nil {
		return nativeLowered{}, err
	}
	e.depth++
	defer func() { e.depth-- }()
	if s.rule == native.KQLParserRULE_expression {
		return e.lower(s.child(native.KQLParserRULE_orExpression), env)
	}
	switch s.rule {
	case native.KQLParserRULE_functionBody:
		token, ok := nativeCompactBodyToken(s)
		if !ok {
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.r.nativeBudget.Reserve(plan.NativeCost{Work: len(token.text) + 1, Depth: e.depth}); err != nil {
			return nativeLowered{}, err
		}
		if len(token.text) < 3 || token.text[0] != '{' || token.text[len(token.text)-1] != '}' || token.span.Start < 0 || token.span.End < token.span.Start || token.span.End-token.span.Start != len(token.text) {
			return nativeLowered{}, errNativeUnsupported
		}
		return e.lowerName(token.text[1:len(token.text)-1], plan.Span{Start: token.span.Start + 1, End: token.span.End - 1}, env)
	case native.KQLParserRULE_orExpression:
		return e.lowerBooleanChain(s, env, native.KQLParserRULE_andExpression, native.KQLParserOR)
	case native.KQLParserRULE_andExpression:
		return e.lowerBooleanChain(s, env, native.KQLParserRULE_notExpression, native.KQLParserAND)
	case native.KQLParserRULE_notExpression:
		if child := s.child(native.KQLParserRULE_notExpression); child != nil {
			value, err := e.lower(child, env)
			if err != nil {
				return nativeLowered{}, err
			}
			truth := plan.TNot(value.node.truth())
			return nativeLowered{node: node{t: &truth}}, nil
		}
		value, err := e.lower(s.child(native.KQLParserRULE_comparisonExpression), env)
		if err != nil {
			return nativeLowered{}, err
		}
		if s.hasToken(native.KQLParserNOT) {
			truth := plan.TNot(value.node.truth())
			value = nativeLowered{node: node{t: &truth}}
		}
		return value, nil
	case native.KQLParserRULE_comparisonExpression:
		return e.lowerComparison(s, env)
	case native.KQLParserRULE_additiveExpression:
		return e.lowerArithmetic(s, env, native.KQLParserRULE_multiplicativeExpression, "+", "-")
	case native.KQLParserRULE_multiplicativeExpression:
		return e.lowerArithmetic(s, env, native.KQLParserRULE_unaryExpression, "*", "/", "%")
	case native.KQLParserRULE_unaryExpression:
		if child := s.child(native.KQLParserRULE_unaryExpression); child != nil {
			value, err := e.lower(child, env)
			if err != nil {
				return nativeLowered{}, err
			}
			if value.node.t != nil {
				return nativeLowered{}, errNativeUnsupported
			}
			if s.hasToken(native.KQLParserMINUS) {
				if err := e.reserveNode(0, 1, e.depth); err != nil {
					return nativeLowered{}, err
				}
				value.node.v = &plan.Neg{Span: s.span, X: value.node.v}
			}
			return value, nil
		}
		return e.lower(s.child(native.KQLParserRULE_postfixExpression), env)
	case native.KQLParserRULE_postfixExpression:
		return e.lowerPostfix(s, env)
	case native.KQLParserRULE_primaryExpression:
		return e.lowerPrimary(s, env)
	case native.KQLParserRULE_literal:
		lit, ok := nativeLiteralSyntaxValue(s)
		if !ok {
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.reserveNode(len(litString(lit)), 0, e.depth); err != nil {
			return nativeLowered{}, err
		}
		return nativeLowered{node: nativeNodeForLiteral(lit), typeName: nativeLiteralType(lit)}, nil
	case native.KQLParserRULE_tabularExpression:
		return e.lowerTabularScalar(s, env)
	default:
		return nativeLowered{}, errNativeUnsupported
	}
}

func (e *nativeEvaluator) reserveNode(bytes, slots, depth int) error {
	return e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 1, Slots: slots, Bytes: bytes, Work: 1 + bytes, Depth: depth})
}

func (e *nativeEvaluator) lowerBooleanChain(s *nativeSyntax, env *nativeFrame, childRule, operator int) (nativeLowered, error) {
	values := make([]nativeLowered, 0, len(s.kids)/2+1)
	for _, kid := range s.kids {
		if kid == nil || kid.rule != childRule {
			continue
		}
		value, err := e.lower(kid, env)
		if err != nil {
			return nativeLowered{}, err
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return nativeLowered{}, errNativeUnsupported
	}
	if len(values) == 1 {
		return values[0], nil
	}
	items := make([]plan.Truth, len(values))
	for i, value := range values {
		items[i] = value.node.truth()
	}
	if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 12 * len(items), Slots: 2 * len(items), Work: 12 * len(items), Depth: e.depth}); err != nil {
		return nativeLowered{}, err
	}
	if operator == native.KQLParserOR {
		truth := plan.TOr(items...)
		return nativeLowered{node: node{t: &truth}}, nil
	}
	truth := plan.TAnd(items...)
	return nativeLowered{node: node{t: &truth}}, nil
}

func (e *nativeEvaluator) lowerArithmetic(s *nativeSyntax, env *nativeFrame, childRule int, ops ...string) (nativeLowered, error) {
	var values []nativeLowered
	var operators []string
	for _, kid := range s.kids {
		if kid == nil {
			continue
		}
		if kid.rule == childRule {
			value, err := e.lower(kid, env)
			if err != nil {
				return nativeLowered{}, err
			}
			values = append(values, value)
		} else if kid.token != 0 {
			for _, op := range ops {
				if kid.text == op {
					operators = append(operators, kid.text)
				}
			}
		}
	}
	if len(values) == 0 || len(operators)+1 != len(values) {
		return nativeLowered{}, errNativeUnsupported
	}
	out := values[0]
	for i := 1; i < len(values); i++ {
		right := values[i]
		if out.node.t != nil || right.node.t != nil || out.node.v == nil || right.node.v == nil {
			return nativeLowered{}, errNativeUnsupported
		}
		op := operators[i-1]
		if s.rule == native.KQLParserRULE_additiveExpression && nativeIntegerZero(right.node.v) && isNativeIntegerType(out.typeName) {
			if op == "+" || op == "-" {
				continue
			}
		}
		if s.rule == native.KQLParserRULE_additiveExpression && op == "+" && nativeIntegerZero(out.node.v) && isNativeIntegerType(right.typeName) {
			out = right
			continue
		}
		if err := e.reserveNode(0, 2, e.depth); err != nil {
			return nativeLowered{}, err
		}
		out.node.v = &plan.Arith{Span: s.span, Op: op, L: out.node.v, R: right.node.v}
		if out.typeName != right.typeName {
			out.typeName = ""
		}
	}
	return out, nil
}

func isNativeIntegerType(name string) bool {
	return strings.EqualFold(name, "long") || strings.EqualFold(name, "int")
}

func (e *nativeEvaluator) lowerComparison(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	leftSyntax := s.child(native.KQLParserRULE_additiveExpression)
	if leftSyntax == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	left, err := e.lower(leftSyntax, env)
	if err != nil {
		return nativeLowered{}, err
	}
	span := s.span
	if s.hasToken(native.KQLParserIN) || s.hasToken(native.KQLParserNOT_IN) || s.hasToken(native.KQLParserIN_CS) || s.hasToken(native.KQLParserNOT_IN_CS) {
		list := s.child(native.KQLParserRULE_expressionList)
		if list == nil || left.node.t != nil || left.node.v == nil {
			return nativeLowered{}, errNativeUnsupported
		}
		items := make([]plan.Expr, 0, len(list.kids)/2+1)
		for _, child := range list.kids {
			if child == nil || child.rule != native.KQLParserRULE_expression {
				continue
			}
			item, lowerErr := e.lower(child, env)
			if lowerErr != nil {
				return nativeLowered{}, lowerErr
			}
			if item.node.t != nil {
				return nativeLowered{}, errNativeUnsupported
			}
			items = append(items, item.node.value())
		}
		if len(items) == 0 {
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: len(items)*2 + 3, Slots: len(items), Work: len(items)*4 + 3, Depth: e.depth}); err != nil {
			return nativeLowered{}, err
		}
		truth := plan.Strict(&plan.In{Span: span, X: left.node.value(), Items: items, CI: s.hasToken(native.KQLParserIN_CS) || s.hasToken(native.KQLParserNOT_IN_CS)})
		if s.hasToken(native.KQLParserNOT_IN) || s.hasToken(native.KQLParserNOT_IN_CS) {
			truth = plan.TNot(truth)
		}
		return nativeLowered{node: node{t: &truth}}, nil
	}
	if s.hasToken(native.KQLParserBETWEEN) || s.hasToken(native.KQLParserNOT_BETWEEN) {
		parts := s.children(native.KQLParserRULE_additiveExpression)
		if len(parts) != 3 || left.node.t != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		lo, err := e.lower(parts[1], env)
		if err != nil {
			return nativeLowered{}, err
		}
		hi, err := e.lower(parts[2], env)
		if err != nil {
			return nativeLowered{}, err
		}
		if lo.node.t != nil || hi.node.t != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 10, Slots: 4, Work: 24, Depth: e.depth}); err != nil {
			return nativeLowered{}, err
		}
		truth := plan.TAnd(plan.Strict(compare(span, plan.Ge, left.node.value(), lo.node.value(), false)), plan.Strict(compare(span, plan.Le, left.node.value(), hi.node.value(), false)))
		if s.hasToken(native.KQLParserNOT_BETWEEN) {
			truth = plan.TNot(truth)
		}
		return nativeLowered{node: node{t: &truth}}, nil
	}
	if opctx := s.child(native.KQLParserRULE_comparisonOperator); opctx != nil {
		parts := s.children(native.KQLParserRULE_additiveExpression)
		if len(parts) != 2 {
			return nativeLowered{}, errNativeUnsupported
		}
		right, err := e.lower(parts[1], env)
		if err != nil {
			return nativeLowered{}, err
		}
		op := nativeSyntaxText(opctx)
		if op == "==" || op == "=" || op == "!=" {
			if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 2*(len(parts)+1) + 12, Slots: 8, Work: 32, Depth: e.depth}); err != nil {
				return nativeLowered{}, err
			}
			truth := equality(span, left.node, right.node, false)
			if op == "!=" {
				truth = plan.TNot(truth)
			}
			return nativeLowered{node: node{t: &truth}}, nil
		}
		if left.node.t != nil || right.node.t != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		var cmp *plan.Cmp
		switch op {
		case ">":
			cmp = compare(span, plan.Gt, left.node.v, right.node.v, false)
		case ">=":
			cmp = compare(span, plan.Ge, left.node.v, right.node.v, false)
		case "<":
			cmp = compare(span, plan.Lt, left.node.v, right.node.v, false)
		case "<=":
			cmp = compare(span, plan.Le, left.node.v, right.node.v, false)
		default:
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 2*(len(parts)+1) + 3, Slots: 4, Work: 16, Depth: e.depth}); err != nil {
			return nativeLowered{}, err
		}
		truth := plan.Strict(cmp)
		return nativeLowered{node: node{t: &truth}}, nil
	}
	if opctx := s.child(native.KQLParserRULE_stringOperator); opctx != nil {
		parts := s.children(native.KQLParserRULE_additiveExpression)
		if len(parts) != 2 || left.node.t != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		right, err := e.lower(parts[1], env)
		if err != nil {
			return nativeLowered{}, err
		}
		if right.node.t != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		name := strings.ToLower(nativeSyntaxText(opctx))
		negate := strings.HasPrefix(name, "not_")
		name = strings.TrimPrefix(name, "not_")
		op, ok := stringOps[name]
		if !ok {
			return nativeLowered{}, errNativeUnsupported
		}
		if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 8, Slots: 4, Work: 16, Depth: e.depth}); err != nil {
			return nativeLowered{}, err
		}
		truth := plan.Strict(&plan.Match{Span: span, X: left.node.value(), Pattern: right.node.value(), Kind: op.kind, CI: op.ci})
		if negate {
			truth = plan.TNot(truth)
		}
		return nativeLowered{node: node{t: &truth}}, nil
	}
	if len(s.children(native.KQLParserRULE_additiveExpression)) == 1 {
		return left, nil
	}
	return nativeLowered{}, errNativeUnsupported
}

func (e *nativeEvaluator) lowerPostfix(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	primary := s.child(native.KQLParserRULE_primaryExpression)
	if primary == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	value, err := e.lower(primary, env)
	if err != nil {
		return nativeLowered{}, err
	}
	for _, postfix := range s.kids {
		if postfix == nil || postfix.rule != native.KQLParserRULE_postfixOperator {
			continue
		}
		if value.node.t != nil || value.node.v == nil {
			return nativeLowered{}, errNativeUnsupported
		}
		if postfix.hasToken(native.KQLParserLBRACKET) {
			keySyntax := postfix.child(native.KQLParserRULE_expression)
			if keySyntax == nil {
				return nativeLowered{}, errNativeUnsupported
			}
			key, err := e.lower(keySyntax, env)
			if err != nil {
				return nativeLowered{}, err
			}
			if key.node.t != nil {
				return nativeLowered{}, errNativeUnsupported
			}
			if err := e.reserveNode(0, 2, e.depth); err != nil {
				return nativeLowered{}, err
			}
			value.node = valueOf(&plan.Index{Span: postfix.span, X: value.node.v, Key: key.node.value()})
			continue
		}
		if postfix.hasToken(native.KQLParserDOT) {
			member := postfix.child(native.KQLParserRULE_propertyMemberName)
			name := nativeIdentifierText(member)
			if name == "" {
				return nativeLowered{}, errNativeUnsupported
			}
			if err := e.reserveNode(len(name), 2, e.depth); err != nil {
				return nativeLowered{}, err
			}
			value.node = valueOf(&plan.Index{Span: postfix.span, X: value.node.v, Key: plan.Str(name)})
			continue
		}
		return nativeLowered{}, errNativeUnsupported
	}
	return value, nil
}

func (e *nativeEvaluator) lowerPrimary(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	if s == nil {
		return nativeLowered{}, errNativeUnsupported
	}
	for _, kid := range s.kids {
		if kid != nil && kid.token == native.KQLParserQUOTED_IDENTIFIER {
			return e.lowerIdentifier(kid, env)
		}
	}
	if id := s.child(native.KQLParserRULE_identifier); id != nil {
		return e.lowerIdentifier(id, env)
	}
	if lit := s.child(native.KQLParserRULE_literal); lit != nil {
		return e.lower(lit, env)
	}
	if expr := s.child(native.KQLParserRULE_expression); expr != nil {
		return e.lower(expr, env)
	}
	if call := s.child(native.KQLParserRULE_functionCall); call != nil {
		return e.lowerFunctionCall(call, env)
	}
	if iff := s.child(native.KQLParserRULE_iffExpression); iff != nil {
		return e.lowerIff(iff, env)
	}
	if cases := s.child(native.KQLParserRULE_caseExpression); cases != nil {
		return e.lowerCase(cases, env)
	}
	if array := s.child(native.KQLParserRULE_arrayExpression); array != nil {
		return e.lowerArray(array, env)
	}
	return nativeLowered{}, errNativeUnsupported
}

func (e *nativeEvaluator) lowerIdentifier(id *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	name, ok := nativeFunctionName(id)
	if !ok || name == "" {
		return nativeLowered{}, errNativeUnsupported
	}
	return e.lowerName(name, id.span, env)
}

func (e *nativeEvaluator) lowerName(name string, span plan.Span, env *nativeFrame) (nativeLowered, error) {
	if name == "" {
		return nativeLowered{}, errNativeUnsupported
	}
	if binding := env.lookup(name); binding != nil {
		switch binding.kind {
		case nativeValueBinding:
			copy, err := cloneNativeNode(binding.value, e.r.nativeBudget, false, e.depth)
			return nativeLowered{node: copy, typeName: binding.typeName}, err
		case nativeScalarBinding:
			if e.active[binding.id] {
				return nativeLowered{}, errNativeResource
			}
			e.active[binding.id] = true
			value, err := e.lower(binding.rhs, binding.captured)
			delete(e.active, binding.id)
			if err == nil && value.typeName == "" {
				value.typeName = binding.typeName
			}
			return value, err
		case nativeFunctionBinding:
			return nativeLowered{}, errNativeUnsupported
		}
	}
	if err := e.reserveNode(len(name), 0, e.depth); err != nil {
		return nativeLowered{}, err
	}
	return nativeLowered{node: valueOf(&plan.Field{Span: span, Name: name, NoLet: true})}, nil
}

func (e *nativeEvaluator) lowerFunctionCall(call *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	nameSyntax := call.child(native.KQLParserRULE_identifier)
	if nameSyntax == nil {
		for _, kid := range call.kids {
			if kid != nil && kid.token == native.KQLParserQUOTED_IDENTIFIER {
				nameSyntax = kid
				break
			}
		}
	}
	name, ok := nativeFunctionName(nameSyntax)
	if !ok {
		return nativeLowered{}, errNativeUnsupported
	}
	var args []node
	if list := call.child(native.KQLParserRULE_argumentList); list != nil {
		for _, arg := range list.kids {
			if arg == nil || arg.rule != native.KQLParserRULE_argument {
				continue
			}
			if arg.hasToken(native.KQLParserASSIGN) {
				return nativeLowered{}, errNativeUnsupported
			}
			expr := arg.child(native.KQLParserRULE_expression)
			if expr == nil {
				return nativeLowered{}, errNativeUnsupported
			}
			value, err := e.lower(expr, env)
			if err != nil {
				return nativeLowered{}, err
			}
			args = append(args, value.node)
		}
	}
	if binding := env.lookup(name); binding != nil && !isDefaultKustoFunction(name) {
		if binding.kind != nativeFunctionBinding || binding.function == nil {
			detail := "function name " + name + " resolved to non-function lexical binding"
			if binding.kind != nativeFunctionBinding {
				detail += " (kind mismatch)"
			}
			if binding.function == nil {
				detail += " (nil function)"
			}
			e.noteFailure(detail)
			return nativeLowered{}, errNativeUnsupported
		}
		if e.owner != nil && binding.function != e.owner {
			if e.r.nativeTxn == nil {
				return nativeLowered{}, errNativeUnsupported
			}
		}
		out, err := e.r.instantiateNativeFunction(binding.function, args, call.span, e.depth)
		if err != nil {
			e.noteFailure("nested lexical function failed: " + name)
			return out, err
		}
		if e.owner != nil && binding.function != e.owner {
			if err := e.r.nativeTxn.stageDependency(e.owner, binding.function, e.r.nativeBudget); err != nil {
				return nativeLowered{}, err
			}
		}
		return out, nil
	}
	for i, arg := range args {
		args[i] = e.scalarValue(arg, call.span)
	}
	parser := &parser{r: e.r}
	return nativeLowered{node: parser.callNodes(call.span, name, args)}, nil
}

func (e *nativeEvaluator) scalarValue(value node, span plan.Span) node {
	if value.t == nil {
		return value
	}
	truth := *value.t
	inner := (&parser{r: e.r}).callNodes(span, "iff", []node{valueOf(truth.F), valueOf(&plan.Lit{Kind: plan.Bool, Text: "false"}), valueOf(&plan.Lit{Kind: plan.Null})})
	return (&parser{r: e.r}).callNodes(span, "iff", []node{valueOf(truth.T), valueOf(&plan.Lit{Kind: plan.Bool, Text: "true"}), inner})
}

func (e *nativeEvaluator) noteFailure(detail string) {
	if e.failureDetail == "" {
		e.failureDetail = detail
	}
}

func (e *nativeEvaluator) lowerIff(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	args, err := e.lowerExpressionChildren(s, env)
	if err != nil {
		return nativeLowered{}, err
	}
	if len(args) != 3 {
		return nativeLowered{}, errNativeUnsupported
	}
	if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 8, Slots: 6, Work: 24, Depth: e.depth}); err != nil {
		return nativeLowered{}, err
	}
	for i := 1; i < len(args); i++ {
		args[i] = e.scalarValue(args[i], s.span)
	}
	return nativeLowered{node: (&parser{r: e.r}).callNodes(s.span, "iff", args)}, nil
}

func (e *nativeEvaluator) lowerCase(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	var args []node
	for _, branch := range s.kids {
		if branch == nil {
			continue
		}
		if branch.rule == native.KQLParserRULE_caseBranch {
			values, err := e.lowerExpressionChildren(branch, env)
			if err != nil {
				return nativeLowered{}, err
			}
			if len(values) != 2 {
				return nativeLowered{}, errNativeUnsupported
			}
			args = append(args, values...)
		} else if branch.rule == native.KQLParserRULE_expression {
			value, err := e.lower(branch, env)
			if err != nil {
				return nativeLowered{}, err
			}
			args = append(args, value.node)
		}
	}
	if len(args) < 3 {
		return nativeLowered{}, errNativeUnsupported
	}
	if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: 8 * len(args), Slots: 2 * len(args), Work: 20 * len(args), Depth: e.depth}); err != nil {
		return nativeLowered{}, err
	}
	for i := 1; i < len(args); i += 2 {
		args[i] = e.scalarValue(args[i], s.span)
	}
	if len(args)%2 == 1 {
		args[len(args)-1] = e.scalarValue(args[len(args)-1], s.span)
	}
	return nativeLowered{node: (&parser{r: e.r}).callNodes(s.span, "case", args)}, nil
}

func (e *nativeEvaluator) lowerArray(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	var args []node
	if list := s.child(native.KQLParserRULE_expressionList); list != nil {
		var err error
		args, err = e.lowerExpressionChildren(list, env)
		if err != nil {
			return nativeLowered{}, err
		}
	}
	if err := e.r.nativeBudget.Reserve(plan.NativeCost{Nodes: len(args) + 2, Slots: len(args) + 1, Work: len(args)*2 + 2, Depth: e.depth}); err != nil {
		return nativeLowered{}, err
	}
	return nativeLowered{node: (&parser{r: e.r}).callNodes(s.span, "array", args)}, nil
}

func (e *nativeEvaluator) lowerExpressionChildren(s *nativeSyntax, env *nativeFrame) ([]node, error) {
	var out []node
	for _, child := range s.kids {
		if child == nil || child.rule != native.KQLParserRULE_expression {
			continue
		}
		value, err := e.lower(child, env)
		if err != nil {
			return nil, err
		}
		out = append(out, value.node)
	}
	return out, nil
}

func (e *nativeEvaluator) lowerTabularScalar(s *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	if s == nil || nativeSyntaxContainsToken(s, native.KQLParserPIPE) || s.child(native.KQLParserRULE_tabularOperator) != nil || s.child(native.KQLParserRULE_implicitInputOperators) != nil {
		e.noteFailure("tabular wrapper contains pipe/operator/implicit-input syntax")
		return nativeLowered{}, errNativeUnsupported
	}
	source := s.child(native.KQLParserRULE_tabularSource)
	if source == nil {
		e.noteFailure("tabular wrapper has no tabularSource child")
		return nativeLowered{}, errNativeUnsupported
	}
	if table := source.child(native.KQLParserRULE_tableName); table != nil {
		if table.child(native.KQLParserRULE_databaseTableName) != nil {
			return nativeLowered{}, errNativeUnsupported
		}
		id := table.child(native.KQLParserRULE_identifier)
		if id == nil {
			for _, kid := range table.kids {
				if kid != nil && kid.token == native.KQLParserQUOTED_IDENTIFIER {
					return e.lowerIdentifier(kid, env)
				}
			}
		}
		if lit, ok := nativeIdentifierLiteral(id); ok {
			if err := e.reserveNode(len(litString(lit)), 0, e.depth); err != nil {
				return nativeLowered{}, err
			}
			return nativeLowered{node: nativeNodeForLiteral(lit), typeName: nativeLiteralType(lit)}, nil
		}
		if id == nil {
			return nativeLowered{}, errNativeUnsupported
		}
		return e.lowerIdentifier(id, env)
	}
	if call := source.child(native.KQLParserRULE_functionCall); call != nil {
		return e.lowerFunctionCall(call, env)
	}
	if nested := source.child(native.KQLParserRULE_tabularExpression); nested != nil && s.hasToken(native.KQLParserLPAREN) {
		return e.lowerTabularScalar(nested, env)
	}
	return nativeLowered{}, errNativeUnsupported
}

func nativeSyntaxContainsToken(s *nativeSyntax, token int) bool {
	if s == nil {
		return false
	}
	if s.token == token {
		return true
	}
	for _, kid := range s.kids {
		if nativeSyntaxContainsToken(kid, token) {
			return true
		}
	}
	return false
}

func nativeIdentifierLiteral(id *nativeSyntax) (plan.Expr, bool) {
	if id == nil || id.rule != native.KQLParserRULE_identifier {
		return nil, false
	}
	for _, kid := range id.kids {
		if kid == nil || kid.token == 0 {
			continue
		}
		switch kid.token {
		case native.KQLParserINT_NUMBER, native.KQLParserLONG_NUMBER, native.KQLParserHEX_NUMBER:
			return &plan.Lit{Kind: plan.Int, Text: kid.text}, true
		case native.KQLParserREAL_NUMBER, native.KQLParserDECIMAL_NUMBER:
			return &plan.Lit{Kind: plan.Float, Text: kid.text}, true
		case native.KQLParserTRUE:
			return &plan.Lit{Kind: plan.Bool, Text: "true"}, true
		case native.KQLParserFALSE:
			return &plan.Lit{Kind: plan.Bool, Text: "false"}, true
		}
	}
	return nil, false
}

func (e *nativeEvaluator) lowerScalarFunctionCall(call *nativeSyntax, env *nativeFrame) (nativeLowered, error) {
	return e.lowerFunctionCall(call, env)
}

func nativeNodeForLiteral(lit plan.Expr) node {
	if lit == nil {
		return node{}
	}
	return valueOf(lit)
}

func nativeLiteralType(lit plan.Expr) string {
	switch x := lit.(type) {
	case *plan.Lit:
		if x.Kind == plan.Int {
			return "long"
		}
		if x.Kind == plan.Float {
			return "real"
		}
		if x.Kind == plan.Bool {
			return "bool"
		}
		if x.Kind == plan.String {
			return "string"
		}
	}
	return ""
}

func litString(lit plan.Expr) string {
	if x, ok := lit.(*plan.Lit); ok {
		return x.Text
	}
	return ""
}

func valueOf(expr plan.Expr) node { return value(expr) }

func cloneNativeNode(n node, budget *nativeBudget, closeFields bool, depth int) (node, error) {
	cost := plan.NativeCost{}
	if n.v != nil {
		if err := measureNativeExpr(n.v, &cost, depth); err != nil {
			return node{}, err
		}
	}
	if n.t != nil {
		if n.t.T != nil {
			if err := measureNativeExpr(n.t.T, &cost, depth); err != nil {
				return node{}, err
			}
		}
		if n.t.F != nil {
			if err := measureNativeExpr(n.t.F, &cost, depth); err != nil {
				return node{}, err
			}
		}
	}
	if cost.Nodes == 0 {
		return n, nil
	}
	if err := budget.Reserve(plan.NativeCost{Nodes: cost.Nodes, Slots: cost.Slots, Work: cost.Work + cost.Nodes, Depth: depth + cost.Depth}); err != nil {
		return node{}, err
	}
	mapExpr := func(expr plan.Expr) plan.Expr {
		if expr == nil {
			return nil
		}
		return plan.Map(expr, func(item plan.Expr) plan.Expr {
			if closeFields {
				if field, ok := item.(*plan.Field); ok {
					field.NoLet = true
				}
			}
			return item
		})
	}
	out := node{}
	if n.v != nil {
		out.v = mapExpr(n.v)
	}
	if n.t != nil {
		out.t = &plan.Truth{T: mapExpr(n.t.T), F: mapExpr(n.t.F)}
	}
	return out, nil
}

func measureNativeExpr(expr plan.Expr, cost *plan.NativeCost, depth int) error {
	if expr == nil {
		return nil
	}
	if depth > maxDepth || cost.Nodes >= nativeNodeLimit {
		return errNativeResource
	}
	cost.Nodes++
	cost.Work++
	if depth+1 > cost.Depth {
		cost.Depth = depth + 1
	}
	visit := func(child plan.Expr) error { return measureNativeExpr(child, cost, depth+1) }
	visitList := func(items []plan.Expr) error {
		if len(items) > nativeSlotLimit-cost.Slots {
			return errNativeResource
		}
		cost.Slots += len(items)
		for _, item := range items {
			if err := visit(item); err != nil {
				return err
			}
		}
		return nil
	}
	switch x := expr.(type) {
	case *plan.And:
		return visitList(x.Items)
	case *plan.Or:
		return visitList(x.Items)
	case *plan.Not:
		return visit(x.X)
	case *plan.Cmp:
		if err := visit(x.L); err != nil {
			return err
		}
		return visit(x.R)
	case *plan.Match:
		if err := visit(x.X); err != nil {
			return err
		}
		return visit(x.Pattern)
	case *plan.In:
		if err := visit(x.X); err != nil {
			return err
		}
		return visitList(x.Items)
	case *plan.IsNull:
		return visit(x.X)
	case *plan.IsEmpty:
		return visit(x.X)
	case *plan.Arith:
		if err := visit(x.L); err != nil {
			return err
		}
		return visit(x.R)
	case *plan.Neg:
		return visit(x.X)
	case *plan.Call:
		return visitList(x.Args)
	case *plan.Index:
		if err := visit(x.X); err != nil {
			return err
		}
		return visit(x.Key)
	case *plan.Field:
		cost.Bytes += len(x.Name)
	case *plan.Lit:
		cost.Bytes += len(x.Text)
	case *plan.AnyField, *plan.EventTime, *plan.Star:
	case *plan.OpaqueExpr:
		return errNativeUnsupported
	default:
		return errNativeUnsupported
	}
	if cost.Bytes > nativeNodeLimit*1024 || cost.Work > nativeWorkLimit {
		return errNativeResource
	}
	return nil
}

func (b *nativeBudget) addClosedNode(n node) error {
	cost := plan.NativeCost{}
	if n.v != nil {
		if err := measureNativeExpr(n.v, &cost, 0); err != nil {
			return err
		}
	}
	if n.t != nil {
		if n.t.T != nil {
			if err := measureNativeExpr(n.t.T, &cost, 0); err != nil {
				return err
			}
		}
		if n.t.F != nil {
			if err := measureNativeExpr(n.t.F, &cost, 0); err != nil {
				return err
			}
		}
	}
	if cost.Nodes == 0 || cost.Work == 0 {
		return errNativeUnsupported
	}
	nodes, ok1 := addWithin(b.closed.Nodes, cost.Nodes, nativeNodeLimit)
	slots, ok2 := addWithin(b.closed.Slots, cost.Slots, nativeSlotLimit)
	bytes, ok3 := addWithin(b.closed.Bytes, cost.Bytes, b.limit.Bytes)
	work, ok4 := addWithin(b.closed.Work, cost.Work, nativeWorkLimit)
	depth := max(b.closed.Depth, cost.Depth)
	if !ok1 || !ok2 || !ok3 || !ok4 || depth > b.limit.Depth {
		return errNativeResource
	}
	b.closed = plan.NativeCost{Nodes: nodes, Slots: slots, Bytes: bytes, Work: work, Depth: depth}
	return nil
}
