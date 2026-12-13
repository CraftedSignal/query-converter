package converter

import (
	"encoding/json"
	"fmt"
	"strings"
)

func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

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
					value = quoted(value)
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
			case "spl", "leql":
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
