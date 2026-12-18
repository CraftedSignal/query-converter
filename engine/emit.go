package converter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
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

func isSPLBooleanKeyword(field string) bool {
	switch strings.ToLower(field) {
	case "and", "or", "not", "in":
		return true
	}
	return false
}

func quotedField(field, language string) string {
	if fieldName.MatchString(field) && !((language == "spl" || language == "kql") && strings.Contains(field, ".")) && !(language == "kql" && kqlReservedFields[strings.ToLower(field)]) && !(language == "spl" && isSPLBooleanKeyword(field)) {
		return field
	}
	switch language {
	case "kql":
		return "[" + quoted(field) + "]"
	case "spl":
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(field) + "'"
	case "eql":
		return "`" + strings.ReplaceAll(field, "`", "``") + "`"
	case "leql":
		v, _ := quotedLEQL(field)
		return v
	default:
		return field
	}
}

func literal(f *filter, language string) string {
	if f.kind == "field" {
		return quotedField(f.value, language)
	}
	if f.kind == "number" {
		return numericLiteralFor(f.value, language)
	}
	if f.kind == "bool" {
		if language == "spl" {
			return f.value + "()"
		}
		return f.value
	}
	if language == "fql" {
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(f.value) + "'"
	}
	if language == "leql" {
		v, _ := quotedLEQL(f.value)
		return v
	}
	return quoted(f.value)
}

func globText(tokens []matchToken) string {
	tokens = normalizePattern(tokens)
	var out strings.Builder
	for _, p := range tokens {
		switch p.kind {
		case "star":
			out.WriteByte('*')
		case "any":
			out.WriteByte('?')
		default:
			for _, r := range p.text {
				if strings.ContainsRune(`*?\`, r) {
					out.WriteByte('\\')
				}
				out.WriteRune(r)
			}
		}
	}
	return out.String()
}

func emitPlainFilter(f *filter, language string) string {
	if f.op == "not" {
		keyword := "NOT"
		if language == "eql" || language == "kql" || language == "fql" {
			keyword = "not"
		}
		return keyword + " (" + emitPlainFilter(f.children[0], language) + ")"
	}
	if f.op == "and" || f.op == "or" {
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
		parts := []string{}
		for _, c := range f.children {
			parts = append(parts, emitPlainFilter(c, language))
		}
		return "(" + strings.Join(parts, join) + ")"
	}
	if f.op == "constant" {
		if language == "spl" {
			return f.value + "()"
		}
		return f.value
	}
	field := quotedField(f.field, language)
	if f.op == "isnull" {
		switch language {
		case "eql":
			return "?" + field + " == null"
		default:
			return "isnull(" + field + ")"
		}
	}
	if f.op == "glob" {
		pattern := regexForPattern(f.pattern, f.ci)
		switch language {
		case "spl":
			return "match(" + field + ", " + quoted(pattern) + ")"
		case "kql":
			return field + " matches regex " + quoted(pattern)
		case "eql":
			op := "like"
			if f.ci {
				op = "like~"
			}
			return field + " " + op + " " + quoted(globText(f.pattern))
		case "leql":
			return field + " =~ /" + strings.ReplaceAll(pattern, "/", `\/`) + "/"
		case "fql":
			op := ":*"
			if f.ci {
				op = ":~*"
			}
			return field + op + "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(globText(f.pattern)) + "'"
		}
	}
	value := literal(f, language)
	op := map[string]string{"eq": "==", "ne": "!=", "gt": ">", "ge": ">=", "lt": "<", "le": "<="}[f.op]
	if language == "spl" || language == "leql" {
		if op == "==" {
			op = "="
		}
	}
	if f.ci && f.kind == "string" {
		switch language {
		case "kql":
			if f.op == "eq" {
				op = "=~"
			} else if f.op == "ne" {
				op = "!~"
			}
		case "eql":
			if f.op == "eq" {
				return field + " in~ (" + value + ")"
			}
			if f.op == "ne" {
				return "not (" + field + " in~ (" + value + "))"
			}
		case "leql":
			value = "nocase(" + value + ")"
		case "spl":
			pattern := regexForPattern([]matchToken{{kind: "literal", text: f.value}}, true)
			if f.op == "eq" {
				return "match(" + field + ", " + quoted(pattern) + ")"
			}
			if f.op == "ne" {
				return "NOT (match(" + field + ", " + quoted(pattern) + "))"
			}
		}
	}
	if language == "fql" {
		if f.op == "eq" {
			if f.kind == "string" {
				return field + ":" + "[" + value + "]"
			}
			return field + ":" + value
		}
		if f.op == "ne" {
			return field + ":!" + value
		}
		return field + ":" + op + value
	}
	if f.kind == "field" && language == "leql" {
		if f.op == "eq" {
			op = "=="
		} else if f.op == "ne" {
			op = "!=="
		}
	}
	return field + " " + op + " " + value
}

var regexpSigmaKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.|]*$`)

func emitSigma(f *filter) string {
	var selections strings.Builder
	n := 0
	var expression func(*filter) string
	expression = func(f *filter) string {
		if f.op == "and" || f.op == "or" {
			parts := []string{}
			for _, c := range f.children {
				parts = append(parts, expression(c))
			}
			return "(" + strings.Join(parts, " "+f.op+" ") + ")"
		}
		if f.op == "not" {
			return "not (" + expression(f.children[0]) + ")"
		}
		// Combining neq with re does not retain the same public typed shape
		// in the pinned parser. Negate the complete exact regex selection.
		if f.op == "ne" && f.kind == "string" && strings.ContainsAny(f.value, `*?\`) {
			eq := *f
			eq.op = "eq"
			return "not (" + expression(&eq) + ")"
		}
		name := fmt.Sprintf("s%d", n)
		n++
		field, value := f.field, f.value
		if f.op == "isnull" {
			value = "null"
		} else if f.op == "glob" {
			field += "|re"
			value = quotedYAML(regexForPattern(f.pattern, f.ci))
		} else {
			modifier := map[string]string{"ne": "neq", "gt": "gt", "ge": "gte", "lt": "lt", "le": "lte"}[f.op]
			if modifier != "" {
				field += "|" + modifier
			}
			switch f.kind {
			case "field":
				field += "|fieldref"
				value = quotedYAML(value)
			case "string":
				if strings.ContainsAny(value, `*?\`) {
					field += "|re"
					value = quotedYAML(regexForPattern([]matchToken{{kind: "literal", text: value}}, f.ci))
				} else {
					if !f.ci {
						field += "|cased"
					}
					value = quotedYAML(value)
				}
			case "number":
				value = normalizeNumber(value)
			}
		}
		key := field
		if !regexpSigmaKey.MatchString(key) {
			key = quotedYAML(key)
		}
		fmt.Fprintf(&selections, "  %s:\n    %s: %s\n", name, key, value)
		return name
	}
	condition := expression(f)
	return "title: Converted filter\nlogsource: {}\ndetection:\n" + selections.String() + "  condition: " + condition + "\n"
}

func emitQuery(p parsedSource, language string) string {
	if language == "leql" {
		return emitLEQLProjection(p)
	}
	if language == "sigma" {
		return emitSigma(lowerFilterTruth(p.stages[0].expression, language))
	}
	var out strings.Builder
	switch language {
	case "spl":
		names := mappedSourceNames(p.selector, language)
		if len(names) == 1 {
			out.WriteString("search index=" + names[0])
		} else {
			out.WriteString("search (index=" + strings.Join(names, " OR index=") + ")")
		}
	case "kql":
		names := mappedSourceNames(p.selector, language)
		if len(names) > 1 {
			out.WriteString("union ")
		}
		out.WriteString(strings.Join(names, ", "))
	case "eql":
		out.WriteString("any where ")
		if p.stages[0].kind != "filter" {
			out.WriteString("true")
		}
	}
	for i, stage := range p.stages {
		switch stage.kind {
		case "filter":
			text := emitFilter(stage.expression, language)
			switch language {
			case "spl", "kql":
				out.WriteString(" | where " + text)
			case "eql":
				if i > 0 {
					out.WriteString(" | filter ")
				}
				out.WriteString(text)
			case "leql":
				out.WriteString("where(" + text + ")")
			case "fql":
				out.WriteString(text)
			}
		case "limit":
			switch language {
			case "spl", "eql":
				out.WriteString(" | head " + stage.count)
			case "kql":
				out.WriteString(" | take " + stage.count)
			case "leql":
				out.WriteString(" limit(" + stage.count + ")")
			}
		case "sort":
			out.WriteString(emitSortStage(p.stages[:i], stage, language))
		case "project":
			parts := []string{}
			for _, field := range stage.fields {
				parts = append(parts, quotedField(field, language))
			}
			if language == "spl" {
				out.WriteString(" | table " + strings.Join(parts, " "))
			} else {
				out.WriteString(" | project " + strings.Join(parts, ", "))
			}
		case "assign", "rename":
			if stage.assignmentPolicy == assignmentSnapshot && language == "spl" {
				out.WriteString(emitAssignmentSnapshot(stage))
				continue
			}
			parts := []string{}
			for _, assignment := range stage.assignments {
				field, value := quotedField(assignment.field, language), emitScalar(assignment.value, language)
				if stage.kind == "rename" && language == "spl" {
					parts = append(parts, value+" AS "+field)
				} else {
					parts = append(parts, field+"="+value)
				}
			}
			command := "extend"
			if stage.kind == "rename" {
				command = "project-rename"
			}
			if language == "spl" {
				command = "eval"
				if stage.kind == "rename" {
					command = "rename"
				}
			}
			separator := ", "
			if language == "spl" && stage.kind == "rename" {
				separator = " "
			}
			out.WriteString(" | " + command + " " + strings.Join(parts, separator))
		case "aggregate":
			out.WriteString(emitAggregateStage(stage, language))
		case "drop":
			fields := []string{}
			for _, field := range stage.fields {
				fields = append(fields, quotedField(field, language))
			}
			if language == "spl" {
				out.WriteString(" | fields - " + strings.Join(fields, " "))
			} else {
				out.WriteString(" | project-away " + strings.Join(fields, ", "))
			}
		case "union", "append":
			parts := []string{}
			for _, branch := range stage.branches {
				text := emitQuery(branch, language)
				if language == "spl" {
					parts = append(parts, "[ "+text+" ]")
				} else {
					parts = append(parts, "("+text+")")
				}
			}
			separator := ", "
			if language == "spl" {
				separator = " "
			}
			command := "union"
			if stage.kind == "append" && language == "spl" {
				command = "append"
			}
			out.WriteString(" | " + command + " " + strings.Join(parts, separator))
		case "join":
			right := stage.branches[0]
			if language == "spl" && stage.keepRightKeys {
				right.stages = slices.Clone(right.stages)
				for _, key := range stage.fields {
					right.stages = append(right.stages, queryStage{kind: "assign", assignments: []fieldAssignment{{field: key + "1", value: &scalarExpr{kind: "field", text: key}}}})
				}
			}
			keys := []string{}
			for _, key := range stage.fields {
				keys = append(keys, quotedField(key, language))
			}
			if language == "spl" {
				kind := stage.joinKind
				if kind == "leftouter" {
					kind = "left"
				}
				out.WriteString(" | join type=" + kind + " max=0 " + strings.Join(keys, ", ") + " [ " + emitQuery(right, language) + " ]")
			} else {
				out.WriteString(" | join kind=" + stage.joinKind + " (" + emitQuery(right, language) + ") on " + strings.Join(keys, ", "))
				if !stage.keepRightKeys {
					duplicates := []string{}
					for _, key := range stage.fields {
						duplicates = append(duplicates, quotedField(key+"1", language))
					}
					out.WriteString(" | project-away " + strings.Join(duplicates, ", "))
				}
			}
		}
		_ = i
	}
	return out.String()
}
