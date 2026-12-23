package converter

import (
	eql "github.com/craftedsignal/eql-parser"
	fql "github.com/craftedsignal/fql-parser"
	kql "github.com/craftedsignal/kql-parser"
	leql "github.com/craftedsignal/leql-parser"
	sigma "github.com/craftedsignal/sigma-parser"
	spl "github.com/craftedsignal/spl-parser"
	"net/netip"
	"regexp"
	"strings"
)

func eqlOperand(o *eql.Operand) operand {
	if o == nil {
		return operand{}
	}
	r := operand{kind: string(o.Kind), text: o.Text}
	for i := range o.Items {
		r.items = append(r.items, eqlOperand(&o.Items[i]))
	}
	return r
}
func fqlOperand(o *fql.Operand) operand {
	if o == nil {
		return operand{}
	}
	r := operand{kind: string(o.Kind), text: o.Value, source: o.Source}
	for i := range o.Items {
		r.items = append(r.items, fqlOperand(&o.Items[i]))
	}
	return r
}
func kqlOperand(o *kql.Operand) operand {
	if o == nil {
		return operand{}
	}
	r := operand{kind: string(o.Kind), text: o.Value, source: o.Source}
	for i := range o.Items {
		r.items = append(r.items, kqlOperand(&o.Items[i]))
	}
	return r
}
func splOperand(o *spl.Operand) operand {
	if o == nil {
		return operand{}
	}
	r := operand{kind: string(o.Kind), text: o.Value, source: o.Source}
	for i := range o.Items {
		r.items = append(r.items, splOperand(&o.Items[i]))
	}
	return r
}
func leqlOperand(o *leql.Operand) operand {
	if o == nil {
		return operand{}
	}
	r := operand{kind: string(o.Kind), text: o.Value}
	for i := range o.Items {
		r.items = append(r.items, leqlOperand(&o.Items[i]))
	}
	return r
}

func fromEQL(e *eql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.Function != "" || len(c.CoFields) != 0 || c.Lineage != "" || c.FromUntil || c.FromMissing {
			return unsupported("This computed or correlation predicate needs source-native execution semantics.")
		}
		o := eqlOperand(c.RHS)
		switch c.Operator {
		case "like", ":":
			return eqlPatternPredicate(c.Field, o, c.CaseInsensitive, c.Negated, c.PipeStage)
		case "regex":
			return regexOperandPredicate(c.Field, o, c.CaseInsensitive, c.Negated, c.PipeStage, true)
		}
		return eqlPredicate(c.Field, c.Operator, o, c.CaseInsensitive, c.Negated, c.PipeStage)
	}
	if e.Scalar != nil {
		text := strings.TrimSpace(e.Scalar.Syntax)
		var f *filter
		if text == "true" || text == "false" {
			f = &filter{op: "constant", kind: "bool", value: text, stage: e.PipeStage}
		} else {
			f = unsupported("This opaque EQL scalar predicate has no represented target expression.")
			f.stage = e.PipeStage
		}
		if e.Scalar.Negated {
			return group("not", f)
		}
		return f
	}
	if e.Value != nil {
		f := fromEQLValue(e.Value.Expression, e.PipeStage)
		if e.Value.Negated {
			return group("not", f)
		}
		return f
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromEQL(c))
	}
	return group(string(e.Operator), children...)
}

// In Elastic EQL, equality with null is the language's null/missing test.
// This rule is deliberately source-specific: Kusto/SPL scalar null comparisons
// must not be rewritten into isnull().
func regexOperandPredicate(field string, rhs operand, ci, negated bool, stage int, allowList bool) *filter {
	if rhs.kind == "string" {
		return regexPredicate(field, rhs.text, ci, negated, stage)
	}
	if rhs.kind == "list" && allowList {
		children := []*filter{}
		for _, item := range rhs.items {
			if item.kind != "string" {
				f := unsupported("Every regex-list item must be an authoritative string literal.")
				f.stage = stage
				return f
			}
			children = append(children, regexOperandPredicate(field, item, ci, false, stage, false))
		}
		var f *filter
		if len(children) == 0 {
			f = &filter{op: "constant", kind: "bool", value: "false", stage: stage}
		} else if len(children) == 1 {
			f = children[0]
		} else {
			f = group("or", children...)
		}
		if negated {
			return group("not", f)
		}
		return f
	}
	f := unsupported("This regex operator requires a typed string operand; authored scalar/list expressions are not interchangeable.")
	f.stage = stage
	return f
}

func eqlPatternPredicate(field string, rhs operand, ci, negated bool, stage int) *filter {
	var f *filter
	switch rhs.kind {
	case "string":
		f = canonicalPattern(field, parseGlob(rhs.text), ci, stage)
	case "list":
		children := []*filter{}
		for _, item := range rhs.items {
			if item.kind != "string" {
				f = unsupported("Every EQL pattern-list item must be an authoritative string literal.")
				f.stage = stage
				return f
			}
			children = append(children, eqlPatternPredicate(field, item, ci, false, stage))
		}
		if len(children) == 0 {
			f = &filter{op: "constant", kind: "bool", value: "false", stage: stage}
		} else if len(children) == 1 {
			f = children[0]
		} else {
			f = group("or", children...)
		}
	default:
		f = unsupported("This EQL pattern operand is not a typed string or string list.")
		f.stage = stage
	}
	if negated {
		return group("not", f)
	}
	return f
}

func eqlPredicate(field, op string, rhs operand, ci, negated bool, stage int) *filter {
	if rhs.kind == "null" && (op == "==" || op == "=" || op == "!=") {
		f := &filter{op: "isnull", field: field, stage: stage}
		if negated != (op == "!=") {
			return group("not", f)
		}
		return f
	}
	return predicate(field, op, rhs, ci, negated, stage)
}

func eqlValueOperand(v *eql.ValueExpression) operand {
	if v == nil {
		return operand{}
	}
	if v.Kind == eql.ValueLiteral {
		return eqlOperand(v.Literal)
	}
	if v.Kind == eql.ValueField {
		parts := []string{}
		for _, p := range v.FieldPath {
			if p.IsIndex {
				return operand{kind: "expression"}
			}
			parts = append(parts, p.Name)
		}
		return operand{kind: "field", text: strings.Join(parts, ".")}
	}
	if v.Kind == eql.ValueUnary && len(v.Children) == 1 {
		o := eqlValueOperand(v.Children[0])
		if o.kind == "number" {
			o.text = v.Operator + o.text
			return o
		}
	}
	return operand{kind: "expression"}
}

func fromEQLValue(v *eql.ValueExpression, stage int) *filter {
	if v == nil {
		return nil
	}
	if v.Kind == eql.ValueGroup && len(v.Children) == 1 {
		return fromEQLValue(v.Children[0], stage)
	}
	if v.Kind == eql.ValueNot && len(v.Children) == 1 {
		return group("not", fromEQLValue(v.Children[0], stage))
	}
	if v.Kind == eql.ValueLiteral && v.Literal != nil && v.Literal.Kind == eql.OperandBool {
		return &filter{op: "constant", kind: "bool", value: v.Literal.Text, stage: stage}
	}
	if v.Kind == eql.ValueBinary && len(v.Children) == 2 {
		if v.Operator == "and" || v.Operator == "or" {
			return group(v.Operator, fromEQLValue(v.Children[0], stage), fromEQLValue(v.Children[1], stage))
		}
		left, right := eqlValueOperand(v.Children[0]), eqlValueOperand(v.Children[1])
		if left.kind == "field" {
			return eqlPredicate(left.text, v.Operator, right, v.Insensitive, v.Negated, stage)
		}
	}
	return unsupported("This structured EQL value expression has no faithful target counterpart.")
}

func fromFQL(e *fql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		o := fqlOperand(c.RHS)
		op := c.Operator
		if c.Bracketed {
			if op != ":" && op != "=" && op != "==" {
				return unsupported("This bracketed FQL operator has endpoint-specific matching semantics.")
			}
			if o.kind != "list" || len(o.items) != 1 || o.items[0].kind != "string" {
				return unsupported("Only documented singleton string exact-match brackets have portable FQL semantics.")
			}
			o = o.items[0]
		} else if o.kind == "string" || o.kind == "list" {
			return unsupported("Scalar FQL text, tokenized matching and wildcard searches depend on the API endpoint; use singleton string brackets for an exact match.")
		}
		return predicate(c.Field, op, o, false, c.Negated, c.PipeStage)
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromFQL(c))
	}
	return group(e.Operator, children...)
}

func fromKQL(e *kql.SemanticExpression) *filter {
	return withTruthPolicy(fromKQLNative(e), "kql")
}
func fromKQLNative(e *kql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Scalar != nil {
		text := strings.TrimSpace(e.Scalar.Text)
		if text == "true" || text == "false" {
			return &filter{op: "constant", kind: "bool", value: text, stage: e.Scalar.PipeStage}
		}
		f := unsupported("This KQL scalar predicate needs a represented source expression; its WHERE stage cannot be omitted.")
		f.stage = e.Scalar.PipeStage
		return f
	}
	if e.Condition != nil {
		c := e.Condition
		o := kqlOperand(c.RHS)
		op := strings.ToLower(c.Operator)
		if c.ValueReference != "" {
			o = operand{kind: "field", text: c.ValueReference}
		}
		if op == "isnull" || op == "isnotnull" {
			f := &filter{op: "isnull", field: c.Field, stage: c.PipeStage}
			if c.Negated != (op == "isnotnull") {
				return group("not", f)
			}
			return f
		}
		// The pinned KQL model uses empty Source only for OR-derived lists.
		// Keep authored/derived-list regression tests when updating this pin.
		if op == "matches regex" {
			return regexOperandPredicate(c.Field, o, false, c.Negated, c.PipeStage, o.source == "")
		}
		ci := op == "contains" || op == "startswith" || op == "endswith"
		return predicate(c.Field, op, o, ci, c.Negated, c.PipeStage)
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromKQL(c))
	}
	return group(string(e.Operator), children...)
}

func fromSPL(e *spl.SemanticExpression) *filter {
	policy := "spl"
	if e != nil && e.Condition != nil && e.Condition.Context == spl.PredicateSearch {
		policy = "search"
	}
	return withTruthPolicy(fromSPLNative(e), policy)
}
func fromSPLNative(e *spl.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		o := splOperand(c.RHS)
		op := strings.ToLower(c.Operator)
		if c.ValueReference != "" {
			o = operand{kind: "field", text: c.ValueReference}
		}
		if op == "isnull" || op == "isnotnull" {
			f := &filter{op: "isnull", field: c.Field, stage: c.PipeStage}
			if c.Negated != (op == "isnotnull") {
				return group("not", f)
			}
			return f
		}
		if op == "matches" || op == "match" {
			return regexOperandPredicate(c.Field, o, false, c.Negated, c.PipeStage, o.source == "")
		}
		if op == "like" {
			if strings.Contains(o.text, `\`) {
				f := unsupported("Backslashes in SPL LIKE patterns need a verified source-specific escape policy.")
				f.stage = c.PipeStage
				return f
			}
			if o.kind != "string" {
				f := unsupported("LIKE requires an authoritative string-pattern operand.")
				f.stage = c.PipeStage
				return f
			}
			f := &filter{op: "glob", field: c.Field, kind: "string", stage: c.PipeStage, pattern: sqlPattern(o.text)}
			if c.Negated {
				return group("not", f)
			}
			return f
		}
		if c.Context == spl.PredicateSearch {
			return splSearchPredicate(c.Field, op, o, c.Negated, c.PipeStage)
		}
		return predicate(c.Field, op, o, false, c.Negated, c.PipeStage)
	}
	if e.Scalar != nil {
		text := strings.TrimSpace(e.Scalar.Expression)
		if text == "true()" || text == "false()" {
			f := &filter{op: "constant", kind: "bool", value: strings.TrimSuffix(text, "()"), stage: e.Scalar.PipeStage}
			if e.Scalar.Negated {
				return group("not", f)
			}
			return f
		}
		if match := scalarComparison.FindStringSubmatch(strings.TrimSpace(e.Scalar.Expression)); match != nil {
			o := operand{kind: "number", text: match[3]}
			if match[3] == "true()" || match[3] == "false()" {
				o = operand{kind: "bool", text: strings.TrimSuffix(match[3], "()")}
			}
			return predicate(match[1], match[2], o, false, e.Scalar.Negated, e.Scalar.PipeStage)
		}
		f := unsupported("This SPL scalar/function predicate has no represented target expression.")
		f.stage = e.Scalar.PipeStage
		return f
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromSPL(c))
	}
	return group(string(e.Operator), children...)
}

func splSearchPredicate(field, op string, rhs operand, negated bool, stage int) *filter {
	if rhs.kind == "bare" {
		rhs.kind = "string"
	}
	if rhs.kind == "list" {
		if op != "in" && op != "=" && op != "==" {
			f := unsupported("This SEARCH list comparator has no faithful target counterpart.")
			f.stage = stage
			return f
		}
		children := []*filter{}
		for _, item := range rhs.items {
			children = append(children, splSearchPredicate(field, "=", item, false, stage))
		}
		var f *filter
		if len(children) == 0 {
			f = &filter{op: "constant", kind: "bool", value: "false", stage: stage}
		} else if len(children) == 1 {
			f = children[0]
		} else {
			f = group("or", children...)
		}
		if negated {
			return group("not", f)
		}
		return f
	}
	if field == "index" {
		// SEARCH's index argument names a physical dataset, even when its
		// native literal token looks numeric. Preserve the owned spelling;
		// 001, 1 and 1e2 are separate names, not coerced numeric values.
		if rhs.kind == "number" && rhs.source == rhs.text && literalIndexName.MatchString(rhs.source) {
			rhs.kind = "string"
		}
		return predicate(field, op, rhs, false, negated, stage)
	}
	if rhs.kind == "string" {
		if _, err := netip.ParsePrefix(rhs.text); err == nil {
			f := unsupported("SEARCH CIDR operands denote network membership, not string equality; explicit CIDR target mapping is required.")
			f.stage = stage
			return f
		}
		if strings.Contains(rhs.text, "*") {
			if op != "=" && op != "==" {
				f := unsupported("Negative/ordered SEARCH wildcard comparisons do not have a portable positive-match meaning.")
				f.stage = stage
				return f
			}
			if strings.Contains(rhs.text, `\`) {
				f := unsupported("Backslashes in SEARCH wildcard text have source-specific escape semantics that cannot be translated safely.")
				f.stage = stage
				return f
			}
			tokens := []matchToken{}
			for i, part := range strings.Split(rhs.text, "*") {
				if i > 0 {
					tokens = append(tokens, matchToken{kind: "star"})
				}
				tokens = append(tokens, matchToken{kind: "literal", text: part})
			}
			f := canonicalPattern(field, tokens, true, stage)
			if negated {
				return group("not", f)
			}
			return f
		}
	}
	return predicate(field, op, rhs, rhs.kind == "string", negated, stage)
}

var scalarComparison = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)\s*(==|!=|>=|<=|>|<|=)\s*([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)|true\(\)|false\(\))$`)

func sqlPattern(s string) []matchToken {
	var glob strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '%':
			glob.WriteByte('*')
		case '_':
			glob.WriteByte('?')

		case '*', '?':
			glob.WriteByte('\\')
			glob.WriteByte(s[i])
		default:
			glob.WriteByte(s[i])
		}
	}
	return parseGlob(glob.String())
}

func fromLEQL(e *leql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		o := leqlOperand(c.RHS)
		if c.Loose {
			return unsupported("LEQL loose matching has no equivalent strict target predicate.")
		}
		if c.Operator == "=~" || c.Operator == "!~" {
			if o.kind == "regex" {
				o.kind = "string"
			}
			return regexOperandPredicate(c.Field, o, c.CaseInsensitive, c.Negated != (c.Operator == "!~"), c.PipeStage, o.source == "")
		}
		op := c.Operator
		if op == "==" || op == "!==" {
			if op == "==" {
				op = "eq"
			} else {
				op = "ne"
			}
		}
		return predicate(c.Field, op, o, c.CaseInsensitive, c.Negated, c.PipeStage)
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromLEQL(c))
	}
	return group(string(e.Operator), children...)
}

func fromSigma(e *sigma.SemanticExpression) *filter {
	return withTruthPolicy(fromSigmaNative(e), "sigma")
}
func fromSigmaNative(e *sigma.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.DatePart != "" || c.RequiresExpansion || c.BinaryValue != nil || c.Expansion != nil {
			return unsupported("This Sigma processing modifier requires a target processing pipeline.")
		}
		if c.NullTest {
			f := &filter{op: "isnull", field: c.Field, stage: c.PipeStage}
			if c.Negated {
				return group("not", f)
			}
			return f
		}
		o := operand{kind: "string", text: c.Value}
		if c.NumberText != "" {
			o = operand{kind: "number", text: c.NumberText}
		} else if c.BoolValue != "" {
			o = operand{kind: "bool", text: c.BoolValue}
		} else if c.ValueReference != "" {
			o = operand{kind: "field", text: c.ValueReference}
		} else if len(c.Alternatives) != 0 {
			items := []operand{}
			for _, v := range c.Alternatives {
				items = append(items, operand{kind: "string", text: v})
			}
			o = operand{kind: "list", items: items}
		}
		if c.WildcardValue == nil && (c.Operator == "regex" || c.Operator == "re" || c.Operator == "matches") {
			return regexPredicate(c.Field, c.Value, !c.CaseSensitive, c.Negated, c.PipeStage)
		}
		if c.WildcardValue != nil {
			tokens := []matchToken{}
			wild := false
			var text strings.Builder
			for _, p := range c.WildcardValue.Tokens {
				tokens = append(tokens, matchToken{kind: p.Kind, text: p.Value})
				if p.Kind != "literal" {
					wild = true
				}
				text.WriteString(p.Value)
			}
			if wild {
				f := &filter{op: "glob", field: c.Field, kind: "string", pattern: tokens, ci: !c.CaseSensitive, stage: c.PipeStage}
				if c.Negated {
					return group("not", f)
				}
				return f
			}
			o.text = text.String()
		}
		return predicate(c.Field, c.Operator, o, (o.kind == "string" || o.kind == "list") && !c.CaseSensitive, c.Negated, c.PipeStage)
	}
	children := []*filter{}
	for _, c := range e.Children {
		children = append(children, fromSigma(c))
	}
	return group(string(e.Kind), children...)
}
