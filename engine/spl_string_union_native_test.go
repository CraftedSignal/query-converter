package converter

import (
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// This small fixture interpreter reads the public emitted query text directly.
// It does not call the converter parser, scalar/type helpers, or null compiler.
// It deliberately implements the vendor distinction this regression needs:
// SPL WHERE has UNKNOWN, while KQL fills missing string cells at UNION with "".
func splStringNativeRows(t *testing.T, language, text string, data map[string][]planRow) []planRow {
	t.Helper()
	rows, _ := splStringNativePlan(t, language, text, data)
	return rows
}

func splStringNativePlan(t *testing.T, language, text string, data map[string][]planRow) ([]planRow, map[string]bool) {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	name := strings.TrimSpace(parts[0])
	if language == "spl" {
		name = strings.TrimPrefix(strings.TrimPrefix(name, "search "), "index=")
	}
	rows := []planRow{}
	stringColumns := map[string]bool{}
	for _, row := range data[name] {
		copy := clonePlanRow(row)
		for field, value := range row {
			if _, ok := value.(string); ok {
				stringColumns[field] = true
			}
		}
		if language == "spl" {
			copy["index"] = strings.ToLower(name)
			stringColumns["index"] = true
		}
		rows = append(rows, copy)
	}
	for _, part := range parts[1:] {
		part = strings.TrimSpace(part)
		command, args, _ := strings.Cut(part, " ")
		args = strings.TrimSpace(args)
		switch command {
		case "extend", "eval":
			for _, binding := range splStringSyntaxParts(t, args, ',') {
				field, value, ok := strings.Cut(binding, "=")
				if !ok {
					t.Fatalf("fixture needs one explicit assignment: %s", binding)
				}
				field, value = strings.TrimSpace(field), strings.TrimSpace(value)
				var literal any
				reference := ""
				text, err := strconv.Unquote(value)
				if err == nil {
					literal = text
					stringColumns[field] = true
				} else if number, err := strconv.ParseFloat(value, 64); err == nil {
					literal = number
					delete(stringColumns, field)
				} else {
					if strings.IndexFunc(value, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) >= 0 {
						t.Fatalf("fixture assignment is not an authored scalar literal/field: %s", binding)
					}
					reference = value
					if stringColumns[reference] {
						stringColumns[field] = true
					} else {
						delete(stringColumns, field)
					}
				}
				for _, row := range rows {
					value := literal
					if reference != "" {
						value = row[reference]
					}
					if language == "spl" && reference != "" && value == nil {
						delete(row, field)
					} else {
						row[field] = value
					}
				}
			}
		case "project-away", "fields":
			args = strings.TrimSpace(strings.TrimPrefix(args, "-"))
			for _, field := range strings.Fields(strings.ReplaceAll(args, ",", " ")) {
				delete(stringColumns, field)
				for _, row := range rows {
					delete(row, field)
				}
			}
		case "union":
			for _, branch := range splStringSyntaxParts(t, args, ',') {
				branch = strings.TrimSpace(branch)
				if len(branch) < 2 || !(branch[0] == '(' && branch[len(branch)-1] == ')' || branch[0] == '[' && branch[len(branch)-1] == ']') {
					t.Fatalf("fixture union needs one complete branch: %s", branch)
				}
				childRows, childStrings := splStringNativePlan(t, language, strings.TrimSpace(branch[1:len(branch)-1]), data)
				rows = append(rows, childRows...)
				for field := range childStrings {
					stringColumns[field] = true
				}
			}
			if language == "kql" {
				for _, row := range rows {
					for field := range stringColumns {
						if row[field] == nil {
							row[field] = ""
						}
					}
				}
			}
		case "where":
			p := splStringTruthReader{t: t, tokens: splStringTruthTokens(t, args), language: language}
			predicate := p.expression()
			if p.at != len(p.tokens) {
				t.Fatalf("fixture predicate had unconsumed source tokens: %s", args)
			}
			kept := []planRow{}
			for _, row := range rows {
				if predicate(row) == 1 {
					kept = append(kept, row)
				}
			}
			rows = kept
		case "take", "head":
			n, err := strconv.Atoi(args)
			if err != nil || n < 0 {
				t.Fatalf("fixture row limit was not a nonnegative literal: %s", args)
			}
			if n < len(rows) {
				rows = rows[:n]
			}
		case "sort":
			words := strings.Fields(args)
			key := ""
			if language == "spl" && len(words) == 2 && words[0] == "0" {
				key = strings.TrimPrefix(words[1], "+")
			} else if language == "kql" && len(words) >= 3 && words[0] == "by" && words[2] == "asc" {
				key = words[1]
			}
			if key == "" {
				t.Fatalf("unmodeled independently authored numeric sort: %s", args)
			}
			sort.SliceStable(rows, func(i, j int) bool { return rows[i][key].(float64) < rows[j][key].(float64) })
		case "project", "table":
			fields := strings.Fields(strings.ReplaceAll(args, ",", " "))
			keptStrings := map[string]bool{}
			for _, field := range fields {
				if stringColumns[field] {
					keptStrings[field] = true
				}
			}
			for i, row := range rows {
				copy := planRow{}
				for _, field := range fields {
					copy[field] = row[field]
				}
				rows[i] = copy
			}
			stringColumns = keptStrings
		default:
			t.Fatalf("unmodeled emitted fixture command %s in %s", command, text)
		}
	}
	return rows, stringColumns
}

func splStringSyntaxParts(t *testing.T, text string, separator byte) []string {
	t.Helper()
	parts, start, depth := []string{}, 0, 0
	quoted, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		if c == '"' {
			quoted = true
		} else if c == '(' || c == '[' {
			depth++
		} else if c == ')' || c == ']' {
			depth--
		} else if c == separator && depth == 0 {
			parts = append(parts, strings.TrimSpace(text[start:i]))
			start = i + 1
		}
	}
	if quoted || depth != 0 {
		t.Fatalf("unclosed fixture syntax: %s", text)
	}
	return append(parts, strings.TrimSpace(text[start:]))
}

type splStringTruthReader struct {
	t        *testing.T
	tokens   []string
	at       int
	language string
}
type splStringRowTruth func(planRow) int

func splStringTruthTokens(t *testing.T, text string) []string {
	t.Helper()
	result := []string{}
	for i := 0; i < len(text); {
		if unicode.IsSpace(rune(text[i])) {
			i++
			continue
		}
		start := i
		if text[i] == '"' {
			i++
			for i < len(text) {
				if text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == '"' {
					i++
					break
				}
				i++
			}
		} else if strings.ContainsRune("()=!,", rune(text[i])) {
			i++
			if i < len(text) && text[i] == '=' {
				i++
			}
		} else {
			for i < len(text) && !unicode.IsSpace(rune(text[i])) && !strings.ContainsRune("()=!,", rune(text[i])) {
				i++
			}
		}
		if i > len(text) {
			t.Fatal("fixture string escape was not closed")
		}
		result = append(result, text[start:i])
	}
	return result
}
func (p *splStringTruthReader) take(token string) bool {
	if p.at < len(p.tokens) && strings.EqualFold(p.tokens[p.at], token) {
		p.at++
		return true
	}
	return false
}
func (p *splStringTruthReader) expression() splStringRowTruth {
	left := p.conjunction()
	for p.take("or") {
		a, b := left, p.conjunction()
		left = func(row planRow) int {
			x, y := a(row), b(row)
			if x == 1 || y == 1 {
				return 1
			}
			if x < 0 || y < 0 {
				return -1
			}
			return 0
		}
	}
	return left
}
func (p *splStringTruthReader) conjunction() splStringRowTruth {
	left := p.atom()
	for p.take("and") {
		a, b := left, p.atom()
		left = func(row planRow) int {
			x, y := a(row), b(row)
			if x == 0 || y == 0 {
				return 0
			}
			if x < 0 || y < 0 {
				return -1
			}
			return 1
		}
	}
	return left
}
func (p *splStringTruthReader) atom() splStringRowTruth {
	if p.take("not") {
		child := p.atom()
		return func(row planRow) int {
			x := child(row)
			if x < 0 {
				return x
			}
			return 1 - x
		}
	}
	if p.take("(") {
		child := p.expression()
		if !p.take(")") {
			p.t.Fatal("missing fixture )")
		}
		return child
	}
	if p.take("true") {
		return func(planRow) int { return 1 }
	}
	if p.take("false") {
		return func(planRow) int { return 0 }
	}
	if p.at >= len(p.tokens) {
		p.t.Fatal("missing fixture predicate")
	}
	field := p.tokens[p.at]
	p.at++
	if strings.EqualFold(field, "isnull") || strings.EqualFold(field, "isnotnull") {
		if !p.take("(") || p.at >= len(p.tokens) {
			p.t.Fatal("missing fixture null argument")
		}
		name := p.tokens[p.at]
		p.at++
		if !p.take(")") {
			p.t.Fatal("missing fixture null )")
		}
		return func(row planRow) int {
			v := row[name] == nil
			if strings.EqualFold(field, "isnotnull") {
				v = !v
			}
			if v {
				return 1
			}
			return 0
		}
	}
	if p.at+1 >= len(p.tokens) {
		p.t.Fatal("missing fixture comparison")
	}
	op, right := p.tokens[p.at], p.tokens[p.at+1]
	p.at += 2
	if op != "=" && op != "==" && op != "!=" {
		p.t.Fatalf("unsupported fixture comparison %s", op)
	}
	return func(row planRow) int {
		var rhs any = right
		if strings.HasPrefix(right, "\"") {
			var err error
			rhs, err = strconv.Unquote(right)
			if err != nil {
				p.t.Fatal(err)
			}
		} else if n, err := strconv.ParseFloat(right, 64); err == nil {
			rhs = n
		} else {
			rhs = row[right]
		}
		lhs := row[field]
		if p.language == "spl" && (lhs == nil || rhs == nil) {
			return -1
		}
		if lhs == nil && rhs == nil {
			return -1
		}
		equal := reflect.DeepEqual(lhs, rhs)
		if op == "!=" {
			equal = !equal
		}
		if equal {
			return 1
		}
		return 0
	}
}
