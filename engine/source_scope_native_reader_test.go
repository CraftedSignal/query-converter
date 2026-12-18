package converter

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type scopeNativePredicate func(planRow) int

// Full-consuming finite syntax reader for these authored native fixtures. It
// uses no production parser, filter IR, emitter, truth policy or BDD helper.
type scopeSyntaxError string

func scopeReadNative(t *testing.T, language, query string) scopeNativePredicate {
	t.Helper()
	predicate, err := scopeCompileNative(language, query)
	if err != nil {
		t.Fatal(err)
	}
	return predicate
}

func scopeCompileNative(language, query string) (result scopeNativePredicate, err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(scopeSyntaxError); ok {
				result = nil
				err = fmt.Errorf("%s", e)
			} else {
				panic(r)
			}
		}
	}()
	failf := func(format string, args ...any) { panic(scopeSyntaxError(fmt.Sprintf(format, args...))) }
	var selections map[string]scopeNativePredicate
	if language == "sigma" {
		var doc map[string]any
		decoder := yaml.NewDecoder(strings.NewReader(query))
		if err := decoder.Decode(&doc); err != nil {
			failf("%v", err)
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			failf("expected exactly one Sigma document")
		}
		logsource, ok := doc["logsource"].(map[string]any)
		if !ok || len(logsource) != 0 {
			failf("expected empty mapped logsource")
		}
		for key := range doc {
			if key != "title" && key != "logsource" && key != "detection" {
				failf("unmodeled Sigma root %s", key)
			}
		}
		detection, ok := doc["detection"].(map[string]any)
		if !ok {
			failf("missing detection")
		}
		query, ok = detection["condition"].(string)
		if !ok {
			failf("missing condition")
		}
		selections = map[string]scopeNativePredicate{}
		for name, raw := range detection {
			if name == "condition" {
				continue
			}
			leaves, ok := raw.(map[string]any)
			if !ok || len(leaves) == 0 {
				failf("unmodeled Sigma selection")
			}
			parts := []scopeNativePredicate{}
			for key, value := range leaves {
				field, modifier, _ := strings.Cut(key, "|")
				if modifier != "" && modifier != "cased" && modifier != "neq" {
					failf("unmodeled Sigma modifier %s", modifier)
				}
				switch v := value.(type) {
				case nil, string, int:
				case float64:
					if math.IsInf(v, 0) || math.IsNaN(v) {
						failf("nonfinite Sigma operand")
					}
				default:
					failf("unmodeled Sigma operand %T", value)
				}
				parts = append(parts, scopeNativeCompare(field, "eq", value, modifier == "", modifier == "neq", language))
			}
			selections[name] = func(row planRow) int {
				result := 1
				for _, part := range parts {
					result = scopeNativeBoolean("and", result, part(row))
				}
				return result
			}
		}
	} else if language == "eql" {
		if !strings.HasPrefix(query, "any where ") {
			failf("unmodeled EQL envelope")
		}
		query = strings.TrimPrefix(query, "any where ")
	} else if language == "leql" {
		if !strings.HasPrefix(query, "where(") || !strings.HasSuffix(query, ")") {
			failf("unmodeled LEQL envelope")
		}
		query = query[6 : len(query)-1]
	} else if language != "fql" {
		failf("unmodeled language %s", language)
	}

	lex := regexp.MustCompile(`^\s*("(?:[^"\\]|\\.)*"|'[^'\\]*'|[A-Za-z_][A-Za-z_0-9]*|[+-]?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|==|!=|<=|>=|[()\[\]:=+?,!<>])`)
	tokens := []string{}
	for strings.TrimSpace(query) != "" {
		match := lex.FindStringSubmatch(query)
		if match == nil {
			failf("unmodeled native text %q", query)
		}
		tokens = append(tokens, match[1])
		query = query[len(match[0]):]
	}
	i := 0
	peek := func() string {
		if i < len(tokens) {
			return tokens[i]
		}
		return ""
	}
	pop := func() string {
		if i >= len(tokens) {
			failf("unfinished native predicate")
		}
		v := tokens[i]
		i++
		return v
	}
	require := func(want string) {
		if got := pop(); got != want {
			failf("native token %q, want %q", got, want)
		}
	}
	var disjunction, conjunction, atom func() scopeNativePredicate
	atom = func() scopeNativePredicate {
		word := pop()
		if word == "(" {
			inner := disjunction()
			require(")")
			return inner
		}
		if strings.EqualFold(word, "not") {
			inner := atom()
			return func(row planRow) int {
				v := inner(row)
				if v == 2 {
					return 2
				}
				return 1 - v
			}
		}
		if selections != nil {
			selection, ok := selections[word]
			if !ok {
				failf("unknown Sigma selection %s", word)
			}
			return selection
		}
		if word == "?" {
			if language != "eql" {
				failf("unmodeled optional field")
			}
			word = pop()
		}
		field, op := word, pop()
		bracket := false
		if language == "fql" {
			if op != ":" {
				failf("unmodeled FQL operator")
			}
			op = "eq"
			if peek() == "[" {
				pop()
				bracket = true
			} else if peek() == "!" {
				pop()
				op = "ne"
			}
		} else if op == "==" || op == "=" {
			op = "eq"
		} else if op == "!=" {
			op = "ne"
		} else {
			failf("unmodeled operator %s", op)
		}
		literal := pop()
		var value any
		switch {
		case strings.HasPrefix(literal, `"`):
			if err := json.Unmarshal([]byte(literal), &value); err != nil {
				failf("%v", err)
			}
		case strings.HasPrefix(literal, `'`):
			value = literal[1 : len(literal)-1]
		case literal == "null":
			value = nil
		default:
			n, err := strconv.ParseFloat(literal, 64)
			if err != nil {
				failf("%v", err)
			}
			value = n
		}
		if language == "fql" {
			_, text := value.(string)
			if text != bracket {
				failf("FQL exact string requires singleton brackets")
			}
		}
		if bracket {
			require("]")
		}
		return scopeNativeCompare(field, op, value, false, false, language)
	}
	conjunction = func() scopeNativePredicate {
		left := atom()
		for strings.EqualFold(peek(), "and") || peek() == "+" {
			pop()
			a, b := left, atom()
			left = func(row planRow) int { return scopeNativeBoolean("and", a(row), b(row)) }
		}
		return left
	}
	disjunction = func() scopeNativePredicate {
		left := conjunction()
		for strings.EqualFold(peek(), "or") || peek() == "," {
			pop()
			a, b := left, conjunction()
			left = func(row planRow) int { return scopeNativeBoolean("or", a(row), b(row)) }
		}
		return left
	}
	predicate := disjunction()
	if i != len(tokens) {
		failf("unconsumed native tokens %v", tokens[i:])
	}
	return predicate, nil
}

func scopeNativeBoolean(op string, a, b int) int {
	if op == "and" {
		if a == 0 || b == 0 {
			return 0
		}
		if a == 2 || b == 2 {
			return 2
		}
		return 1
	}
	if a == 1 || b == 1 {
		return 1
	}
	if a == 2 || b == 2 {
		return 2
	}
	return 0
}

func scopeNativeCompare(field, op string, want any, ci, negated bool, language string) scopeNativePredicate {
	if op == "ne" {
		negated = !negated
	}
	if n, ok := want.(int); ok {
		want = float64(n)
	}
	return func(row planRow) int {
		got := row[field]
		if n, ok := got.(int); ok {
			got = float64(n)
		}
		if got == nil && want != nil && language != "sigma" {
			return 2
		}
		equal := reflect.DeepEqual(got, want)
		if text, ok := got.(string); ok {
			if expected, ok := want.(string); ok && ci {
				equal = strings.EqualFold(text, expected)
			}
		}
		if negated {
			equal = !equal
		}
		if equal {
			return 1
		}
		return 0
	}
}
