package converter

// This oracle is deliberately independent of the production IR and BDD. Its
// small grammar accepts only the three authored comparisons, their Boolean
// combinations and null tests. Exhausting the five authored states per numeric
// field covers every legal truth/null combination for those atoms. Missing and
// explicit null are separate input states, even where their truth is identical.

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type corpusNullDomain struct {
	Fields       [3]string
	Thresholds   [3]int64
	SourcePolicy string
}

func corpusVerifiedNullDialect(language int) bool {
	return language == 1 || language == 2 || language == 5
}

func corpusDeclaredNullPolicy(source int, query string) string {
	switch source {
	case 1:
		return "kql"
	case 2:
		if strings.Contains(query, " | where ") {
			return "spl-where"
		}
		return "event-match"
	case 5:
		return "event-match"
	default:
		return "legacy-scalar-unverified"
	}
}

// Concrete expectations come from these source-specific truth tables:
// KQL: literal equality on null is false; ordering on null is unknown.
// SPL WHERE: both comparisons are unknown on null.
// SPL SEARCH/Sigma: a positive event match on missing/null is false.
// NOT unknown is unknown; a filter retains only true. EQL/FQL/LEQL legacy
// scalar-null behavior remains a declared, UNVERIFIED backend-profile model.
func corpusNegationExpected(f corpusFixture, d corpusNullDomain, target int) (string, []string, string) {
	policy := d.SourcePolicy
	if (target == 3 || target == 4) && (policy == "kql" || policy == "event-match") {
		return "", nil, "preserving this source null/missing truth needs a null guard; this FQL/LEQL backend profile has no verified null-test syntax"
	}
	if target == 5 && policy != "event-match" {
		x, y, z := d.Fields[0], d.Fields[1], d.Fields[2]
		a, b, c := d.Thresholds[0], d.Thresholds[1], d.Thresholds[2]
		selections := fmt.Sprintf("  s0:\n    %s: null\n  s1:\n    %s|gte: %d\n  s2:\n    %s: null\n  s3:\n    %s|lt: %d\n", x, x, a, y, y, b)
		condition := "((not (s0) and not (s1)) and ((not (s2) and not (s3)) or not (s4)))"
		if policy == "kql" {
			selections += fmt.Sprintf("  s4:\n    %s: %d\n", z, c)
		} else {
			selections += fmt.Sprintf("  s4:\n    %s: null\n  s5:\n    %s: %d\n", z, z, c)
			condition = "((not (s0) and not (s1)) and ((not (s2) and not (s3)) or (not (s4) and not (s5))))"
		}
		return "title: Converted filter\nlogsource: {}\ndetection:\n" + selections + "  condition: " + condition + "\n", nil, ""
	}
	if target != 0 && target != 1 && target != 2 {
		return f.want[target], []string{f.alternative[target]}, ""
	}
	not, and, or, equal := "not", "and", "or", "=="
	if target == 2 {
		not, and, or, equal = "NOT", "AND", "OR", "="
	}
	a := fmt.Sprintf("%s (%s >= %d)", not, d.Fields[0], d.Thresholds[0])
	b := fmt.Sprintf("%s (%s < %d)", not, d.Fields[1], d.Thresholds[1])
	c := fmt.Sprintf("%s (%s %s %d)", not, d.Fields[2], equal, d.Thresholds[2])
	nulls := [3]string{}
	for i, field := range d.Fields {
		nulls[i] = "isnull(" + field + ")"
		if target == 0 {
			nulls[i] = "?" + field + " == null"
		}
	}
	guard := func(index int, leaf string, includeNull bool) string {
		if includeNull {
			return "(" + nulls[index] + " " + or + " " + leaf + ")"
		}
		return "(" + not + " (" + nulls[index] + ") " + and + " " + leaf + ")"
	}
	changed := false
	switch {
	case policy == "event-match":
		a, b, changed = guard(0, a, true), guard(1, b, true), true
		if target != 1 { // KQL literal equality already returns false on null.
			c = guard(2, c, true)
		}
	case policy == "kql" && target != 1:
		c, changed = guard(2, c, true), true
	case policy != "kql" && target == 1:
		c, changed = guard(2, c, false), true
	}
	if !changed {
		return f.want[target], []string{f.alternative[target]}, ""
	}
	expression := "(" + a + " " + and + " (" + b + " " + or + " " + c + "))"
	switch target {
	case 0:
		return "any where " + expression, nil, ""
	case 1:
		return "Source | where " + expression, nil, ""
	default:
		return "search index=YOUR_INDEX | where " + expression, nil, ""
	}
}

type corpusTruth uint8

const (
	corpusFalse corpusTruth = iota
	corpusTrue
	corpusUnknown
)

// Explicit Kleene tables, independently authored from the documented scalar
// policies. The event-match policy supplies only true/false leaf values.
var corpusAndTruth = [3][3]corpusTruth{{corpusFalse, corpusFalse, corpusFalse}, {corpusFalse, corpusTrue, corpusUnknown}, {corpusFalse, corpusUnknown, corpusUnknown}}
var corpusOrTruth = [3][3]corpusTruth{{corpusFalse, corpusTrue, corpusUnknown}, {corpusTrue, corpusTrue, corpusTrue}, {corpusUnknown, corpusTrue, corpusUnknown}}
var corpusNotTruth = [3]corpusTruth{corpusTrue, corpusFalse, corpusUnknown}

type corpusCell struct {
	state  int // 0 absent, 1 explicit null, 2 below, 3 equal, 4 above.
	number int64
}
type corpusTruthExpr struct {
	op          string
	field       string
	value       int64
	left, right *corpusTruthExpr
}

func corpusCompareTruth(policy, operator string, cell corpusCell, value int64) corpusTruth {
	if cell.state < 2 {
		if policy == "event-match" || (policy == "kql" && operator == "==") {
			return corpusFalse
		}
		return corpusUnknown
	}
	match := false
	switch operator {
	case ">=":
		match = cell.number >= value
	case "<":
		match = cell.number < value
	case "==":
		match = cell.number == value
	}
	if match {
		return corpusTrue
	}
	return corpusFalse
}

func (e *corpusTruthExpr) evaluate(event map[string]corpusCell, policy string) corpusTruth {
	switch e.op {
	case "and":
		return corpusAndTruth[e.left.evaluate(event, policy)][e.right.evaluate(event, policy)]
	case "or":
		return corpusOrTruth[e.left.evaluate(event, policy)][e.right.evaluate(event, policy)]
	case "not":
		return corpusNotTruth[e.left.evaluate(event, policy)]
	case "isnull":
		if event[e.field].state < 2 {
			return corpusTrue
		}
		return corpusFalse
	default:
		return corpusCompareTruth(policy, e.op, event[e.field], e.value)
	}
}

var corpusBooleanToken = regexp.MustCompile(`^\s*(>=|<=|==|!=|[<>=(),]|[A-Za-z_][A-Za-z0-9_]*|[+-]?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)`)

type corpusTruthParser struct {
	tokens     []string
	at         int
	selections map[string]*corpusTruthExpr
	domain     corpusNullDomain
}

func (p *corpusTruthParser) consume(token string) bool {
	if p.at < len(p.tokens) && strings.EqualFold(p.tokens[p.at], token) {
		p.at++
		return true
	}
	return false
}
func (p *corpusTruthParser) require(token string) error {
	if !p.consume(token) {
		return fmt.Errorf("nullable oracle expected %q at token %d", token, p.at)
	}
	return nil
}
func (p *corpusTruthParser) parseOr() (*corpusTruthExpr, error) {
	e, err := p.parseAnd()
	for err == nil && p.consume("or") {
		var right *corpusTruthExpr
		right, err = p.parseAnd()
		e = &corpusTruthExpr{op: "or", left: e, right: right}
	}
	return e, err
}
func (p *corpusTruthParser) parseAnd() (*corpusTruthExpr, error) {
	e, err := p.parseUnary()
	for err == nil && p.consume("and") {
		var right *corpusTruthExpr
		right, err = p.parseUnary()
		e = &corpusTruthExpr{op: "and", left: e, right: right}
	}
	return e, err
}
func (p *corpusTruthParser) atom(field, op, number string) (*corpusTruthExpr, error) {
	if op == "=" {
		op = "=="
	}
	if len(number) > 64 {
		return nil, fmt.Errorf("nullable oracle numeric operand exceeds authored domain")
	}
	if e := strings.IndexAny(number, "eE"); e >= 0 {
		exponent, err := strconv.Atoi(number[e+1:])
		if err != nil || exponent < -1000 || exponent > 1000 {
			return nil, fmt.Errorf("nullable oracle exponent exceeds authored domain")
		}
	}
	n, ok := new(big.Rat).SetString(number)
	if !ok || !n.IsInt() || !n.Num().IsInt64() {
		return nil, fmt.Errorf("nullable oracle rejects non-authored numeric operand %q", number)
	}
	for i, name := range p.domain.Fields {
		if field == name && op == [...]string{">=", "<", "=="}[i] && n.Num().Int64() == p.domain.Thresholds[i] {
			return &corpusTruthExpr{op: op, field: field, value: n.Num().Int64()}, nil
		}
	}
	return nil, fmt.Errorf("nullable oracle rejects changed/extra atom %s %s %s", field, op, number)
}
func (p *corpusTruthParser) nullAtom(field string) (*corpusTruthExpr, error) {
	for _, name := range p.domain.Fields {
		if field == name {
			return &corpusTruthExpr{op: "isnull", field: field}, nil
		}
	}
	return nil, fmt.Errorf("nullable oracle rejects null guard on unknown field %s", field)
}
func (p *corpusTruthParser) parseUnary() (*corpusTruthExpr, error) {
	if p.consume("not") {
		e, err := p.parseUnary()
		return &corpusTruthExpr{op: "not", left: e}, err
	}
	if p.consume("(") {
		e, err := p.parseOr()
		if err == nil {
			err = p.require(")")
		}
		return e, err
	}
	if p.at >= len(p.tokens) {
		return nil, fmt.Errorf("nullable oracle missing expression")
	}
	name := p.tokens[p.at]
	p.at++
	if e := p.selections[name]; e != nil {
		return e, nil
	}
	if strings.EqualFold(name, "isnull") {
		if err := p.require("("); err != nil {
			return nil, err
		}
		if p.at >= len(p.tokens) {
			return nil, fmt.Errorf("nullable oracle missing null-test field")
		}
		field := p.tokens[p.at]
		p.at++
		if err := p.require(")"); err != nil {
			return nil, err
		}
		return p.nullAtom(field)
	}
	if p.at+1 >= len(p.tokens) {
		return nil, fmt.Errorf("nullable oracle missing comparison")
	}
	op, number := p.tokens[p.at], p.tokens[p.at+1]
	p.at += 2
	return p.atom(name, op, number)
}

func corpusParseNullOutput(c corpusCase, text string) (*corpusTruthExpr, string, error) {
	p := corpusTruthParser{domain: *c.NullDomain, selections: map[string]*corpusTruthExpr{}}
	expression, policy := "", ""
	switch c.Request.Target {
	case "kql", "spl":
		prefix, wanted := "Source | where ", "kql"
		if c.Request.Target == "spl" {
			prefix, wanted = "search index=YOUR_INDEX | where ", "spl-where"
		}
		if !strings.HasPrefix(text, prefix) {
			return nil, "", fmt.Errorf("nullable oracle rejects changed query scope")
		}
		expression, policy = strings.TrimPrefix(text, prefix), wanted
	case "sigma":
		var document yaml.Node
		if err := yaml.Unmarshal([]byte(text), &document); err != nil {
			return nil, "", err
		}
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			return nil, "", fmt.Errorf("nullable oracle requires one Sigma document")
		}
		root := document.Content[0]
		if len(root.Content) != 6 {
			return nil, "", fmt.Errorf("nullable oracle rejects extra Sigma envelopes")
		}
		var detection *yaml.Node
		rootKeys := map[string]bool{}
		for i := 0; i < len(root.Content); i += 2 {
			if rootKeys[root.Content[i].Value] {
				return nil, "", fmt.Errorf("nullable oracle rejects duplicate Sigma keys")
			}
			rootKeys[root.Content[i].Value] = true
			switch root.Content[i].Value {
			case "title":
				if root.Content[i+1].Value != "Converted filter" {
					return nil, "", fmt.Errorf("nullable oracle rejects changed Sigma title")
				}
			case "logsource":
				if root.Content[i+1].Kind != yaml.MappingNode || len(root.Content[i+1].Content) != 0 {
					return nil, "", fmt.Errorf("nullable oracle rejects changed Sigma logsource")
				}
			case "detection":
				detection = root.Content[i+1]
			default:
				return nil, "", fmt.Errorf("nullable oracle rejects unknown Sigma key")
			}
		}
		if detection == nil || detection.Kind != yaml.MappingNode || !rootKeys["title"] || !rootKeys["logsource"] {
			return nil, "", fmt.Errorf("nullable oracle missing detection mapping")
		}
		for i := 0; i < len(detection.Content); i += 2 {
			name, selection := detection.Content[i].Value, detection.Content[i+1]
			if p.selections[name] != nil || (name == "condition" && expression != "") {
				return nil, "", fmt.Errorf("nullable oracle rejects duplicate selections/condition")
			}
			if name == "condition" {
				if selection.Kind != yaml.ScalarNode || selection.Tag != "!!str" {
					return nil, "", fmt.Errorf("nullable oracle requires one Boolean condition")
				}
				expression = selection.Value
				continue
			}
			if selection.Kind != yaml.MappingNode || len(selection.Content) != 2 {
				return nil, "", fmt.Errorf("nullable oracle requires scalar singleton selections")
			}
			field, value := selection.Content[0].Value, selection.Content[1]
			var atom *corpusTruthExpr
			var err error
			if value.Tag == "!!null" {
				atom, err = p.nullAtom(field)
			} else {
				parts := strings.Split(field, "|")
				op := "=="
				if len(parts) == 2 {
					op = map[string]string{"gte": ">=", "lt": "<"}[parts[1]]
				} else if len(parts) != 1 {
					return nil, "", fmt.Errorf("nullable oracle rejects extra modifiers")
				}
				if value.Tag != "!!int" && value.Tag != "!!float" {
					return nil, "", fmt.Errorf("nullable oracle rejects changed literal kind")
				}
				atom, err = p.atom(parts[0], op, value.Value)
			}
			if err != nil {
				return nil, "", err
			}
			p.selections[name] = atom
		}
		policy = "event-match"
	default:
		return nil, "", fmt.Errorf("nullable backend policy is not verified for %s", c.Request.Target)
	}
	for strings.TrimSpace(expression) != "" {
		match := corpusBooleanToken.FindStringSubmatch(expression)
		if match == nil {
			return nil, "", fmt.Errorf("nullable oracle rejects syntax %q", expression)
		}
		p.tokens = append(p.tokens, match[1])
		expression = expression[len(match[0]):]
	}
	e, err := p.parseOr()
	if err == nil && p.at != len(p.tokens) {
		err = fmt.Errorf("nullable oracle rejects trailing expression")
	}
	return e, policy, err
}

func corpusHasVerifiedNullDomain(c corpusCase) bool {
	return c.NullDomain != nil && c.Request.Source != c.Request.Target && c.NullProfile == "" && c.Refusal == ""
}

func corpusCheckNullDomain(c corpusCase, actual string) (int, error) {
	target, targetPolicy, err := corpusParseNullOutput(c, actual)
	if err != nil {
		return 0, err
	}
	domain := c.NullDomain
	checks := 0
	for x := 0; x < 5; x++ {
		for y := 0; y < 5; y++ {
			for z := 0; z < 5; z++ {
				states := [3]int{x, y, z}
				event := map[string]corpusCell{}
				for i, state := range states {
					if state != 0 {
						event[domain.Fields[i]] = corpusCell{state, domain.Thresholds[i] + int64(state-3)}
					}
				}
				// The source formula is authored directly, not parsed from the
				// converter: NOT(A OR(B AND C)), with >=, <, == respectively.
				a := corpusCompareTruth(domain.SourcePolicy, ">=", event[domain.Fields[0]], domain.Thresholds[0])
				b := corpusCompareTruth(domain.SourcePolicy, "<", event[domain.Fields[1]], domain.Thresholds[1])
				cvalue := corpusCompareTruth(domain.SourcePolicy, "==", event[domain.Fields[2]], domain.Thresholds[2])
				want := corpusNotTruth[corpusOrTruth[a][corpusAndTruth[b][cvalue]]] == corpusTrue
				got := target.evaluate(event, targetPolicy) == corpusTrue
				checks++
				if want != got {
					return checks, fmt.Errorf("missing/null domain states=%v source-policy=%s target-policy=%s got=%t want=%t", states, domain.SourcePolicy, targetPolicy, got, want)
				}
			}
		}
	}
	return checks, nil
}

func TestCorpusNullOracleRejectsMissingGuards(t *testing.T) {
	for _, fixture := range []struct{ source, target, policy, wrong, correct string }{
		{"kql", "spl", "kql", "search index=YOUR_INDEX | where (NOT (x >= 1) AND (NOT (y < 2) OR NOT (z = 3)))", "search index=YOUR_INDEX | where (NOT (x >= 1) AND (NOT (y < 2) OR (isnull(z) OR NOT (z = 3))))"},
		{"spl", "kql", "spl-where", "Source | where (not (x >= 1) and (not (y < 2) or not (z == 3)))", "Source | where (not (x >= 1) and (not (y < 2) or (not (isnull(z)) and not (z == 3))))"},
		{"sigma", "spl", "event-match", "search index=YOUR_INDEX | where NOT ((x >= 1 OR (y < 2 AND z = 3)))", "search index=YOUR_INDEX | where ((isnull(x) OR NOT (x >= 1)) AND ((isnull(y) OR NOT (y < 2)) OR (isnull(z) OR NOT (z = 3))))"},
	} {
		c := corpusCase{Request: Request{Source: fixture.source, Target: fixture.target}, NullDomain: &corpusNullDomain{Fields: [3]string{"x", "y", "z"}, Thresholds: [3]int64{1, 2, 3}, SourcePolicy: fixture.policy}}
		if _, err := corpusCheckNullDomain(c, fixture.wrong); err == nil {
			t.Errorf("lossy unguarded %s->%s passed the missing/null domain", fixture.source, fixture.target)
		}
		if checks, err := corpusCheckNullDomain(c, fixture.correct); err != nil || checks != 125 {
			t.Errorf("authored guarded %s->%s failed after %d assignments: %v", fixture.source, fixture.target, checks, err)
		}
	}
}

func TestCorpusNullOracleRejectsChangedAtoms(t *testing.T) {
	c := corpusCase{Request: Request{Source: "kql", Target: "spl"}, NullDomain: &corpusNullDomain{Fields: [3]string{"x", "y", "z"}, Thresholds: [3]int64{1, 2, 3}, SourcePolicy: "kql"}}
	for _, atom := range []string{"x >= 0", "x > 1", "other >= 1", `x >= "1"`, "isnull(other)"} {
		if _, _, err := corpusParseNullOutput(c, "search index=YOUR_INDEX | where "+atom); err == nil {
			t.Errorf("nullable oracle accepted changed/extra atom %q", atom)
		}
	}
}
