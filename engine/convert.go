package converter

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxSourceBytes = 16 * 1024
const maxLeaves = 128
const maxDepth = 12

//go:embed versions.json
var versionJSON []byte

func versions() map[string]string {
	v := map[string]string{}
	_ = json.Unmarshal(versionJSON, &v)
	return v
}

func diagnostic(code, message string) []Diagnostic {
	return []Diagnostic{{Severity: "error", Code: code, Message: message}}
}

func knownLanguage(language string) bool {
	switch language {
	case "sigma", "kql", "eql", "spl", "fql", "leql":
		return true
	}
	return false
}

// Convert never returns a best-effort or partial translation. Success carries
// an explicit schema/domain caveat and is therefore represented as a warning.
func Convert(request Request) (response Response) {
	response = Response{ID: request.ID, Status: "error", Diagnostics: []Diagnostic{}, Versions: versions()}
	defer func() {
		if recover() != nil {
			response.Output = ""
			response.Reportable = false
			response.Status = "error"
			response.Diagnostics = diagnostic("engine-failure", "Conversion could not finish safely. Nothing was translated.")
		}
	}()
	if !knownLanguage(request.Source) || !knownLanguage(request.Target) {
		response.Diagnostics = diagnostic("invalid-language", "Choose a supported source and target language.")
		return
	}
	if strings.TrimSpace(request.Query) == "" {
		response.Status = "empty"
		return
	}
	if d := preflight(request.Source, request.Query); len(d) != 0 {
		response.Diagnostics = d
		if d[0].Code == "incomplete-source" {
			response.Status = "incomplete"
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	parsed := parseSource(ctx, request.Source, request.Query)
	if !parsed.complete {
		response.Status, response.Diagnostics = parseStatus(parsed)
		return
	}
	if !withinFilterBudget(parsed.expression, 0, new(int)) {
		response.Diagnostics = diagnostic("resource-limit", "The source exceeds the converter complexity budget.")
		return
	}
	response.Reportable = true
	if parsed.unsupported != "" {
		response.Status = "unsupported"
		response.Diagnostics = diagnostic("unsupported-semantics", parsed.unsupported)
		return
	}
	if err := validateFilter(parsed.expression, request.Target, 0, new(int)); err != nil {
		response.Status = "unsupported"
		response.Diagnostics = diagnostic("unsupported-semantics", err.Error())
		var resource resourceError
		if errors.As(err, &resource) {
			response.Status, response.Reportable = "error", false
			response.Diagnostics = diagnostic("resource-limit", err.Error())
		}
		return
	}
	output := emit(parsed.expression, request.Target)
	if len(output) > MaxSourceBytes {
		response.Diagnostics = diagnostic("resource-limit", "The translated filter exceeds the output budget.")
		response.Reportable = false
		return
	}
	// Validate both syntax and authoritative typed shape. Parser acceptance alone
	// cannot detect a target that interpreted a quoted literal as an expression.
	target := parseSource(ctx, request.Target, output)
	if target.resource || ctx.Err() != nil {
		response.Reportable = false
		response.Diagnostics = diagnostic("resource-limit", "Target validation reached a resource or time limit. Shorten the query.")
		return
	}
	if !target.complete || target.unsupported != "" || !sameFilter(parsed.expression, target.expression) {
		response.Diagnostics = diagnostic("target-validation", "The target parser could not verify a faithful translation. No output is shown.")
		return
	}
	response.Status, response.Output, response.Reportable = "warning", output, false
	response.Diagnostics = []Diagnostic{{Severity: "warning", Code: "schema-assumptions", Message: "Assumes present, non-null scalar fields with matching types and case-sensitive equality. Verify field names and behavior in your target SIEM."}}
	mapping := ""
	switch request.Target {
	case "kql":
		mapping = "Replace the placeholder table Source with your target table; only the filter is translated."
	case "sigma":
		mapping = "Set the empty logsource to match your target data source; only the filter is translated."
	default:
		if request.Source == "kql" || request.Source == "sigma" {
			mapping = "Only the filter is translated. Select the matching data source in your target SIEM."
		}
	}
	if mapping != "" {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "data-source-mapping", Message: mapping})
	}
	return
}

// CheckCompleteness is shared with the report collector. It returns true only
// when a bounded nonempty input passes conservative draft checks and the real
// source parser supplies no recovery/error/incomplete marker. It does not imply
// that this converter supports the source semantics.
func CheckCompleteness(source string, query string) (complete bool, diagnostics []Diagnostic) {
	defer func() {
		if recover() != nil {
			complete = false
			diagnostics = diagnostic("engine-failure", "The source parser could not confirm completeness.")
		}
	}()
	if !knownLanguage(source) {
		return false, diagnostic("invalid-language", "Unknown source language.")
	}
	if strings.TrimSpace(query) == "" {
		return false, diagnostic("empty-source", "An empty query is not reportable.")
	}
	if d := preflight(source, query); len(d) != 0 {
		return false, d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	p := parseSource(ctx, source, query)
	if !p.complete {
		_, d := parseStatus(p)
		return false, d
	}
	if !withinFilterBudget(p.expression, 0, new(int)) {
		return false, diagnostic("resource-limit", "The source exceeds the converter complexity budget.")
	}
	return true, []Diagnostic{}
}

func parseStatus(p parsedSource) (string, []Diagnostic) {
	if p.resource {
		return "error", diagnostic("resource-limit", "The source parser reached a resource or time limit. Shorten the query.")
	}
	return "incomplete", diagnostic("incomplete-source", "The source parser could not confirm a complete query. Finish or correct the source before reporting.")
}

var trailingOperator = regexp.MustCompile(`(?i)(?:\b(?:and|or|not|where|by|as)|[=!:<>+~|,])\s*$`)

func preflight(language, query string) []Diagnostic {
	if !utf8.ValidString(query) {
		return diagnostic("invalid-utf8", "Source must be valid UTF-8.")
	}
	if len(query) > MaxSourceBytes {
		return diagnostic("resource-limit", "Source exceeds the 16 KiB UTF-8 limit.")
	}
	stack := []byte{}
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			if c == '\\' && quote != '`' {
				i++
				continue
			}
			if c == quote {
				if i+1 < len(query) && query[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if (language == "sigma" && c == '#') || ((language == "eql" || language == "kql") && c == '/' && i+1 < len(query) && query[i+1] == '/') {
			for i < len(query) && query[i] != '\n' {
				i++
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		switch c {
		case '(', '[', '{':
			stack = append(stack, c)
			if len(stack) > maxDepth {
				return diagnostic("resource-limit", "Source nesting exceeds the converter budget.")
			}
		case ')', ']', '}':
			if len(stack) == 0 {
				return diagnostic("incomplete-source", "Source has an unmatched closing delimiter.")
			}
			a := stack[len(stack)-1]
			if (a == '(' && c != ')') || (a == '[' && c != ']') || (a == '{' && c != '}') {
				return diagnostic("incomplete-source", "Source delimiters do not match.")
			}
			stack = stack[:len(stack)-1]
		}
	}
	if quote != 0 || len(stack) != 0 || trailingOperator.MatchString(strings.TrimSpace(query)) {
		return diagnostic("incomplete-source", "Source appears unfinished; close quotes/groups and complete the final expression.")
	}
	return nil
}

type filter struct {
	op                 string
	children           []*filter
	field, kind, value string
}

type parsedSource struct {
	complete, resource bool
	expression         *filter
	unsupported        string
}

func result(incomplete bool, errors []string, expression *filter, unsupported string) parsedSource {
	p := parsedSource{complete: !incomplete && len(errors) == 0, expression: expression, unsupported: unsupported}
	for _, e := range errors {
		e = strings.ToLower(e)
		if strings.Contains(e, "limit") || strings.Contains(e, "budget") || strings.Contains(e, "timeout") || strings.Contains(e, "deadline") || strings.Contains(e, "cancel") {
			p.resource = true
		}
	}
	return p
}

func group(op string, children ...*filter) *filter {
	if op == "group" && len(children) == 1 {
		return children[0]
	}
	return &filter{op: op, children: children}
}

var fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
var integer = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)$`)

type resourceError string

func (e resourceError) Error() string { return string(e) }

func withinFilterBudget(f *filter, depth int, leaves *int) bool {
	if f == nil {
		return true
	}
	if depth > maxDepth {
		return false
	}
	if len(f.children) == 0 {
		*leaves++
		return *leaves <= maxLeaves
	}
	for _, c := range f.children {
		if !withinFilterBudget(c, depth+1, leaves) {
			return false
		}
	}
	return true
}

func validateFilter(f *filter, target string, depth int, leaves *int) error {
	if f == nil {
		return fmt.Errorf("This source does not contain a complete supported filter expression.")
	}
	if depth > maxDepth {
		return resourceError("The filter exceeds the converter nesting budget.")
	}
	if f.op == "and" || f.op == "or" {
		if len(f.children) < 2 {
			return fmt.Errorf("The source Boolean expression is not fully represented.")
		}
		for _, c := range f.children {
			if err := validateFilter(c, target, depth+1, leaves); err != nil {
				return err
			}
		}
		return nil
	}
	if f.op != "eq" {
		if f.op == "unsupported" {
			return fmt.Errorf("%s", f.value)
		}
		return fmt.Errorf("Only positive equality with grouped AND/OR is supported; negation, inequality and other operators need different null/missing-value behavior.")
	}
	*leaves++
	if *leaves > maxLeaves {
		return resourceError("The filter exceeds the converter leaf budget.")
	}
	if !fieldName.MatchString(f.field) {
		return fmt.Errorf("Only plain field names and dotted paths are supported; map quoted, optional or computed fields explicitly.")
	}
	switch f.kind {
	case "string":
		// Restrict wildcard-sensitive targets rather than guess their escaping.
		if strings.ContainsFunc(f.value, unicode.IsControl) {
			return fmt.Errorf("Control characters in string literals are outside the portable subset.")
		}
		if target == "leql" {
			if _, ok := quotedLEQL(f.value); !ok {
				return fmt.Errorf("This string cannot be represented safely with the supported LEQL quote forms.")
			}
		}
		if (target == "fql" || target == "sigma") && strings.ContainsAny(f.value, "*?\\") {
			return fmt.Errorf("Wildcard or backslash literals are outside the portable subset for this target.")
		}
	case "number":
		n, err := strconv.ParseInt(f.value, 10, 64)
		if !integer.MatchString(f.value) || err != nil || n < -9007199254740991 || n > 9007199254740991 {
			return fmt.Errorf("Only exactly representable base-10 integers within ±9007199254740991 are supported.")
		}
	case "bool":
		if target == "leql" || target == "spl" {
			return fmt.Errorf("This target does not preserve a native Boolean literal in the supported filter subset.")
		}
		if f.value != "true" && f.value != "false" {
			return fmt.Errorf("Unknown Boolean literal.")
		}
	default:
		return fmt.Errorf("Null, lists, field references, typed/computed operands and unknown literal kinds are outside the portable subset.")
	}
	return nil
}

func sameFilter(a, b *filter) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.op != b.op || a.field != b.field || a.kind != b.kind || a.value != b.value || len(a.children) != len(b.children) {
		return false
	}
	for i := range a.children {
		if !sameFilter(a.children[i], b.children[i]) {
			return false
		}
	}
	return true
}
