package converter

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type operand struct {
	kind, text string
	source     string
	items      []operand
}
type matchToken struct{ kind, text string }
type filter struct {
	op                 string
	children           []*filter
	field, kind, value string
	items              []operand
	pattern            []matchToken
	ci                 bool
	stage              int
	truthPolicy        string
}
type queryStage struct {
	kind, count      string
	expression       *filter
	fields           []string
	sorting          []sortField
	assignments      []fieldAssignment
	assignmentPolicy string // snapshot evaluates every RHS against the same input row.
	renamePolicy     string // source-specific exact pair proof, resolved before target emission.
	renameUnbound    []bool // native omitted aliases carry an absence obligation.
	renameWholeSource bool // exact common operation proved against the whole original composite, not an alias binding.
	aggregates       []aggregateTerm
	branches         []parsedSource
	joinKind         string
	keepRightKeys    bool
	groupNullPolicy  string // "retain" or "drop" for grouped keys; empty for a global aggregate.
	fieldAccesses    []fieldAccess
}
type sortField struct {
	field      string
	descending bool
	nullOrder  string // first, last, or nonnull when the preceding plan proves it.
}
type selector struct {
	kind, name, category string
	// names represents a neutral union of distinct physical datasets. It is
	// separate from predicates so source selection is never silently discarded.
	names  []string
	mapped []string
}

func mappedSourceNames(scope selector, target string) []string {
	if len(scope.mapped) != 0 {
		return scope.mapped
	}
	name := "Source"
	if target == "spl" {
		name = "YOUR_INDEX"
	}
	if len(scope.names) == 0 {
		return []string{name}
	}
	names := make([]string, len(scope.names))
	for i := range names {
		names[i] = fmt.Sprintf("%s_%d", name, i+1)
	}
	return names
}

var fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
var numericLiteral = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func predicate(field, op string, rhs operand, ci, negated bool, stage int) *filter {
	op = strings.ToLower(strings.TrimSpace(op))
	switch op {
	case "=", "==", ":":
		op = "eq"
	case "!=", ":!", "!:":
		op = "ne"
	case ">", ":>":
		op = "gt"
	case ">=", ":>=":
		op = "ge"
	case "<", ":<":
		op = "lt"
	case "<=", ":<=":
		op = "le"
	case "=~":
		op = "eq"
		ci = true
	case "!~":
		op = "ne"
		ci = true
	case "in~", "iin":
		op = "in"
		ci = true
	}
	f := &filter{op: op, field: field, kind: rhs.kind, value: rhs.text, items: rhs.items, ci: ci, stage: stage}
	if op == "eq" && rhs.kind == "list" && rhs.source != "" {
		f := unsupported("An authored list is not a scalar equality operand; use the source language's explicit membership operator.")
		f.stage = stage
		return f
	}
	if op == "in" || (op == "eq" && rhs.kind == "list") {
		children := make([]*filter, 0, len(rhs.items))
		for _, item := range rhs.items {
			children = append(children, predicate(field, "eq", item, ci, false, stage))
		}
		if len(children) == 0 {
			f = &filter{op: "constant", kind: "bool", value: "false", stage: stage}
		} else if len(children) == 1 {
			f = children[0]
		} else {
			f = group("or", children...)
		}
	}
	if strings.HasSuffix(op, "_cs") {
		op = strings.TrimSuffix(op, "_cs")
		ci = false
		f.op = op
		f.ci = false
	}
	if op == "contains" || op == "startswith" || op == "endswith" {
		if rhs.kind != "string" {
			f := unsupported("This pattern operator requires a typed string literal; computed/list operands need native execution semantics.")
			f.stage = stage
			return f
		}
		f.op = "glob"
		f.pattern = []matchToken{{kind: "literal", text: rhs.text}}
		if op != "startswith" {
			f.pattern = append([]matchToken{{kind: "star"}}, f.pattern...)
		}
		if op != "endswith" {
			f.pattern = append(f.pattern, matchToken{kind: "star"})
		}
	}
	if negated {
		return group("not", f)
	}
	return f
}

// exactDecimal is a canonical coefficient/exponent pair. Unlike big.Rat,
// it never expands a power of ten from untrusted exponent text.
type exactDecimal struct {
	negative              bool
	coefficient, exponent string
}

func decimalKey(text string) (exactDecimal, bool) {
	if strings.HasPrefix(strings.ToLower(text), "0x") {
		n, ok := new(big.Int).SetString(text[2:], 16)
		if !ok {
			return exactDecimal{}, false
		}
		text = n.String()
	}
	if !numericLiteral.MatchString(text) {
		return exactDecimal{}, false
	}
	negative := strings.HasPrefix(text, "-")
	text = strings.TrimPrefix(strings.TrimPrefix(text, "-"), "+")
	exponent := new(big.Int)
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		if _, ok := exponent.SetString(text[i+1:], 10); !ok {
			return exactDecimal{}, false
		}
		text = text[:i]
	}
	fractional := 0
	if i := strings.IndexByte(text, '.'); i >= 0 {
		fractional = len(text) - i - 1
		text = text[:i] + text[i+1:]
	}
	coefficient := strings.TrimLeft(text, "0")
	if coefficient == "" {
		return exactDecimal{coefficient: "0", exponent: "0"}, true
	}
	trimmed := strings.TrimRight(coefficient, "0")
	shift := len(coefficient) - len(trimmed) - fractional
	exponent.Add(exponent, big.NewInt(int64(shift)))
	return exactDecimal{negative: negative, coefficient: trimmed, exponent: exponent.String()}, true
}

func normalizeNumber(text string) string {
	if strings.HasPrefix(strings.ToLower(text), "0x") {
		if n, ok := new(big.Int).SetString(text[2:], 16); ok {
			return n.String()
		}
	}
	return text
}

func parseGlob(value string) []matchToken {
	tokens := []matchToken{}
	var literal strings.Builder
	flush := func() {
		if literal.Len() != 0 {
			tokens = append(tokens, matchToken{kind: "literal", text: literal.String()})
			literal.Reset()
		}
	}
	runes := []rune(value)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '\\':
			if i+1 < len(runes) {
				i++
				literal.WriteRune(runes[i])
			} else {
				literal.WriteRune('\\')
			}
		case '*':
			flush()
			tokens = append(tokens, matchToken{kind: "star"})
		case '?':
			flush()
			tokens = append(tokens, matchToken{kind: "any"})
		default:
			literal.WriteRune(runes[i])
		}
	}
	flush()
	return tokens
}

func normalizePattern(tokens []matchToken) []matchToken {
	result := []matchToken{}
	for _, token := range tokens {
		if token.kind == "literal" && token.text == "" {
			continue
		}
		if len(result) > 0 {
			last := &result[len(result)-1]
			if last.kind == "star" && token.kind == "star" {
				continue
			}
			if last.kind == "literal" && token.kind == "literal" {
				last.text += token.text
				continue
			}
		}
		result = append(result, token)
	}
	return result
}

func regexForPattern(tokens []matchToken, ci bool) string {
	tokens = normalizePattern(tokens)
	var out strings.Builder
	if ci {
		out.WriteString("(?is)")
	} else {
		out.WriteString("(?s)")
	}
	out.WriteString(`\A`)
	for _, token := range tokens {
		switch token.kind {
		case "star":
			out.WriteString(".*")
		case "any":
			out.WriteByte('.')
		default:
			out.WriteString(regexp.QuoteMeta(token.text))
		}
	}
	out.WriteString(`\z`)
	return out.String()
}

// Recognize only the literal/glob regex grammar the converter can represent.
// Arbitrary regexes retain their native syntax for same-language passthrough.
func patternFromRegex(value string) ([]matchToken, bool, bool) {
	ci := false
	switch {
	case strings.HasPrefix(value, "(?is)"):
		ci = true
		value = value[5:]
	case strings.HasPrefix(value, "(?si)"):
		ci = true
		value = value[5:]
	case strings.HasPrefix(value, "(?s)"):
		value = value[4:]
	default:
		return nil, false, false
	}
	if !strings.HasPrefix(value, `\A`) || !strings.HasSuffix(value, `\z`) {
		return nil, false, false
	}
	value = value[2 : len(value)-2]
	var glob strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '\\':
			if i+1 >= len(value) {
				return nil, false, false
			}
			i++
			if !strings.ContainsRune(`\.+*?()|[]{}^$/`, rune(value[i])) {
				return nil, false, false
			}
			if strings.ContainsRune(`*?\`, rune(value[i])) {
				glob.WriteByte('\\')
			}
			glob.WriteByte(value[i])
		case '.':
			if i+1 < len(value) && value[i+1] == '*' {
				glob.WriteByte('*')
				i++
			} else {
				glob.WriteByte('?')
			}
		case '[', ']', '(', ')', '|', '+', '*', '?', '{', '}', '^', '$':
			return nil, false, false
		default:
			glob.WriteByte(c)
		}
	}
	return parseGlob(glob.String()), ci, true
}

func canonicalPattern(field string, tokens []matchToken, ci bool, stage int) *filter {
	tokens = normalizePattern(tokens)
	var literal strings.Builder
	for _, token := range tokens {
		if token.kind != "literal" {
			return &filter{op: "glob", field: field, kind: "string", pattern: tokens, ci: ci, stage: stage}
		}
		literal.WriteString(token.text)
	}
	return predicate(field, "eq", operand{kind: "string", text: literal.String()}, ci, false, stage)
}

func regexPredicate(field, value string, ci, negated bool, stage int) *filter {
	f := &filter{op: "regex", field: field, kind: "string", value: value, ci: ci, stage: stage}
	if tokens, inlineCI, ok := patternFromRegex(value); ok {
		f = canonicalPattern(field, tokens, ci || inlineCI, stage)
	}
	if negated {
		return group("not", f)
	}
	return f
}

func filterAtStage(f *filter, stage int) *filter {
	if f == nil {
		return nil
	}
	if len(f.children) == 0 {
		if f.stage == stage {
			return f
		}
		return nil
	}
	children := []*filter{}
	for _, child := range f.children {
		if got := filterAtStage(child, stage); got != nil {
			children = append(children, got)
		}
	}
	if len(children) == 0 {
		return nil
	}
	if len(children) != len(f.children) && f.op != "and" {
		return unsupported("A Boolean group crosses pipeline stages and cannot be separated safely.")
	}
	if len(children) == 1 && f.op != "not" {
		return children[0]
	}
	return group(f.op, children...)
}

func validateFilter(f *filter, target string) error {
	if f == nil {
		return fmt.Errorf("No complete predicate is available for this stage.")
	}
	if f.op == "unsupported" {
		return fmt.Errorf("%s", f.value)
	}
	if f.op == "not" || f.op == "and" || f.op == "or" {
		for _, c := range f.children {
			if err := validateFilter(c, target); err != nil {
				return err
			}
		}
		return nil
	}
	if f.op == "constant" {
		if target == "sigma" || target == "fql" || target == "leql" {
			return fmt.Errorf("This target has no schema-independent Boolean constant predicate.")
		}
		return nil
	}
	switch f.op {
	case "eq", "ne", "gt", "ge", "lt", "le", "glob", "regex", "isnull":
	default:
		return fmt.Errorf("This source operator has no implemented faithful target equivalent.")
	}
	if f.ci && f.kind == "string" && f.op != "eq" && f.op != "ne" && f.op != "glob" {
		return fmt.Errorf("This case-insensitive negative/ordered comparison cannot preserve the source null and matching semantics in this target.")
	}
	if target == "fql" && (f.op == "glob" || f.ci) {
		return fmt.Errorf("Falcon text/wildcard matching depends on endpoint-specific token and wildcard semantics.")
	}
	if f.field == "" || strings.ContainsFunc(f.field, unicode.IsControl) {
		return fmt.Errorf("The target cannot represent this field identifier.")
	}
	if target == "eql" && (!fieldName.MatchString(f.field) || (f.kind == "field" && !fieldName.MatchString(f.value))) {
		return fmt.Errorf("The pinned EQL parser exposes this quoted field only as an opaque scalar; a typed translation cannot be verified.")
	}
	if f.kind == "field" && (f.value == "" || strings.ContainsFunc(f.value, unicode.IsControl)) {
		return fmt.Errorf("This field-reference operand is not a portable identifier.")
	}
	if target == "leql" && !fieldName.MatchString(f.field) {
		if _, ok := quotedLEQL(f.field); !ok {
			return fmt.Errorf("LEQL cannot quote this field name without changing it.")
		}
	}
	for _, token := range f.pattern {
		if strings.ContainsFunc(token.text, unicode.IsControl) {
			return fmt.Errorf("Control characters require native matching syntax that is not portable across these targets.")
		}
	}
	if target == "fql" && !fieldName.MatchString(f.field) {
		return fmt.Errorf("Classic FQL cannot represent this quoted field name.")
	}
	if target == "sigma" && strings.Contains(f.field, "|") {
		return fmt.Errorf("Sigma modifier keys cannot represent a literal pipe in this field name.")
	}
	if f.op == "regex" {
		return fmt.Errorf("This regex uses native syntax whose matching semantics cannot be translated faithfully to this target.")
	}
	if f.op == "isnull" || f.op == "present" {
		if target == "leql" || target == "fql" {
			return fmt.Errorf("This target does not preserve the source null/missing-value predicate.")
		}
		return nil
	}
	switch f.kind {
	case "number":
		if _, ok := decimalKey(f.value); !ok {
			return fmt.Errorf("The source numeric literal is not a finite representable decimal operand.")
		}
		if err := validateNumericLiteral(f.value, target); err != nil {
			return err
		}
	case "bool":
		if target == "leql" {
			return fmt.Errorf("LEQL has no native Boolean literal operand for this comparison.")
		}
	case "field":
		if target == "eql" {
			return fmt.Errorf("Modern Elasticsearch EQL does not support field-to-field comparisons.")
		}
		if target == "fql" {
			return fmt.Errorf("Classic FQL has no equivalent field-to-field comparison.")
		}
	case "string":
		if strings.ContainsFunc(f.value, unicode.IsControl) {
			return fmt.Errorf("Control characters require native string syntax that is not portable across these targets.")
		}
		if target == "leql" && f.op != "glob" {
			if _, ok := quotedLEQL(f.value); !ok {
				return fmt.Errorf("This LEQL string requires a quote form that cannot preserve its value.")
			}
		}
	default:
		return fmt.Errorf("This typed operand has no faithful representation in the target language.")
	}
	return nil
}

func negationNormal(f *filter, neg bool) *filter {
	if f == nil {
		return nil
	}
	if f.op == "not" && len(f.children) == 1 {
		return negationNormal(f.children[0], !neg)
	}
	copy := *f
	if f.op == "glob" {
		copy = *canonicalPattern(f.field, f.pattern, f.ci, f.stage)
		copy.truthPolicy = f.truthPolicy
	}
	if f.op == "and" || f.op == "or" {
		if neg {
			if f.op == "and" {
				copy.op = "or"
			} else {
				copy.op = "and"
			}
		}
		copy.children = nil
		for _, c := range f.children {
			n := negationNormal(c, neg)
			if n != nil && n.op == copy.op {
				copy.children = append(copy.children, n.children...)
			} else {
				copy.children = append(copy.children, n)
			}
		}
		return &copy
	}
	if neg {
		return group("not", &copy)
	}
	return &copy
}

func sameFilter(a, b *filter) bool {
	if truthHasPolicy(a) || truthHasPolicy(b) {
		return sameTruthFunction(a, b, "", "")
	}
	return equalFilter(negationNormal(a, false), negationNormal(b, false))
}
func equalFilter(a, b *filter) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.op != b.op || a.field != b.field || a.kind != b.kind || a.ci != b.ci || len(a.children) != len(b.children) || len(a.pattern) != len(b.pattern) {
		return false
	}
	if a.kind == "number" {
		x, xok := decimalKey(a.value)
		y, yok := decimalKey(b.value)
		if !xok || !yok || x != y {
			return false
		}
	} else if a.op != "glob" && a.value != b.value {
		return false
	}
	for i := range a.children {
		if !equalFilter(a.children[i], b.children[i]) {
			return false
		}
	}
	for i := range a.pattern {
		if a.pattern[i] != b.pattern[i] {
			return false
		}
	}
	return true
}

func stageCount(text string) (string, bool) {
	n, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	return strconv.FormatUint(n, 10), err == nil
}
