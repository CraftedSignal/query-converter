package fql

import (
	"regexp"
	"strings"

	parser "github.com/craftedsignal/fql-parser"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var rowCount = regexp.MustCompile(`^[0-9]+$`)

// readPipe reads one pipe step; tokens[0] is the pipe. The step's span holds
// the pipe, because FQL has no step separator that accounting would skip.
func readPipe(src string, tokens []token) plan.Stage {
	span := spanOf(tokens)
	if len(tokens) < 2 {
		return unreadable(span, src[span.Start:span.End])
	}
	rest := tokens[1:]
	text := src[rest[0].start:span.End]
	name := rest[0]
	args, ok := pipeArgs(src, rest[1:])
	if name.kind != tokWord || !ok {
		return unreadable(span, text)
	}
	switch name.text {
	case "limit":
		if rowCount.MatchString(args) {
			return &plan.Limit{Span: span, N: args}
		}
	case "sort":
		if keys := sortKeys(args); keys != nil {
			return &plan.Sort{Span: span, Keys: keys}
		}
	}
	return &plan.Opaque{Span: span, Lang: plan.FQL, Text: text, Reason: plan.NotMapped, What: strings.ToLower(name.text)}
}

// pipeArgs returns the text of "(args)" or of bare arguments. ok is false when
// something follows the closing bracket or the brackets do not match.
func pipeArgs(src string, tokens []token) (string, bool) {
	if len(tokens) == 0 {
		return "", true
	}
	last := len(tokens) - 1
	for _, t := range tokens {
		if t.kind == tokStray || t.kind == tokBad {
			return "", false
		}
	}
	if tokens[0].text != "(" {
		return src[tokens[0].start:tokens[last].end], true
	}
	depth := 0
	for i, t := range tokens {
		switch t.text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 && i != last {
				return "", false
			}
		}
	}
	if depth != 0 {
		return "", false
	}
	return strings.TrimSpace(src[tokens[0].end:tokens[last].start]), true
}

// sortKeys reads the documented sort specification (property.direction or
// property|direction, comma separated). It is nil for anything else, also a
// key without a direction: FQL does not fix a default.
func sortKeys(args string) []plan.SortKey {
	parts := strings.Split(args, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	spec, err := parser.ParseSortSpecification(strings.Join(parts, ","))
	if err != nil || spec.Prefixed {
		return nil
	}
	keys := make([]plan.SortKey, len(spec.Keys))
	for i, key := range spec.Keys {
		keys[i] = plan.SortKey{Value: &plan.Field{Name: key.Property}, Desc: key.Direction == parser.SortDescending}
	}
	return keys
}
