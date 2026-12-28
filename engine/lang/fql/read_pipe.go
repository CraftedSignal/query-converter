package fql

import (
	"regexp"
	"strings"

	parser "github.com/craftedsignal/fql-parser"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var rowCount = regexp.MustCompile(`^[0-9]+$`)

var window = regexp.MustCompile(`^[0-9]+(ms|s|m|h|d|w)$`)

// readPipe reads one pipe step; tokens[0] is the pipe, which is a separator
// and not part of the step.
func readPipe(src string, tokens []token) plan.Stage {
	if len(tokens) < 2 {
		// A pipe with no command between two steps.
		span := spanOf(tokens)
		return unreadable(span, src[span.Start:span.End])
	}
	rest := tokens[1:]
	span := spanOf(rest)
	text := src[span.Start:span.End]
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
	case "timerange":
		if window.MatchString(args) {
			return timeFilter(span, args)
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

// timeFilter reads "timerange(24h)": the event is not older than that.
func timeFilter(span plan.Span, duration string) *plan.Filter {
	ago := &plan.Call{Span: span, Fn: plan.FnAgo, Native: "timerange", Lang: plan.FQL, Args: []plan.Expr{&plan.Lit{Span: span, Kind: plan.Duration, Text: duration}}}
	return &plan.Filter{Span: span, Cond: &plan.Cmp{Span: span, Op: plan.Ge, L: &plan.EventTime{Span: span}, R: ago}}
}
