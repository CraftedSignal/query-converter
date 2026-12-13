package converter

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Query string grammars do not all decode JSON's HTML/Unicode escapes.
// Controls are excluded by validateFilter; escape only the delimiters needed
// by these double-quoted query strings and preserve other Unicode verbatim.
func quoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func quotedYAML(s string) string {
	var output strings.Builder
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	return strings.TrimSuffix(output.String(), "\n")
}

// LEQL's quoted operand contract strips delimiters without decoding escapes.
// Use a delimiter absent from the value. Refuse values requiring ambiguous
// escape forms rather than emitting an altered literal or guessing semantics.
func quotedLEQL(s string) (string, bool) {
	backslashes := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		backslashes++
	}
	if backslashes%2 != 0 {
		return "", false
	}
	for _, delimiter := range []string{`"`, `'`} {
		if !strings.Contains(s, delimiter) {
			return delimiter + s + delimiter, true
		}
	}
	return "", false
}

func emit(f *filter, language string) string {
	if language == "sigma" {
		var selections strings.Builder
		n := 0
		var expression func(*filter) string
		expression = func(f *filter) string {
			if f.op == "eq" {
				name := fmt.Sprintf("s%d", n)
				n++
				field, value := f.field, f.value
				if f.kind == "string" {
					field += "|cased"
					value = quotedYAML(value)
				}
				fmt.Fprintf(&selections, "  %s:\n    %s: %s\n", name, field, value)
				return name
			}
			parts := make([]string, 0, len(f.children))
			for _, c := range f.children {
				parts = append(parts, expression(c))
			}
			return "(" + strings.Join(parts, " "+f.op+" ") + ")"
		}
		condition := expression(f)
		return "title: Converted filter\nlogsource: {}\ndetection:\n" + selections.String() + "  condition: " + condition + "\n"
	}
	var expression func(*filter) string
	expression = func(f *filter) string {
		if f.op == "eq" {
			value := f.value
			if f.kind == "string" {
				value = quoted(value)
			}
			switch language {
			case "fql":
				if f.kind == "string" {
					value = "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(f.value) + "'"
				}
				return f.field + ":" + value
			case "leql":
				if f.kind == "string" {
					value, _ = quotedLEQL(f.value)
				}
				return f.field + " = " + value
			case "spl":
				return f.field + " = " + value
			default:
				return f.field + " == " + value
			}
		}
		join := " " + f.op + " "
		if language == "spl" || language == "leql" {
			join = strings.ToUpper(join)
		}
		if language == "fql" {
			if f.op == "and" {
				join = "+"
			} else {
				join = ","
			}
		}
		parts := make([]string, 0, len(f.children))
		for _, c := range f.children {
			parts = append(parts, expression(c))
		}
		return "(" + strings.Join(parts, join) + ")"
	}
	text := expression(f)
	switch language {
	case "eql":
		return "any where " + text
	case "kql":
		return "Source | where " + text
	case "spl":
		return "| where " + text
	case "leql":
		return "where(" + text + ")"
	default:
		return text
	}
}
