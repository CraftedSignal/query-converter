package converter

import (
	"fmt"
	"slices"
	"strings"
)

// A null flag separates the replacement key from every real key value. The
// copied key leaves original aggregate arguments intact, including a metric
// whose input is also a grouping field.
type groupKeyEncoding struct{ field, flag, key string }

func groupKeyEncodings(stage queryStage) []groupKeyEncoding {
	used := map[string]bool{}
	for _, field := range stage.fields {
		used[strings.ToLower(field)] = true
	}
	for _, a := range stage.aggregates {
		used[strings.ToLower(a.field)] = true
		used[strings.ToLower(a.column)] = true
	}
	result := []groupKeyEncoding{}
	candidate := 1
	for _, field := range stage.fields {
		for {
			flag, key := fmt.Sprintf("__qc_group_null_%d", candidate), fmt.Sprintf("__qc_group_key_%d", candidate)
			candidate++
			if used[flag] || used[key] {
				continue
			}
			used[flag], used[key] = true, true
			result = append(result, groupKeyEncoding{field, flag, key})
			break
		}
	}
	return result
}
func emitAggregateStage(stage queryStage, language string) string {
	var out strings.Builder
	fields := slices.Clone(stage.fields)
	encodings := []groupKeyEncoding{}
	if len(fields) > 0 && language == "kql" && stage.groupNullPolicy == "drop" {
		guards := []string{}
		for _, field := range fields {
			guards = append(guards, "isnotnull("+quotedField(field, language)+")")
		}
		guard := strings.Join(guards, " and ")
		if len(guards) > 1 {
			guard = "(" + guard + ")"
		}
		out.WriteString(" | where " + guard)
	}
	if len(fields) > 0 && language == "spl" && stage.groupNullPolicy == "retain" {
		encodings = groupKeyEncodings(stage)
		fields = nil
		for _, e := range encodings {
			field, flag, key := quotedField(e.field, language), quotedField(e.flag, language), quotedField(e.key, language)
			out.WriteString(" | eval " + flag + "=if(isnull(" + field + "), 1, 0), " + key + "=coalesce(" + field + ", \"\")")
			fields = append(fields, e.flag, e.key)
		}
	}
	terms := []string{}
	for _, a := range stage.aggregates {
		terms = append(terms, aggregateText(a, language))
	}
	command, separator := "summarize", ", "
	if language == "spl" {
		command, separator = "stats", " "
	}
	out.WriteString(" | " + command + " " + strings.Join(terms, separator))
	if len(fields) > 0 {
		names := []string{}
		for _, field := range fields {
			names = append(names, quotedField(field, language))
		}
		out.WriteString(" by " + strings.Join(names, ", "))
	}
	if language == "spl" {
		for _, a := range stage.aggregates {
			if a.function == "sum" && a.empty == "zero" {
				field := quotedField(a.column, language)
				out.WriteString(" | eval " + field + "=coalesce(" + field + ", 0)")
			}
		}
	}
	if len(encodings) > 0 {
		helpers := []string{}
		for _, e := range encodings {
			field, flag, key := quotedField(e.field, language), quotedField(e.flag, language), quotedField(e.key, language)
			out.WriteString(" | eval " + field + "=if(" + flag + " == 1, null(), " + key + ")")
			helpers = append(helpers, flag, key)
		}
		out.WriteString(" | fields - " + strings.Join(helpers, " "))
	}
	return out.String()
}

// The native binding owns the complete expression text. This bounded grammar
// recognizes only null-group encoding/restoration, never arbitrary eval code.
func parseGroupingScalar(text string) (*scalarExpr, bool) {
	p := scalarParser{text: text, language: "spl"}
	p.next()
	x := readGroupingScalar(&p, 0)
	return x, !p.failed && p.token == "" && x != nil
}
func readGroupingScalar(p *scalarParser, depth int) *scalarExpr {
	if depth > 8 {
		p.failed = true
		return nil
	}
	token, value := p.token, p.value
	p.next()
	var x *scalarExpr
	switch token {
	case "number", "string":
		x = &scalarExpr{kind: token, text: value}
	case "field", "flat-field":
		x = &scalarExpr{kind: "field", text: value}
		if token == "field" && p.token == "(" {
			if value != "if" && value != "isnull" && value != "null" && value != "coalesce" {
				p.failed = true
				return nil
			}
			p.next()
			args := []*scalarExpr{}
			if p.token != ")" {
				for {
					args = append(args, readGroupingScalar(p, depth+1))
					if p.token != "," {
						break
					}
					p.next()
				}
			}
			if p.token != ")" {
				p.failed = true
				return nil
			}
			p.next()
			x = &scalarExpr{kind: "call", text: value, args: args}
		}
	case "(":
		x = readGroupingScalar(p, depth+1)
		if p.token != ")" {
			p.failed = true
			return nil
		}
		p.next()
	default:
		p.failed = true
		return nil
	}
	if p.token == "==" {
		p.next()
		right := readGroupingScalar(p, depth+1)
		x = &scalarExpr{kind: "binary", text: "==", args: []*scalarExpr{x, right}}
	}
	return x
}
func groupingNumber(x *scalarExpr, value string) bool {
	if x == nil || x.kind != "number" {
		return false
	}
	a, aok := decimalKey(x.text)
	b, bok := decimalKey(value)
	return aok && bok && a == b
}
func groupingField(x *scalarExpr) bool {
	return x != nil && x.kind == "field" && fieldName.MatchString(x.text)
}
func groupingBindingStage(bindings []valueBinding) (queryStage, bool) {
	for _, b := range bindings {
		if b.kind != "assignment" || !fieldName.MatchString(b.field) {
			return queryStage{}, false
		}
	}
	if len(bindings) == 2 {
		flag, ok := parseGroupingScalar(bindings[0].expression)
		if !ok || !scalarCall(flag, "if", 3) || !scalarCall(flag.args[0], "isnull", 1) || !groupingField(flag.args[0].args[0]) || !groupingNumber(flag.args[1], "1") || !groupingNumber(flag.args[2], "0") {
			return queryStage{}, false
		}
		field := flag.args[0].args[0].text
		key, ok := parseGroupingScalar(bindings[1].expression)
		if !ok || !scalarCall(key, "coalesce", 2) || !groupingField(key.args[0]) || key.args[0].text != field || key.args[1] == nil || key.args[1].kind != "string" || key.args[1].text != "" || bindings[0].field == bindings[1].field || bindings[0].field == field || bindings[1].field == field {
			return queryStage{}, false
		}
		return queryStage{kind: "group-key-encode", fields: []string{field, bindings[0].field, bindings[1].field}}, true
	}
	if len(bindings) == 1 {
		x, ok := parseGroupingScalar(bindings[0].expression)
		if !ok || !scalarCall(x, "if", 3) || x.args[0] == nil || x.args[0].kind != "binary" || x.args[0].text != "==" || len(x.args[0].args) != 2 || !groupingField(x.args[0].args[0]) || !groupingNumber(x.args[0].args[1], "1") || !scalarCall(x.args[1], "null", 0) || !groupingField(x.args[2]) {
			return queryStage{}, false
		}
		return queryStage{kind: "group-key-restore", fields: []string{bindings[0].field, x.args[0].args[0].text, x.args[2].text}}, true
	}
	return queryStage{}, false
}
func normalizeGroupingPolicies(stages []queryStage) []queryStage {
	result := []queryStage{}
	for i := 0; i < len(stages); {
		if stage, end, ok := foldGroupingEnvelope(stages, i); ok {
			result = append(result, stage)
			i = end
			continue
		}
		stage := stages[i]
		i++
		if stage.kind == "aggregate" && len(stage.fields) > 0 && len(result) > 0 && result[len(result)-1].kind == "filter" {
			index := len(result) - 1
			if rest, ok := extractGroupNullGuards(result[index].expression, stage.fields); ok {
				stage.fieldAccesses = append(slices.Clone(stage.fieldAccesses), result[index].fieldAccesses...)
				stage.groupNullPolicy = "drop"
				if rest == nil {
					result = result[:index]
				} else {
					result[index].expression = rest
				}
			}
		}
		result = append(result, stage)
	}
	return result
}
func foldGroupingEnvelope(stages []queryStage, start int) (queryStage, int, bool) {
	failure := func() (queryStage, int, bool) { return queryStage{}, start, false }
	if stages[start].kind != "group-key-encode" {
		return failure()
	}
	encodings := []groupKeyEncoding{}
	i := start
	for i < len(stages) && stages[i].kind == "group-key-encode" {
		fields := stages[i].fields
		if len(fields) != 3 {
			return failure()
		}
		encodings = append(encodings, groupKeyEncoding{fields[0], fields[1], fields[2]})
		i++
	}
	if i >= len(stages) || stages[i].kind != "aggregate" || stages[i].groupNullPolicy != "drop" {
		return failure()
	}
	aggregate := stages[i]
	i++
	fields, helpers, logical := []string{}, []string{}, []string{}
	used := map[string]bool{}
	for _, e := range encodings {
		for _, field := range []string{e.field, e.flag, e.key} {
			if used[field] {
				return failure()
			}
			used[field] = true
		}
		fields = append(fields, e.flag, e.key)
		helpers = append(helpers, e.flag, e.key)
		logical = append(logical, e.field)
	}
	if !slices.Equal(aggregate.fields, fields) {
		return failure()
	}
	for _, a := range aggregate.aggregates {
		if slices.Contains(helpers, a.field) || slices.Contains(helpers, a.column) || slices.Contains(logical, a.column) {
			return failure()
		}
	}
	for _, e := range encodings {
		if i >= len(stages) || stages[i].kind != "group-key-restore" || !slices.Equal(stages[i].fields, []string{e.field, e.flag, e.key}) {
			return failure()
		}
		i++
	}
	if i >= len(stages) || stages[i].kind != "drop" || !slices.Equal(stages[i].fields, helpers) {
		return failure()
	}
	aggregate.fields, aggregate.groupNullPolicy = logical, "retain"
	return aggregate, i + 1, true
}
func extractGroupNullGuards(f *filter, fields []string) (*filter, bool) {
	covered := map[string]bool{}
	var strip func(*filter) *filter
	strip = func(f *filter) *filter {
		if f != nil && f.op == "not" && len(f.children) == 1 && f.children[0] != nil && f.children[0].op == "isnull" && slices.Contains(fields, f.children[0].field) {
			covered[f.children[0].field] = true
			return nil
		}
		if f == nil || f.op != "and" {
			return f
		}
		children := []*filter{}
		for _, child := range f.children {
			if rest := strip(child); rest != nil {
				children = append(children, rest)
			}
		}
		if len(children) == 0 {
			return nil
		}
		if len(children) == 1 {
			return children[0]
		}
		return group("and", children...)
	}
	rest := strip(f)
	for _, field := range fields {
		if !covered[field] {
			return f, false
		}
	}
	return rest, true
}
