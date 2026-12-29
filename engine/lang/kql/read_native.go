package kql

import (
	"context"
	"errors"
	"strings"

	antlr "github.com/antlr4-go/antlr/v4"
	native "github.com/craftedsignal/kql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

type nativeFunction struct {
	name           string
	span           plan.Span
	params         []plan.Param
	body           node
	locals         map[string]node
	helperNames    map[string]*nativeFunction
	unsupported    bool
	invalidDefault bool
	requiresNative bool
	reader         *reader
	declaration    *plan.Let
	dependencies   map[*nativeFunction]bool
	syntaxBody     *nativeSyntax
	syntaxParams   *nativeSyntax
	formals        []nativeFormal
	captured       *nativeFrame
	id             nativeDeclID
}

// nativeHooks contains per-reader test seams. Production readers leave it nil.
// Hook arguments are owned plan values, never borrowed SDK callbacks.
type nativeHooks struct {
	afterExpansion       func(index int, stagedNotes []plan.Note) error
	afterFailure         func(span plan.Span, failure error, used, rejected plan.NativeCost, phase string, failedRule int, failedSpan plan.Span, detail string)
	onStagedNativeNote   func(note plan.Note)
	afterClosedAdmission func()
}

type nativeDependencyEdge struct {
	owner, dependency *nativeFunction
}

type nativeExpansionTxn struct {
	liveQuery   *plan.Query
	stagedQuery plan.Query
	previous    *nativeExpansionTxn
	edges       map[nativeDependencyEdge]bool
	noteErr     error
}

type nativeDependencyReplacement struct {
	owner *nativeFunction
	deps  map[*nativeFunction]bool
}

type nativeExpansionCommit struct {
	query          *plan.Query
	notes          []plan.Note
	replaceNotes   bool
	dependencies   []nativeDependencyReplacement
	declarations   []*plan.Let
	expansionCount int
}

func (r *reader) beginNativeExpansion() (*nativeExpansionTxn, func(), error) {
	if r == nil || r.q == nil || r.nativeBudget == nil {
		return nil, nil, errNativeResource
	}
	if err := r.nativeBudget.Reserve(plan.NativeCost{Nodes: 1, Slots: 1, Work: 1}); err != nil {
		return nil, nil, err
	}
	live := r.q
	tx := &nativeExpansionTxn{liveQuery: live, previous: r.nativeTxn}
	tx.stagedQuery = *live
	// Do not retain or append through the live Notes slice's backing array.
	tx.stagedQuery.Notes = nil
	r.q = &tx.stagedQuery
	r.nativeTxn = tx
	return tx, func() {
		r.q = live
		r.nativeTxn = tx.previous
	}, nil
}

func (r *reader) appendNativeAwareNote(note plan.Note) {
	if r == nil || r.q == nil {
		return
	}
	tx := r.nativeTxn
	if tx == nil {
		r.q.Notes = append(r.q.Notes, note)
		return
	}
	if tx.noteErr != nil {
		return
	}
	if r.nativeBudget == nil {
		tx.noteErr = errNativeResource
		return
	}
	if err := r.nativeBudget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
		tx.noteErr = err
		return
	}
	tx.stagedQuery.Notes = append(tx.stagedQuery.Notes, note)
	if r.nativeHooks != nil && r.nativeHooks.onStagedNativeNote != nil {
		r.nativeHooks.onStagedNativeNote(note)
	}
}

func (tx *nativeExpansionTxn) stageDependency(owner, dependency *nativeFunction, budget *nativeBudget) error {
	if tx == nil || owner == nil || dependency == nil || owner == dependency || owner.dependencies[dependency] {
		return nil
	}
	edge := nativeDependencyEdge{owner: owner, dependency: dependency}
	if tx.edges != nil && tx.edges[edge] {
		return nil
	}
	if err := budget.Reserve(plan.NativeCost{Nodes: 1, Slots: 1, Work: 1}); err != nil {
		return err
	}
	if tx.edges == nil {
		tx.edges = make(map[nativeDependencyEdge]bool)
	}
	tx.edges[edge] = true
	return nil
}

func (tx *nativeExpansionTxn) prepare(root *nativeFunction, budget *nativeBudget, expansionCount int, afterExpansion func(int, []plan.Note) error) (*nativeExpansionCommit, error) {
	if tx == nil || tx.liveQuery == nil || budget == nil {
		return nil, errNativeResource
	}
	if err := budget.Check(); err != nil {
		return nil, err
	}
	edgeCount := len(tx.edges)
	if edgeCount > (nativeSlotLimit-1)/2 {
		return nil, errNativeResource
	}
	if err := budget.Reserve(plan.NativeCost{Nodes: edgeCount + 1}); err != nil {
		return nil, err
	}
	maxMarks := 1 + 2*edgeCount
	if err := budget.Reserve(plan.NativeCost{Slots: edgeCount}); err != nil {
		return nil, err
	}
	owners := make([]*nativeFunction, 0, edgeCount)
	if err := budget.Reserve(plan.NativeCost{Slots: maxMarks}); err != nil {
		return nil, err
	}
	marks := make([]*nativeFunction, 0, maxMarks)
	grouped := make(map[*nativeFunction][]*nativeFunction, edgeCount)
	markSeen := make(map[*nativeFunction]bool, maxMarks)
	appendMark := func(fn *nativeFunction) error {
		if fn == nil {
			return nil
		}
		if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
			return err
		}
		if markSeen[fn] {
			return nil
		}
		if err := budget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
			return err
		}
		markSeen[fn] = true
		if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
			return err
		}
		marks = append(marks, fn)
		return nil
	}
	if err := appendMark(root); err != nil {
		return nil, err
	}
	if err := budget.Reserve(plan.NativeCost{Work: edgeCount}); err != nil {
		return nil, err
	}
	for edge := range tx.edges {
		if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
			return nil, err
		}
		groupedDeps, ok := grouped[edge.owner]
		if !ok {
			if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
				return nil, err
			}
			owners = append(owners, edge.owner)
		}
		if err := budget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
			return nil, err
		}
		groupedDeps = append(groupedDeps, edge.dependency)
		if ok {
			if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
				return nil, err
			}
		} else if err := budget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
			return nil, err
		}
		grouped[edge.owner] = groupedDeps
		if err := appendMark(edge.owner); err != nil {
			return nil, err
		}
		if err := appendMark(edge.dependency); err != nil {
			return nil, err
		}
	}
	if err := budget.Reserve(plan.NativeCost{Slots: len(owners)}); err != nil {
		return nil, err
	}
	prepared := make([]nativeDependencyReplacement, 0, len(owners))
	if err := budget.Reserve(plan.NativeCost{Work: len(owners)}); err != nil {
		return nil, err
	}
	for _, owner := range owners {
		if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
			return nil, err
		}
		groupedForOwner := grouped[owner]
		newEdges := len(groupedForOwner)
		entryCount := len(owner.dependencies) + newEdges
		if err := budget.Reserve(plan.NativeCost{Nodes: entryCount + 1}); err != nil {
			return nil, err
		}
		deps := make(map[*nativeFunction]bool, entryCount)
		if err := budget.Reserve(plan.NativeCost{Work: len(owner.dependencies)}); err != nil {
			return nil, err
		}
		for dependency := range owner.dependencies {
			if err := budget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
				return nil, err
			}
			deps[dependency] = true
		}
		if err := budget.Reserve(plan.NativeCost{Work: len(groupedForOwner)}); err != nil {
			return nil, err
		}
		for _, dependency := range groupedForOwner {
			if err := budget.Reserve(plan.NativeCost{Slots: 1, Work: 1}); err != nil {
				return nil, err
			}
			deps[dependency] = true
		}
		if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
			return nil, err
		}
		prepared = append(prepared, nativeDependencyReplacement{owner: owner, deps: deps})
	}
	if err := budget.Reserve(plan.NativeCost{Slots: len(marks)}); err != nil {
		return nil, err
	}
	declarations := make([]*plan.Let, 0, len(marks))
	if err := budget.Reserve(plan.NativeCost{Work: len(marks)}); err != nil {
		return nil, err
	}
	for _, fn := range marks {
		if fn.declaration != nil {
			if err := budget.Reserve(plan.NativeCost{Work: 1}); err != nil {
				return nil, err
			}
			declarations = append(declarations, fn.declaration)
		}
	}
	combined := tx.liveQuery.Notes
	replaceNotes := len(tx.stagedQuery.Notes) != 0
	if replaceNotes {
		count := len(tx.liveQuery.Notes) + len(tx.stagedQuery.Notes)
		if err := budget.Reserve(plan.NativeCost{Slots: count, Work: count}); err != nil {
			return nil, err
		}
		combined = make([]plan.Note, 0, count)
		combined = append(combined, tx.liveQuery.Notes...)
		combined = append(combined, tx.stagedQuery.Notes...)
	}
	var hookNotes []plan.Note
	if afterExpansion != nil {
		if err := budget.Reserve(plan.NativeCost{Slots: len(combined), Work: len(combined)}); err != nil {
			return nil, err
		}
		hookNotes = append([]plan.Note(nil), combined...)
	}
	commit := &nativeExpansionCommit{
		query: tx.liveQuery, notes: combined, replaceNotes: replaceNotes,
		dependencies: prepared, declarations: declarations,
		expansionCount: expansionCount,
	}
	if afterExpansion != nil {
		if err := afterExpansion(expansionCount, hookNotes); err != nil {
			return nil, err
		}
	}
	if err := budget.Check(); err != nil {
		return nil, err
	}
	return commit, nil
}

func (c *nativeExpansionCommit) apply(r *reader) {
	if c.replaceNotes {
		c.query.Notes = c.notes
	}
	for _, replacement := range c.dependencies {
		replacement.owner.dependencies = replacement.deps
	}
	for _, declaration := range c.declarations {
		declaration.Expanded = true
		declaration.Opaque = nil
	}
	r.nativeExpanded = true
	r.nativeExpansionCount = c.expansionCount
}

// collectNativeFunctions materializes scalar bodies while callback contexts are
// borrowed, publishing them only after the complete walk succeeds.
func collectNativeFunctions(ctx context.Context, text string, base int, r *reader) (map[plan.Span]*nativeFunction, error) {
	if r == nil || r.q == nil {
		return nil, errors.New("native reader has no query transaction")
	}
	if r.nativeBudget == nil {
		r.nativeBudget = newNativeBudget(ctx, nativeLimits{Nodes: nativeNodeLimit, Slots: nativeSlotLimit, Bytes: len(text), Work: nativeWorkLimit, Depth: maxDepth})
	}
	// Canonical helpers may add notes while lowering. Keep those notes with the
	// temporary callback-owned plan until the entire walk and lowering succeed.
	stagedQuery := *r.q
	stagedQuery.Notes = append([]plan.Note(nil), r.q.Notes...)
	stagedReader := *r
	stagedReader.q = &stagedQuery
	out := map[plan.Span]*nativeFunction{}
	offsets := []int{0}
	for i := range text {
		if i > 0 {
			offsets = append(offsets, i)
		}
	}
	offsets = append(offsets, len(text))
	byteAt := func(pos int) (int, bool) {
		if pos < 0 || pos >= len(offsets) {
			return 0, false
		}
		return base + offsets[pos], true
	}
	listener := &nativeCollector{out: out, byteAt: byteAt, reader: &stagedReader, budget: r.nativeBudget}
	walkErr := native.WalkSyntaxContext(ctx, text, listener)
	if listener.err != nil {
		return nil, listener.err
	}
	if walkErr != nil {
		return nil, walkErr
	}
	if len(stagedQuery.Notes) > len(r.q.Notes) {
		r.q.Notes = append(r.q.Notes, stagedQuery.Notes[len(r.q.Notes):]...)
	}
	for _, fn := range out {
		rebindNativeReader(fn, r, map[*nativeFunction]bool{})
	}
	return out, nil
}

func rebindNativeReader(fn *nativeFunction, r *reader, seen map[*nativeFunction]bool) {
	if fn == nil || seen[fn] {
		return
	}
	seen[fn] = true
	fn.reader = r
	for _, helper := range fn.helperNames {
		rebindNativeReader(helper, r, seen)
	}
	for dep := range fn.dependencies {
		rebindNativeReader(dep, r, seen)
	}
}

type nativeCollector struct {
	native.BaseKQLParserListener
	out    map[plan.Span]*nativeFunction
	byteAt func(int) (int, bool)
	reader *reader
	index  int
	err    error
	budget *nativeBudget
}

func (l *nativeCollector) EnterLetStatement(c *native.LetStatementContext) {
	if l.err != nil {
		return
	}
	var body antlr.Tree
	if direct := c.FunctionBody(); direct != nil {
		body = direct.(antlr.Tree)
	}
	params := c.FunctionParameters()
	if body == nil && params != nil {
		// The SDK exposes simple braced function bodies through the direct
		// LetStatement TabularExpression/Expression alternatives. Bodies with
		// local lets use FunctionBodyContext instead.
		if direct := c.TabularExpression(); direct != nil {
			body = direct.(antlr.Tree)
		} else if direct := c.Expression(); direct != nil {
			body = direct.(antlr.Tree)
		}
	}
	if body == nil || params == nil || c.Identifier() == nil && c.QUOTED_IDENTIFIER() == nil {
		return
	}
	start, ok1 := l.byteAt(c.GetStart().GetStart())
	end, ok2 := l.byteAt(c.GetStop().GetStop() + 1)
	if !ok1 || !ok2 || start > end {
		return
	}
	if c.SEMICOLON() != nil {
		end -= len(c.SEMICOLON().GetText())
	}
	var nameTree antlr.Tree
	if c.Identifier() != nil {
		nameTree = c.Identifier()
	} else {
		nameTree = c.QUOTED_IDENTIFIER()
	}
	nameSyntax, err := snapshotNativeSyntax(nameTree, l.byteAt, l.budget, 1)
	if err != nil {
		l.err = err
		return
	}
	name, ok := nativeFunctionName(nameSyntax)
	if !ok {
		l.err = errNativeUnsupported
		return
	}
	fn := &nativeFunction{name: name, span: plan.Span{Start: start, End: end}, locals: map[string]node{}, reader: l.reader, dependencies: map[*nativeFunction]bool{}, id: freshNativeDeclID()}
	fn.syntaxBody, l.err = snapshotNativeSyntax(body, l.byteAt, l.budget, 1)
	if l.err != nil {
		return
	}
	fn.syntaxParams, l.err = snapshotNativeSyntax(params.(antlr.Tree), l.byteAt, l.budget, 1)
	if l.err != nil {
		return
	}
	var hasDefault bool
	fn.params, fn.formals, hasDefault, fn.unsupported, fn.invalidDefault = nativeParamsFromSyntax(fn.syntaxParams)
	_, compactBody := nativeCompactBodyToken(fn.syntaxBody)
	fn.requiresNative = len(fn.syntaxBody.children(native.KQLParserRULE_functionBodyLet)) > 0 || hasDefault || compactBody
	if !fn.requiresNative {
		var identity bool
		identity, l.err = nativeScalarFormalIdentity(fn, l.budget)
		if l.err != nil {
			return
		}
		fn.requiresNative = identity
	}
	l.out[fn.span] = fn
	l.index++
}

func compileNestedNativeFunction(r *reader, body native.IFunctionBodyContext, params native.IFunctionParametersContext, name string, byteAt func(int) (int, bool), captures map[string]node) (*nativeFunction, bool) {
	if body == nil || params == nil {
		return nil, false
	}
	fn := &nativeFunction{name: name, reader: r, locals: map[string]node{}, helperNames: map[string]*nativeFunction{}, dependencies: map[*nativeFunction]bool{}}
	for n, v := range captures {
		fn.locals[n] = v
	}
	for _, p := range params.AllFunctionParameter() {
		if p.Identifier() == nil || p.TabularParameterType() != nil {
			return nil, false
		}
		param := plan.Param{Name: p.Identifier().GetText()}
		if p.TypeSpecifier() != nil {
			param.Type = p.TypeSpecifier().GetText()
		}
		// A nested formal hides a captured local with the same spelling.
		delete(fn.locals, param.Name)
		if p.Expression() != nil {
			value, ok := nativeLiteral(p.Expression())
			if !ok {
				return nil, false
			}
			param.Default = value
		}
		fn.params = append(fn.params, param)
	}
	for _, local := range body.AllFunctionBodyLet() {
		if local.Identifier() == nil {
			return nil, false
		}
		if local.FunctionBody() != nil {
			return nil, false
		}
		var n node
		var ok bool
		if local.Expression() != nil {
			n, ok = nativeExpression(local.Expression(), r, byteAt, fn.locals)
		} else {
			n, ok = lowerNativeScalarWrapper(local.TabularExpression(), r, byteAt, fn.locals)
		}
		if !ok {
			return nil, false
		}
		fn.locals[local.Identifier().GetText()] = n
	}
	var n node
	var ok bool
	if body.Expression() != nil {
		n, ok = nativeExpression(body.Expression(), r, byteAt, fn.locals)
	} else {
		n, ok = lowerNativeScalarWrapper(body.TabularExpression(), r, byteAt, fn.locals)
	}
	if !ok {
		return nil, false
	}
	fn.body = n
	return fn, true
}

// lowerNativeScalarWrapper accepts only the native grammar's exact no-pipe
// scalar-compatible alternatives. It deliberately does not search arbitrary
// descendants, which could mistake a function's first call argument for its
// result or a table name for an expression.
func lowerNativeScalarWrapper(c native.ITabularExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c == nil || len(c.AllPIPE()) != 0 || len(c.AllTabularOperator()) != 0 || c.ImplicitInputOperators() != nil || c.TabularSource() == nil {
		return node{}, false
	}
	s := c.TabularSource()
	if s.TableName() != nil {
		name := s.TableName().GetText()
		sp, _ := nativeSpan(s.TableName(), byteAt)
		if s.TableName().Identifier() == nil || s.TableName().DatabaseTableName() != nil {
			return node{}, false
		}
		id := s.TableName().Identifier()
		switch {
		case id.INT_NUMBER() != nil:
			return value(&plan.Lit{Span: sp, Kind: plan.Int, Text: name}), true
		case id.TRUE() != nil, id.FALSE() != nil:
			return value(&plan.Lit{Span: sp, Kind: plan.Bool, Text: strings.ToLower(name)}), true
		case id.IDENTIFIER() != nil:
			if v, ok := locals[name]; ok {
				return v, true
			}
			return value(&plan.Field{Span: sp, Name: name}), true
		default:
			return node{}, false
		}
	}
	if s.FunctionCall() != nil {
		return lowerNativeCall(s.FunctionCall(), r, byteAt, locals)
	}
	if s.TabularExpression() != nil && s.LPAREN() != nil && s.RPAREN() != nil {
		return lowerNativeScalarWrapper(s.TabularExpression(), r, byteAt, locals)
	}
	return node{}, false
}

func nativeSpan(ctx antlr.ParserRuleContext, byteAt func(int) (int, bool)) (plan.Span, bool) {
	if ctx == nil || ctx.GetStart() == nil || ctx.GetStop() == nil {
		return plan.Span{}, false
	}
	a, ok1 := byteAt(ctx.GetStart().GetStart())
	b, ok2 := byteAt(ctx.GetStop().GetStop() + 1)
	return plan.Span{Start: a, End: b}, ok1 && ok2 && a <= b
}

func nativeLiteral(expr native.IExpressionContext) (plan.Expr, bool) {
	if expr == nil || expr.OrExpression() == nil {
		return nil, false
	}
	ors := expr.OrExpression().AllAndExpression()
	if len(ors) != 1 {
		return nil, false
	}
	ands := ors[0].AllNotExpression()
	if len(ands) != 1 || ands[0].NOT() != nil || ands[0].ComparisonExpression() == nil {
		return nil, false
	}
	cmps := ands[0].ComparisonExpression().AllAdditiveExpression()
	if len(cmps) != 1 {
		return nil, false
	}
	adds := cmps[0].AllMultiplicativeExpression()
	if len(adds) != 1 {
		return nil, false
	}
	muls := adds[0].AllUnaryExpression()
	if len(muls) != 1 {
		return nil, false
	}
	if expr.GetStart() == nil || expr.GetStop() == nil || muls[0].GetStart() == nil || muls[0].GetStop() == nil ||
		expr.GetStart().GetTokenIndex() != muls[0].GetStart().GetTokenIndex() || expr.GetStop().GetTokenIndex() != muls[0].GetStop().GetTokenIndex() {
		return nil, false
	}
	return nativeLiteralUnary(muls[0])
}

func nativeLiteralUnary(c native.IUnaryExpressionContext) (plan.Expr, bool) {
	if c == nil {
		return nil, false
	}
	if c.UnaryExpression() != nil {
		lit, ok := nativeLiteralUnary(c.UnaryExpression())
		if !ok {
			return nil, false
		}
		if c.MINUS() != nil {
			lit = &plan.Neg{X: lit}
		}
		return lit, true
	}
	if c.PostfixExpression() == nil || c.PostfixExpression().PrimaryExpression() == nil || c.PostfixExpression().PrimaryExpression().Literal() == nil {
		return nil, false
	}
	return nativeLiteralFromContext(c.PostfixExpression().PrimaryExpression().Literal())
}

func nativeExpression(expr native.IExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if expr == nil || expr.OrExpression() == nil || r.ctx.Err() != nil {
		return node{}, false
	}
	return lowerNativeOr(expr.OrExpression(), r, byteAt, locals)
}

func lowerNativeOr(c native.IOrExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	parts := c.AllAndExpression()
	if len(parts) == 0 {
		return node{}, false
	}
	if len(parts) == 1 {
		return lowerNativeAnd(parts[0], r, byteAt, locals)
	}
	items := make([]plan.Truth, 0, len(parts))
	for _, p := range parts {
		n, ok := lowerNativeAnd(p, r, byteAt, locals)
		if !ok {
			return node{}, false
		}
		items = append(items, n.truth())
	}
	t := plan.TOr(items...)
	return node{t: &t}, true
}

func lowerNativeAnd(c native.IAndExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	parts := c.AllNotExpression()
	if len(parts) == 0 {
		return node{}, false
	}
	if len(parts) == 1 {
		return lowerNativeNot(parts[0], r, byteAt, locals)
	}
	items := make([]plan.Truth, 0, len(parts))
	for _, p := range parts {
		n, ok := lowerNativeNot(p, r, byteAt, locals)
		if !ok {
			return node{}, false
		}
		items = append(items, n.truth())
	}
	t := plan.TAnd(items...)
	return node{t: &t}, true
}

func lowerNativeNot(c native.INotExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c.NotExpression() != nil {
		n, ok := lowerNativeNot(c.NotExpression(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
		t := plan.TNot(n.truth())
		return node{t: &t}, true
	}
	if c.ComparisonExpression() == nil {
		return node{}, false
	}
	n, ok := lowerNativeComparison(c.ComparisonExpression(), r, byteAt, locals)
	if !ok {
		return node{}, false
	}
	if c.NOT() != nil {
		t := plan.TNot(n.truth())
		return node{t: &t}, true
	}
	return n, true
}

func lowerNativeComparison(c native.IComparisonExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	parts := c.AllAdditiveExpression()
	// Membership is a separate complete grammar alternative. Do not silently
	// lower its left operand as though the list did not exist.
	if c.IN() != nil || c.NOT_IN() != nil || c.IN_CS() != nil || c.NOT_IN_CS() != nil {
		if len(parts) != 1 || c.ExpressionList() == nil || c.TableName() != nil {
			return node{}, false
		}
		left, ok := lowerNativeAdditive(parts[0], r, byteAt, locals)
		if !ok || left.t != nil || left.v == nil {
			return node{}, false
		}
		items := c.ExpressionList().AllExpression()
		if len(items) == 0 {
			return node{}, false
		}
		list := make([]plan.Expr, 0, len(items))
		for _, item := range items {
			value, valid := nativeExpression(item, r, byteAt, locals)
			if !valid || value.t != nil || value.v == nil {
				return node{}, false
			}
			list = append(list, value.v)
		}
		span, _ := nativeSpan(c, byteAt)
		truth := plan.Strict(&plan.In{Span: span, X: left.v, Items: list, CI: c.IN_CS() != nil || c.NOT_IN_CS() != nil})
		if c.NOT_IN() != nil || c.NOT_IN_CS() != nil {
			truth = plan.TNot(truth)
		}
		return node{t: &truth}, true
	}
	if len(parts) != 2 {
		if len(parts) == 1 {
			return lowerNativeAdditive(parts[0], r, byteAt, locals)
		}
		return node{}, false
	}
	l, ok := lowerNativeAdditive(parts[0], r, byteAt, locals)
	if !ok {
		return node{}, false
	}
	right, ok := lowerNativeAdditive(parts[1], r, byteAt, locals)
	if !ok {
		return node{}, false
	}
	span, _ := nativeSpan(c, byteAt)
	op := ""
	if c.ComparisonOperator() != nil {
		op = c.ComparisonOperator().GetText()
	}
	lower := strings.ToLower(op)
	if lower == "==" || lower == "=" || lower == "!=" {
		truth := equality(span, l, right, false)
		if lower == "!=" {
			truth = plan.TNot(truth)
		}
		return node{t: &truth}, true
	}
	if l.t != nil || right.t != nil {
		return node{}, false
	}
	var cmp *plan.Cmp
	switch lower {
	case ">":
		cmp = compare(span, plan.Gt, l.v, right.v, false)
	case ">=":
		cmp = compare(span, plan.Ge, l.v, right.v, false)
	case "<":
		cmp = compare(span, plan.Lt, l.v, right.v, false)
	case "<=":
		cmp = compare(span, plan.Le, l.v, right.v, false)
	default:
		return node{}, false
	}
	truth := plan.Strict(cmp)
	return node{t: &truth}, true
}

func lowerNativeAdditive(c native.IAdditiveExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	parts := c.AllMultiplicativeExpression()
	if len(parts) == 0 {
		return node{}, false
	}
	n, ok := lowerNativeMultiplicative(parts[0], r, byteAt, locals)
	if !ok {
		return node{}, false
	}
	if len(parts) == 1 {
		return n, true
	}
	if n.t != nil {
		return node{}, false
	}
	for i := 1; i < len(parts); i++ {
		rhs, good := lowerNativeMultiplicative(parts[i], r, byteAt, locals)
		if !good || rhs.t != nil {
			return node{}, false
		}
		op := "+"
		terms := c.GetChildren()
		seen := 0
		for _, x := range terms {
			if _, yes := x.(native.IMultiplicativeExpressionContext); yes {
				seen++
				if seen == i+1 {
					break
				}
			}
			if tok, yes := x.(antlr.TerminalNode); yes && (tok.GetText() == "+" || tok.GetText() == "-") {
				op = tok.GetText()
			}
		}
		sp, _ := nativeSpan(c, byteAt)
		if nativeIntegerZero(rhs.v) && nativeIntegerExpression(n.v, r.nativeDefinition) {
			if op == "+" || op == "-" {
				continue
			}
		}
		if op == "+" && nativeIntegerZero(n.v) && nativeIntegerExpression(rhs.v, r.nativeDefinition) {
			n = rhs
			continue
		}
		n.v = &plan.Arith{Span: sp, Op: op, L: n.v, R: rhs.v}
	}
	return n, true
}

func nativeIntegerZero(e plan.Expr) bool {
	l, ok := e.(*plan.Lit)
	return ok && l.Kind == plan.Int && strings.TrimLeft(l.Text, "0") == ""
}

func nativeIntegerExpression(e plan.Expr, fn *nativeFunction) bool {
	switch x := e.(type) {
	case *plan.Lit:
		return x.Kind == plan.Int
	case *plan.Field:
		if fn == nil {
			return false
		}
		for _, p := range fn.params {
			if p.Name == x.Name {
				t := strings.ToLower(p.Type)
				return t == "int" || t == "long"
			}
		}
		return false
	case *plan.Arith:
		return nativeIntegerExpression(x.L, fn) && nativeIntegerExpression(x.R, fn)
	default:
		return false
	}
}

func lowerNativeMultiplicative(c native.IMultiplicativeExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	parts := c.AllUnaryExpression()
	if len(parts) == 0 {
		return node{}, false
	}
	n, ok := lowerNativeUnary(parts[0], r, byteAt, locals)
	if !ok {
		return node{}, false
	}
	if len(parts) == 1 {
		return n, true
	}
	if n.t != nil {
		return node{}, false
	}
	for i := 1; i < len(parts); i++ {
		rhs, good := lowerNativeUnary(parts[i], r, byteAt, locals)
		if !good || n.t != nil || rhs.t != nil {
			return node{}, false
		}
		op := "*"
		seen := 0
		for _, ch := range c.GetChildren() {
			if _, yes := ch.(native.IUnaryExpressionContext); yes {
				seen++
				if seen == i+1 {
					break
				}
			}
			if tok, yes := ch.(antlr.TerminalNode); yes && (tok.GetText() == "*" || tok.GetText() == "/" || tok.GetText() == "%") {
				op = tok.GetText()
			}
		}
		sp, _ := nativeSpan(c, byteAt)
		n.v = &plan.Arith{Span: sp, Op: op, L: n.v, R: rhs.v}
	}
	return n, true
}

func lowerNativeUnary(c native.IUnaryExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c.UnaryExpression() != nil {
		n, ok := lowerNativeUnary(c.UnaryExpression(), r, byteAt, locals)
		if !ok || n.t != nil {
			return node{}, false
		}
		if c.MINUS() != nil {
			sp, _ := nativeSpan(c, byteAt)
			n.v = &plan.Neg{Span: sp, X: n.v}
		}
		return n, true
	}
	if c.PostfixExpression() == nil {
		return node{}, false
	}
	p := c.PostfixExpression()
	if p.PrimaryExpression() == nil {
		return node{}, false
	}
	x := p.PrimaryExpression()
	sp, _ := nativeSpan(x, byteAt)
	var n node
	if x.Identifier() != nil {
		name := x.Identifier().GetText()
		if v, ok := locals[name]; ok {
			n = nativeRespanNode(v, sp)
		} else {
			n = value(&plan.Field{Span: sp, Name: name})
		}
	} else if x.Literal() != nil {
		v, ok := nativeLiteralFromContext(x.Literal())
		if !ok {
			return node{}, false
		}
		n = value(v)
	} else if x.Expression() != nil {
		var ok bool
		n, ok = nativeExpression(x.Expression(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
	} else if x.FunctionCall() != nil {
		var ok bool
		n, ok = lowerNativeCall(x.FunctionCall(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
	} else if x.IffExpression() != nil {
		var ok bool
		n, ok = lowerNativeIff(x.IffExpression(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
	} else if x.CaseExpression() != nil {
		var ok bool
		n, ok = lowerNativeCase(x.CaseExpression(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
	} else {
		return node{}, false
	}
	for _, postfix := range p.AllPostfixOperator() {
		postfixSpan, ok := nativeSpan(postfix, byteAt)
		if !ok || n.t != nil || n.v == nil || postfix.QUESTIONDOT() != nil || postfix.QUOTED_IDENTIFIER() != nil {
			return node{}, false
		}
		if postfix.LBRACKET() != nil && postfix.Expression() != nil {
			key, ok := nativeExpression(postfix.Expression(), r, byteAt, locals)
			if !ok || key.t != nil || key.v == nil {
				return node{}, false
			}
			n = value(&plan.Index{Span: postfixSpan, X: n.v, Key: key.v})
			continue
		}
		if postfix.DOT() != nil && postfix.PropertyMemberName() != nil {
			member := postfix.PropertyMemberName()
			if member.Identifier() == nil {
				return node{}, false
			}
			n = value(&plan.Index{Span: postfixSpan, X: n.v, Key: plan.Str(member.Identifier().GetText())})
			continue
		}
		return node{}, false
	}
	return n, true
}

func nativeRespanNode(n node, span plan.Span) node {
	if n.v != nil {
		n.v = nativeRespanExpr(n.v, span)
	}
	if n.t != nil {
		n.t = &plan.Truth{T: nativeRespanExpr(n.t.T, span), F: nativeRespanExpr(n.t.F, span)}
	}
	return n
}

func nativeRespanExpr(e plan.Expr, span plan.Span) plan.Expr {
	switch x := e.(type) {
	case *plan.Field:
		c := *x
		c.Span = span
		return &c
	case *plan.AnyField:
		c := *x
		c.Span = span
		return &c
	case *plan.EventTime:
		c := *x
		c.Span = span
		return &c
	case *plan.Lit:
		c := *x
		c.Span = span
		return &c
	case *plan.And:
		c := *x
		c.Span = span
		return &c
	case *plan.Or:
		c := *x
		c.Span = span
		return &c
	case *plan.Not:
		c := *x
		c.Span = span
		return &c
	case *plan.Cmp:
		c := *x
		c.Span = span
		return &c
	case *plan.Match:
		c := *x
		c.Span = span
		return &c
	case *plan.In:
		c := *x
		c.Span = span
		return &c
	case *plan.IsNull:
		c := *x
		c.Span = span
		return &c
	case *plan.IsEmpty:
		c := *x
		c.Span = span
		return &c
	case *plan.Arith:
		c := *x
		c.Span = span
		return &c
	case *plan.Neg:
		c := *x
		c.Span = span
		return &c
	case *plan.Call:
		c := *x
		c.Span = span
		return &c
	case *plan.Index:
		c := *x
		c.Span = span
		return &c
	case *plan.Star:
		c := *x
		c.Span = span
		return &c
	case *plan.Scalar:
		c := *x
		c.Span = span
		return &c
	case *plan.OpaqueExpr:
		c := *x
		c.Span = span
		return &c
	case *plan.InQuery:
		c := *x
		c.Span = span
		return &c
	default:
		return e
	}
}

func lowerNativeIff(c native.IIffExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c == nil || len(c.AllExpression()) != 3 {
		return node{}, false
	}
	args := make([]node, 3)
	for i, expr := range c.AllExpression() {
		n, ok := nativeExpression(expr, r, byteAt, locals)
		if !ok {
			return node{}, false
		}
		args[i] = n
	}
	span, ok := nativeSpan(c, byteAt)
	if !ok {
		return node{}, false
	}
	name := "iff"
	if c.IIF() != nil {
		name = "iif"
	}
	return (&parser{r: r}).callNodes(span, name, args), true
}

func lowerNativeCase(c native.ICaseExpressionContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c == nil || len(c.AllCaseBranch()) == 0 {
		return node{}, false
	}
	args := make([]node, 0, len(c.AllCaseBranch())*2+1)
	for _, branch := range c.AllCaseBranch() {
		if branch.Expression(0) == nil || branch.Expression(1) == nil {
			return node{}, false
		}
		for i := 0; i < 2; i++ {
			n, ok := nativeExpression(branch.Expression(i), r, byteAt, locals)
			if !ok {
				return node{}, false
			}
			args = append(args, n)
		}
	}
	if c.Expression() != nil {
		n, ok := nativeExpression(c.Expression(), r, byteAt, locals)
		if !ok {
			return node{}, false
		}
		args = append(args, n)
	}
	span, ok := nativeSpan(c, byteAt)
	if !ok {
		return node{}, false
	}
	return (&parser{r: r}).callNodes(span, "case", args), true
}

func lowerNativeCall(c native.IFunctionCallContext, r *reader, byteAt func(int) (int, bool), locals map[string]node) (node, bool) {
	if c == nil || c.QUOTED_IDENTIFIER() != nil || c.TYPE_DYNAMIC() != nil || c.DynamicCallContent() != nil {
		return node{}, false
	}
	name := ""
	if c.Identifier() != nil {
		name = c.Identifier().GetText()
	} else if c.BuiltinFunction() != nil {
		name = c.BuiltinFunction().GetText()
	}
	if name == "" {
		return node{}, false
	}
	var args []node
	if c.ArgumentList() != nil {
		args = make([]node, 0, len(c.ArgumentList().AllArgument()))
		for _, a := range c.ArgumentList().AllArgument() {
			if a.ASSIGN() != nil || a.STAR() != nil || a.Expression() == nil {
				return node{}, false
			}
			n, ok := nativeExpression(a.Expression(), r, byteAt, locals)
			if !ok {
				return node{}, false
			}
			args = append(args, n)
		}
	}
	span, ok := nativeSpan(c, byteAt)
	if !ok {
		return node{}, false
	}
	if helper := r.nativeLocalFuncs[name]; helper != nil {
		var lowered nativeLowered
		var err error
		if r.nativeTxn != nil {
			lowered, err = r.instantiateNativeFunction(helper, args, span, 0)
		} else {
			return r.expandNativeFunction(span, helper, args), true
		}
		if err != nil {
			return node{}, false
		}
		if r.nativeDefinition != nil && r.nativeDefinition != helper {
			if err := r.nativeTxn.stageDependency(r.nativeDefinition, helper, r.nativeBudget); err != nil {
				r.nativeFault, r.nativeFaultSpan = errNativeResource, span
				return node{}, false
			}
		}
		return lowered.node, true
	}
	p := &parser{r: r}
	return p.callNodes(span, name, args), true
}

func nativeLiteralFromContext(l native.ILiteralContext) (plan.Expr, bool) {
	text := l.GetText()
	switch {
	case l.STRING_LITERAL() != nil || l.VERBATIM_STRING() != nil || l.MULTILINE_STRING() != nil:
		v, ok := decodeNativeString(text)
		if !ok {
			return nil, false
		}
		return plan.Str(v), true
	case l.INT_NUMBER() != nil || l.LONG_NUMBER() != nil || l.HEX_NUMBER() != nil:
		return &plan.Lit{Kind: plan.Int, Text: text}, true
	case l.REAL_NUMBER() != nil || l.DECIMAL_NUMBER() != nil:
		return &plan.Lit{Kind: plan.Float, Text: text}, true
	case l.NULL() != nil:
		return &plan.Lit{Kind: plan.Null}, true
	case l.BooleanLiteral() != nil:
		return &plan.Lit{Kind: plan.Bool, Text: strings.ToLower(text)}, true
	}
	return nil, false
}

func decodeNativeString(raw string) (string, bool) {
	verbatim := strings.HasPrefix(raw, "@")
	if verbatim {
		raw = raw[1:]
	}
	if len(raw) < 2 || raw[0] != '\'' && raw[0] != '"' || raw[len(raw)-1] != raw[0] {
		return "", false
	}
	quote := raw[0]
	text := raw[1 : len(raw)-1]
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == quote {
			if verbatim && i+1 < len(text) && text[i+1] == quote {
				b.WriteByte(quote)
				i++
				continue
			}
			return "", false
		}
		if text[i] == '\\' && !verbatim && i+1 < len(text) && text[i+1] != '\n' {
			i += unescape(&b, text[i+1:])
			continue
		}
		b.WriteByte(text[i])
	}
	return b.String(), true
}

func (r *reader) expandNativeFunction(span plan.Span, fn *nativeFunction, args []node) node {
	r.nativeLowerFailureRule, r.nativeLowerFailureSpan, r.nativeLowerFailureDetail = 0, plan.Span{}, ""
	if fn == nil || fn.syntaxBody == nil {
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: r.q.Text[span.Start:span.End], Reason: plan.NotMapped, What: "fn:local"})
	}
	if fn.invalidDefault {
		r.nativeFault, r.nativeFaultSpan = errNativeStrictRefusal, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: r.q.Text[span.Start:span.End], Reason: plan.Unreadable, What: "native-function"})
	}
	if fn.unsupported {
		r.nativeFault, r.nativeFaultSpan = errNativeStrictRefusal, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: r.q.Text[span.Start:span.End], Reason: plan.Unreadable, What: "native-function"})
	}
	if r.nativeTxn != nil {
		out, err := r.instantiateNativeFunction(fn, args, span, 0)
		if err != nil {
			return r.nativeExpansionFailure(span, err)
		}
		if r.nativeTxn.noteErr != nil {
			return r.nativeExpansionFailure(span, r.nativeTxn.noteErr)
		}
		if r.nativeFault != nil {
			return r.nativeExpansionFailure(span, r.nativeFault)
		}
		return out.node
	}
	tx, restore, err := r.beginNativeExpansion()
	if err != nil {
		return r.nativeExpansionFailure(span, err)
	}
	defer restore()
	out, err := r.instantiateNativeFunction(fn, args, span, 0)
	if err == nil && tx.noteErr != nil {
		err = tx.noteErr
	}
	if err == nil && r.nativeFault != nil {
		err = r.nativeFault
	}
	if err == nil {
		err = r.nativeBudget.addClosedNode(out.node)
	}
	if err == nil && r.nativeHooks != nil && r.nativeHooks.afterClosedAdmission != nil {
		r.nativeHooks.afterClosedAdmission()
	}
	if err == nil {
		candidate := r.nativeExpansionCount + 1
		var afterExpansion func(int, []plan.Note) error
		if r.nativeHooks != nil {
			afterExpansion = r.nativeHooks.afterExpansion
		}
		var commit *nativeExpansionCommit
		commit, err = tx.prepare(fn, r.nativeBudget, candidate, afterExpansion)
		if err == nil {
			restore()
			commit.apply(r)
			return out.node
		}
	}
	return r.nativeExpansionFailure(span, err)
}

func (r *reader) nativeExpansionFailure(span plan.Span, err error) node {
	if err == nil {
		err = errNativeUnsupported
	}
	if r.nativeHooks != nil && r.nativeHooks.afterFailure != nil {
		r.nativeHooks.afterFailure(span, err, r.nativeBudget.used, r.nativeBudget.rejected, r.nativeBudget.failurePhase, r.nativeLowerFailureRule, r.nativeLowerFailureSpan, r.nativeLowerFailureDetail)
	}
	text := r.q.Text[span.Start:span.End]
	switch {
	case errors.Is(err, errNativeResource):
		r.nativeFault, r.nativeFaultSpan = errNativeResource, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.Resource, What: "native-expansion"})
	case errors.Is(err, errNativeLocalArity):
		r.nativeFault, r.nativeFaultSpan = errNativeLocalArity, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.Unreadable, What: "native-function"})
	case errors.Is(err, errNativeInvalidSource):
		r.nativeFault, r.nativeFaultSpan = errNativeInvalidSource, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.Unreadable, What: "native-function"})
	case errors.Is(err, errNativeUnsupported):
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.NotMapped, What: "fn:local"})
	case errors.Is(err, errNativeStrictRefusal):
		r.nativeFault, r.nativeFaultSpan = err, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.Unreadable, What: "native-function"})
	default:
		r.nativeFault, r.nativeFaultSpan = err, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: text, Reason: plan.Unreadable, What: "reader-failure"})
	}
}
