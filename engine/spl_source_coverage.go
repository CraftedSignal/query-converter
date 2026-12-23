package converter

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/antlr4-go/antlr/v4"
	spl "github.com/craftedsignal/spl-parser"
)

// SEARCH completeness is a coverage proof over the original native source and
// typed operands, not a second extractor. An omitted modifier has no owned atom
// in the trie, while quoted payload containing its spelling stays one value.
// The whole authored Boolean formula must also match the predicate we lower.
type splSearchCoverageContextKey struct{}
type splSearchCoverageBudget struct {
	ctx                  context.Context
	nodes, tokens, bytes int
}

func withSPLSearchCoverage(ctx context.Context) context.Context {
	if _, ok := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget); ok {
		return ctx
	}
	budget := &splSearchCoverageBudget{ctx: ctx, nodes: limits.SemanticProofNodes, tokens: limits.SemanticProofNodes, bytes: limits.MaxSourceBytes}
	return context.WithValue(ctx, splSearchCoverageContextKey{}, budget)
}
func newSPLSearchCoverage(ctx context.Context) *splSearchCoverageWork {
	ctx = withSPLSearchCoverage(ctx)
	return &splSearchCoverageWork{ctx: ctx, budget: ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget), trie: &splSearchCoverageTrie{next: map[string]*splSearchCoverageTrie{}}}
}

const splSearchCoverageMissing = "SPL SEARCH contains an atom or Boolean scope without complete typed source coverage; time bounds and other unrepresented source policies require explicit lowering."
const splSearchCoverageLeadingComment = "SPL SEARCH leading comment requires a verified source execution policy."

func splSearchCoverageFailure() error { return errors.New(splSearchCoverageMissing) }
func isSPLSearchCoverageUnsupported(reason string) bool {
	return reason == splSearchCoverageMissing || reason == splSearchCoverageLeadingComment
}
func splSearchCoverageResource() error {
	return &conversionResourceError{"SPL SEARCH source-coverage proof exceeded its bounded work budget."}
}
func applySPLSearchCoverageFailure(p *parsedSource, err error) {
	var resource *conversionResourceError
	if errors.As(err, &resource) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		p.complete = false
		p.resource = true
	} else {
		p.unsupported = err.Error()
	}
}
func searchConditionOwned(c *spl.Condition, stage spl.DataflowStage) error {
	if c == nil || c.Context != spl.PredicateSearch || c.StageID != stage.ID || c.PipeStage != stage.PipeStage || len(stage.Inputs) != 1 || stage.Inputs[0].QueryPath != "" || c.InputScopeID != stage.Inputs[0].ScopeID || c.LHS == nil || c.LHS.Kind != spl.OperandField || c.LHS.Value != c.Field || c.RHS == nil || c.ValueReference != "" {
		return splSearchCoverageFailure()
	}
	return nil
}
func (w *splSearchCoverageWork) authored(stage spl.DataflowStage) (*splSearchCoverageExpr, error) {
	if err := w.contextErr(); err != nil {
		return nil, err
	}
	if stage.Command != "search" || stage.ID == "" || len(stage.Inputs) != 1 || stage.Inputs[0].QueryPath != "" || stage.Pipeline != 0 {
		return nil, splSearchCoverageFailure()
	}
	// Leading comments have no verified generating-command execution profile.
	// Comments after the command/predicate are proved lexical whitespace below.
	if strings.HasPrefix(strings.TrimSpace(stage.Source), "```") {
		return nil, errors.New(splSearchCoverageLeadingComment)
	}
	tokens, err := w.lex(stage.Source)
	if err != nil {
		return nil, err
	}
	if len(tokens) > 0 && tokens[0].kind == "SEARCH" {
		tokens = tokens[1:]
	}
	p := splSearchCoverageParser{work: w, tokens: tokens}
	authored, err := p.and(0)
	if err != nil {
		return nil, err
	}
	if p.at != len(tokens) {
		return nil, splSearchCoverageFailure()
	}
	return authored, nil
}
func (w *splSearchCoverageWork) compare(authored, extracted *splSearchCoverageExpr) error {
	a, err := w.normal(authored, false, 0)
	if err != nil {
		return err
	}
	b, err := w.normal(extracted, false, 0)
	if err != nil {
		return err
	}
	if err := w.contextErr(); err != nil {
		return err
	}
	if a.key != b.key {
		return splSearchCoverageFailure()
	}
	return nil
}
func (w *splSearchCoverageWork) searchStage(stage spl.DataflowStage, expression *spl.SemanticExpression) error {
	extracted, err := w.tree(expression, stage, map[*spl.SemanticExpression]bool{}, 0)
	if err != nil {
		return err
	}
	authored, err := w.authored(stage)
	if err != nil {
		return err
	}
	return w.compare(authored, extracted)
}

// Branch envelopes can make the original query-level Boolean tree unavailable.
// Its original owned atoms still prove the lexical inventory. Compare that full
// original authored formula against the exact stage predicate actually lowered;
// the reparsed stage alone never supplies evidence that source atoms were kept.
func (w *splSearchCoverageWork) branchSearchStage(stage spl.DataflowStage, conditions []spl.Condition, exact *spl.SemanticQuery) error {
	var original []*splSearchCoverageExpr
	for i := range conditions {
		if err := w.spend(); err != nil {
			return err
		}
		c := &conditions[i]
		if c.StageID != stage.ID {
			continue
		}
		if err := searchConditionOwned(c, stage); err != nil {
			return err
		}
		atom, err := w.condition(*c)
		if err != nil {
			return err
		}
		original = append(original, atom)
	}
	authored, err := w.authored(stage)
	if err != nil {
		return err
	}
	// Every original inventory atom must occur in the owned raw source, too.
	used := map[string]bool{}
	if err := w.collectAtoms(authored, used, 0); err != nil {
		return err
	}
	for _, atom := range original {
		if err := w.requireAtoms(atom, used, 0); err != nil {
			return err
		}
	}
	if exact == nil || exact.ExpressionIncomplete || len(exact.Errors) != 0 || exact.Dataflow == nil || !exact.Dataflow.Complete || len(exact.Dataflow.Stages) != 1 {
		return splSearchCoverageFailure()
	}
	owned := exact.Dataflow.Stages[0]
	if owned.Command != "search" || strings.TrimSpace(owned.Source) != strings.TrimSpace(stage.Source) {
		return splSearchCoverageFailure()
	}
	extracted, err := w.tree(exact.Expression, owned, map[*spl.SemanticExpression]bool{}, 0)
	if err != nil {
		return err
	}
	return w.compare(authored, extracted)
}
func (w *splSearchCoverageWork) collectAtoms(n *splSearchCoverageExpr, used map[string]bool, depth int) error {
	if err := w.spend(); err != nil {
		return err
	}
	if depth > 128 {
		return splSearchCoverageResource()
	}
	if n.op == "atom" {
		used[n.atom] = true
		return nil
	}
	for _, child := range n.children {
		if err := w.collectAtoms(child, used, depth+1); err != nil {
			return err
		}
	}
	return nil
}
func (w *splSearchCoverageWork) requireAtoms(n *splSearchCoverageExpr, used map[string]bool, depth int) error {
	if err := w.spend(); err != nil {
		return err
	}
	if depth > 128 {
		return splSearchCoverageResource()
	}
	if n.op == "atom" {
		if !used[n.atom] {
			return splSearchCoverageFailure()
		}
		return nil
	}
	for _, child := range n.children {
		if err := w.requireAtoms(child, used, depth+1); err != nil {
			return err
		}
	}
	return nil
}

type splSearchCoverageToken struct{ kind, text string }

func (t splSearchCoverageToken) key() string { return t.kind + ":" + strconv.Quote(t.text) }

type splSearchCoverageTrie struct {
	next map[string]*splSearchCoverageTrie
	atom string
}
type splSearchCoverageExpr struct {
	op, atom string
	children []*splSearchCoverageExpr
}
type splSearchCoverageWork struct {
	ctx    context.Context
	budget *splSearchCoverageBudget
	trie   *splSearchCoverageTrie
}

// Work may receive a shorter child context while sharing an installed parent
// allowance. Respect both without changing the captured context or counters.
func (w *splSearchCoverageWork) contextErr() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	return w.budget.ctx.Err()
}

func (w *splSearchCoverageWork) spend() error {
	if err := w.contextErr(); err != nil {
		return err
	}
	w.budget.nodes--
	if w.budget.nodes < 0 {
		return splSearchCoverageResource()
	}
	return nil
}
func (w *splSearchCoverageWork) chargeBytes(n int) error {
	if n < 0 || n > w.budget.bytes {
		return splSearchCoverageResource()
	}
	w.budget.bytes -= n
	return nil
}
func (w *splSearchCoverageWork) lex(source string) ([]splSearchCoverageToken, error) {
	return w.lexMode(source, true)
}

// Consumers of EVAL/source identity need original keyword spelling. SEARCH's
// Boolean token canonicalization remains local to its existing lex path.
func (w *splSearchCoverageWork) lexExact(source string) ([]splSearchCoverageToken, error) {
	return w.lexMode(source, false)
}
func (w *splSearchCoverageWork) lexMode(source string, canonicalKeywords bool) ([]splSearchCoverageToken, error) {
	if err := w.contextErr(); err != nil {
		return nil, err
	}
	if err := w.chargeBytes(len(source)); err != nil {
		return nil, err
	}
	source, err := w.commentView(source)
	if err != nil {
		return nil, err
	}
	l := spl.NewSPLLexer(antlr.NewInputStream(source))
	failure := &splSearchCoverageLexerError{DefaultErrorListener: antlr.NewDefaultErrorListener()}
	l.RemoveErrorListeners()
	l.AddErrorListener(failure)
	var out []splSearchCoverageToken
	names := l.GetSymbolicNames()
	// Proved comments have already become spaces; public lexer rules must not
	// skip anything else. Account for every coverage-view rune. Quoted text
	// remains byte-identical inside its token span.
	runes, consumed := []rune(source), 0
	for t := l.NextToken(); t.GetTokenType() != antlr.TokenEOF; t = l.NextToken() {
		if err := w.contextErr(); err != nil {
			return nil, err
		}
		start, end := t.GetStart(), t.GetStop()+1
		if start < consumed || end <= start || end > len(runes) || strings.TrimSpace(string(runes[consumed:start])) != "" {
			return nil, splSearchCoverageFailure()
		}
		raw := string(runes[start:end])
		consumed = end
		if t.GetChannel() != antlr.TokenDefaultChannel {
			if strings.TrimSpace(raw) != "" {
				return nil, splSearchCoverageFailure()
			}
			continue
		}
		w.budget.tokens--
		if w.budget.tokens < 0 {
			return nil, splSearchCoverageResource()
		}
		kind := ""
		if t.GetTokenType() >= 0 && t.GetTokenType() < len(names) {
			kind = names[t.GetTokenType()]
		}
		text := t.GetText()
		if text != raw {
			return nil, splSearchCoverageFailure()
		}
		if canonicalKeywords {
			switch kind {
			case "SEARCH", "AND", "OR", "NOT", "IN":
				text = strings.ToUpper(text)
			}
		}
		out = append(out, splSearchCoverageToken{kind, text})
	}
	if failure.failed || strings.TrimSpace(string(runes[consumed:])) != "" {
		return nil, splSearchCoverageFailure()
	}
	return out, nil
}

// Splunk replaces an entire triple-backtick comment with a space, including at
// adjacent token boundaries. Comments cannot start within quoted strings, and
// backslashes, quotes, and one/two backticks inside a comment are plain content.
// This only produces a lexical coverage view: it never replaces native semantic
// extraction or makes an incomplete native tree complete.
// https://help.splunk.com/en/splunk-cloud-platform/search/search-manual/10.5.2605/using-the-search-app/add-comments-to-searches
func (w *splSearchCoverageWork) commentView(source string) (string, error) {
	if !utf8.ValidString(source) {
		return "", splSearchCoverageFailure()
	}
	var out strings.Builder
	var quote byte
	segment := 0
	for i := 0; i < len(source); {
		if err := w.contextErr(); err != nil {
			return "", err
		}
		c := source[i]
		if quote != 0 {
			if c == '\\' {
				if i+1 == len(source) {
					return "", splSearchCoverageFailure()
				}
				_, n := utf8.DecodeRuneInString(source[i+1:])
				i += 1 + n
				continue
			}
			if c == quote {
				quote = 0
			}
			i++
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			i++
		case '`':
			if !strings.HasPrefix(source[i:], "```") {
				// An outside macro/backtick expression needs its own typed
				// expansion proof; it is never comment or whitespace.
				return "", splSearchCoverageFailure()
			}
			if err := w.spend(); err != nil {
				return "", err
			}
			end := i + 3
			for end < len(source) && !strings.HasPrefix(source[end:], "```") {
				if err := w.contextErr(); err != nil {
					return "", err
				}
				end++
			}
			if end == len(source) {
				return "", splSearchCoverageFailure()
			}
			out.WriteString(source[segment:i])
			out.WriteByte(' ')
			i = end + 3
			segment = i
		default:
			i++
		}
	}
	if quote != 0 {
		return "", splSearchCoverageFailure()
	}
	if segment == 0 {
		return source, nil
	}
	out.WriteString(source[segment:])
	return out.String(), nil
}
func (w *splSearchCoverageWork) tokenKey(ts []splSearchCoverageToken) (string, error) {
	var b strings.Builder
	for _, t := range ts {
		if err := w.spend(); err != nil {
			return "", err
		}
		key := t.key()
		length := strconv.Itoa(len(key))
		if err := w.chargeBytes(len(length) + 1 + len(key)); err != nil {
			return "", err
		}
		b.WriteString(length)
		b.WriteByte(':')
		b.WriteString(key)
	}
	return b.String(), nil
}
func (w *splSearchCoverageWork) atom(tokens []splSearchCoverageToken) (*splSearchCoverageExpr, error) {
	if err := w.spend(); err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, splSearchCoverageFailure()
	}
	key, err := w.tokenKey(tokens)
	if err != nil {
		return nil, err
	}
	n := w.trie
	for _, t := range tokens {
		k := t.key()
		if n.next[k] == nil {
			if err := w.spend(); err != nil {
				return nil, err
			}
			n.next[k] = &splSearchCoverageTrie{next: map[string]*splSearchCoverageTrie{}}
		}
		n = n.next[k]
	}
	n.atom = key
	return &splSearchCoverageExpr{op: "atom", atom: key}, nil
}
func (w *splSearchCoverageWork) value(o *spl.Operand) ([]splSearchCoverageToken, error) {
	if o == nil || (o.Kind != spl.OperandBare && o.Kind != spl.OperandString && o.Kind != spl.OperandNumber) || o.Source == "" {
		return nil, splSearchCoverageFailure()
	}
	tokens, err := w.lex(o.Source)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, splSearchCoverageFailure()
	}
	for _, t := range tokens {
		switch t.kind {
		case "AND", "OR", "NOT", "IN", "LPAREN", "RPAREN", "COMMA", "PIPE", "EQ", "NEQ", "LT", "LTE", "GT", "GTE":
			return nil, splSearchCoverageFailure()
		}
	}
	return tokens, nil
}
func (w *splSearchCoverageWork) condition(c spl.Condition) (*splSearchCoverageExpr, error) {
	lhs, err := w.lex(c.LHS.Source)
	if err != nil {
		return nil, err
	}
	if len(lhs) != 1 || (lhs[0].kind != "IDENTIFIER" && lhs[0].kind != "QUOTED_STRING" && lhs[0].kind != "SINGLE_QUOTED_STRING") {
		return nil, splSearchCoverageFailure()
	}
	op, err := w.lex(c.Operator)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(c.Operator) {
	case "=", "==", "!=", "<", "<=", ">", ">=", "in":
	default:
		return nil, splSearchCoverageFailure()
	}
	var leaf *splSearchCoverageExpr
	if c.RHS.Kind == spl.OperandList {
		if len(c.RHS.Items) == 0 {
			return nil, splSearchCoverageFailure()
		}
		var body []splSearchCoverageToken
		var choices []*splSearchCoverageExpr
		for i := range c.RHS.Items {
			value, err := w.value(&c.RHS.Items[i])
			if err != nil {
				return nil, err
			}
			if c.RHS.Source == "" {
				if c.Operator != "=" && c.Operator != "==" {
					return nil, splSearchCoverageFailure()
				}
				atom, err := w.atom(append(append(append([]splSearchCoverageToken{}, lhs...), op...), value...))
				if err != nil {
					return nil, err
				}
				choices = append(choices, atom)
			} else {
				if i > 0 {
					body = append(body, splSearchCoverageToken{"COMMA", ","})
				}
				body = append(body, value...)
			}
		}
		if c.RHS.Source == "" {
			leaf = &splSearchCoverageExpr{op: "or", children: choices}
		} else {
			if !strings.EqualFold(c.Operator, "in") {
				return nil, splSearchCoverageFailure()
			}
			owned, err := w.lex(c.RHS.Source)
			if err != nil {
				return nil, err
			}
			ownedKey, err := w.tokenKey(owned)
			if err != nil {
				return nil, err
			}
			bodyKey, err := w.tokenKey(body)
			if err != nil {
				return nil, err
			}
			if ownedKey != bodyKey {
				return nil, splSearchCoverageFailure()
			}
			seq := append(append([]splSearchCoverageToken{}, lhs...), op...)
			seq = append(seq, splSearchCoverageToken{"LPAREN", "("})
			seq = append(seq, body...)
			seq = append(seq, splSearchCoverageToken{"RPAREN", ")"})
			leaf, err = w.atom(seq)
			if err != nil {
				return nil, err
			}
		}
	} else {
		value, err := w.value(c.RHS)
		if err != nil {
			return nil, err
		}
		leaf, err = w.atom(append(append(append([]splSearchCoverageToken{}, lhs...), op...), value...))
		if err != nil {
			return nil, err
		}
	}
	if c.Negated {
		leaf = &splSearchCoverageExpr{op: "not", children: []*splSearchCoverageExpr{leaf}}
	}
	return leaf, nil
}

// A complete original semantic tree may combine stages only through AND.
// Select the owned stage without flattening any within-stage OR/NOT scope.
func (w *splSearchCoverageWork) tree(n *spl.SemanticExpression, stage spl.DataflowStage, active map[*spl.SemanticExpression]bool, depth int) (*splSearchCoverageExpr, error) {
	if err := w.spend(); err != nil {
		return nil, err
	}
	if depth > 128 {
		return nil, splSearchCoverageResource()
	}
	if n == nil || active[n] {
		return nil, splSearchCoverageFailure()
	}
	active[n] = true
	defer delete(active, n)
	if n.Condition != nil {
		if n.Operator != spl.BooleanCondition || n.Scalar != nil || len(n.Children) != 0 {
			return nil, splSearchCoverageFailure()
		}
		c := n.Condition
		if c.StageID != stage.ID {
			if c.PipeStage == stage.PipeStage {
				return nil, splSearchCoverageFailure()
			}
			return nil, nil
		}
		if err := searchConditionOwned(c, stage); err != nil {
			return nil, err
		}
		return w.condition(*c)
	}
	if n.Scalar != nil {
		if len(n.Children) != 0 || n.Scalar.PipeStage == stage.PipeStage {
			return nil, splSearchCoverageFailure()
		}
		return nil, nil
	}
	op := string(n.Operator)
	if (op != "and" && op != "or" && op != "not") || len(n.Children) == 0 || op == "not" && len(n.Children) != 1 {
		return nil, splSearchCoverageFailure()
	}
	out := &splSearchCoverageExpr{op: op}
	for _, child := range n.Children {
		x, err := w.tree(child, stage, active, depth+1)
		if err != nil {
			return nil, err
		}
		if x != nil {
			out.children = append(out.children, x)
		}
	}
	if len(out.children) == 0 {
		return nil, nil
	}
	if len(out.children) != len(n.Children) && op != "and" {
		return nil, splSearchCoverageFailure()
	}
	if len(out.children) == 1 && op != "not" {
		return out.children[0], nil
	}
	return out, nil
}

type splSearchCoverageParser struct {
	work   *splSearchCoverageWork
	tokens []splSearchCoverageToken
	at     int
}

func (p *splSearchCoverageParser) peek(kind string) bool {
	return p.at < len(p.tokens) && p.tokens[p.at].kind == kind
}

// SEARCH evaluates OR before explicit or implicit AND.
func (p *splSearchCoverageParser) and(depth int) (*splSearchCoverageExpr, error) {
	first, err := p.or(depth)
	if err != nil {
		return nil, err
	}
	items := []*splSearchCoverageExpr{first}
	for p.at < len(p.tokens) && !p.peek("RPAREN") {
		if p.peek("AND") {
			p.at++
		}
		next, err := p.or(depth)
		if err != nil {
			return nil, err
		}
		items = append(items, next)
	}
	return &splSearchCoverageExpr{op: "and", children: items}, nil
}
func (p *splSearchCoverageParser) or(depth int) (*splSearchCoverageExpr, error) {
	first, err := p.not(depth)
	if err != nil {
		return nil, err
	}
	items := []*splSearchCoverageExpr{first}
	for p.peek("OR") {
		p.at++
		next, err := p.not(depth)
		if err != nil {
			return nil, err
		}
		items = append(items, next)
	}
	return &splSearchCoverageExpr{op: "or", children: items}, nil
}
func (p *splSearchCoverageParser) not(depth int) (*splSearchCoverageExpr, error) {
	if err := p.work.spend(); err != nil {
		return nil, err
	}
	if depth > 128 {
		return nil, splSearchCoverageResource()
	}
	if p.peek("NOT") {
		p.at++
		child, err := p.not(depth + 1)
		if err != nil {
			return nil, err
		}
		return &splSearchCoverageExpr{op: "not", children: []*splSearchCoverageExpr{child}}, nil
	}
	if p.peek("LPAREN") {
		p.at++
		child, err := p.and(depth + 1)
		if err != nil {
			return nil, err
		}
		if !p.peek("RPAREN") {
			return nil, splSearchCoverageFailure()
		}
		p.at++
		return child, nil
	}
	n := p.work.trie
	end, key := p.at, ""
	for i := p.at; i < len(p.tokens); i++ {
		n = n.next[p.tokens[i].key()]
		if n == nil {
			break
		}
		if n.atom != "" {
			end, key = i+1, n.atom
		}
	}
	if key == "" {
		return nil, splSearchCoverageFailure()
	}
	p.at = end
	return &splSearchCoverageExpr{op: "atom", atom: key}, nil
}

type splSearchCoverageNormal struct {
	op, key  string
	children []splSearchCoverageNormal
}

func (w *splSearchCoverageWork) normal(n *splSearchCoverageExpr, negative bool, depth int) (splSearchCoverageNormal, error) {
	if err := w.spend(); err != nil {
		return splSearchCoverageNormal{}, err
	}
	if depth > 128 {
		return splSearchCoverageNormal{}, splSearchCoverageResource()
	}
	if n == nil {
		return splSearchCoverageNormal{}, splSearchCoverageFailure()
	}
	if n.op == "atom" {
		if err := w.chargeBytes(1 + len(n.atom)); err != nil {
			return splSearchCoverageNormal{}, err
		}
		key := "+" + n.atom
		if negative {
			key = "-" + n.atom
		}
		return splSearchCoverageNormal{op: "atom", key: key}, nil
	}
	if n.op == "not" {
		if len(n.children) != 1 {
			return splSearchCoverageNormal{}, splSearchCoverageFailure()
		}
		return w.normal(n.children[0], !negative, depth+1)
	}
	op := n.op
	if op != "and" && op != "or" {
		return splSearchCoverageNormal{}, splSearchCoverageFailure()
	}
	if negative {
		if op == "and" {
			op = "or"
		} else {
			op = "and"
		}
	}
	var children []splSearchCoverageNormal
	for _, child := range n.children {
		x, err := w.normal(child, negative, depth+1)
		if err != nil {
			return splSearchCoverageNormal{}, err
		}
		if x.op == op {
			children = append(children, x.children...)
		} else {
			children = append(children, x)
		}
	}
	sort.Slice(children, func(i, j int) bool { return children[i].key < children[j].key })
	unique := children[:0]
	for _, child := range children {
		if len(unique) == 0 || unique[len(unique)-1].key != child.key {
			unique = append(unique, child)
		}
	}
	if len(unique) == 1 {
		return unique[0], nil
	}
	if len(unique) == 0 {
		return splSearchCoverageNormal{}, splSearchCoverageFailure()
	}
	var b strings.Builder
	if err := w.chargeBytes(len(op)); err != nil {
		return splSearchCoverageNormal{}, err
	}
	b.WriteString(op)
	for _, child := range unique {
		length := strconv.Itoa(len(child.key))
		if err := w.chargeBytes(len(length) + 1 + len(child.key)); err != nil {
			return splSearchCoverageNormal{}, err
		}
		b.WriteString(length)
		b.WriteByte(':')
		b.WriteString(child.key)
	}
	key := b.String()
	return splSearchCoverageNormal{op: op, key: key, children: unique}, nil
}

type splSearchCoverageLexerError struct {
	*antlr.DefaultErrorListener
	failed bool
}

func (e *splSearchCoverageLexerError) SyntaxError(_ antlr.Recognizer, _ interface{}, _, _ int, _ string, _ antlr.RecognitionException) {
	e.failed = true
}
