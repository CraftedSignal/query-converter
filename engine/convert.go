package converter

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const MaxSourceBytes = 1 << 20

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

// inputRefusal answers a request that is turned away before any parsing: an
// unknown language, no query, or text that fails preflight (encoding, size,
// brackets and quotes that do not close). refused is false when the request
// can go on; the answer is then the empty error answer every engine starts
// from.
func inputRefusal(request Request) (response Response, refused bool) {
	response = Response{ID: request.ID, Status: "error", Diagnostics: []Diagnostic{}, Versions: versions()}
	if !knownLanguage(request.Source) || !knownLanguage(request.Target) {
		response.Diagnostics = diagnostic("invalid-language", "Choose a supported source and target language.")
		return response, true
	}
	if strings.TrimSpace(request.Query) == "" {
		response.Status = "empty"
		return response, true
	}
	if d := preflight(request.Source, request.Query); len(d) != 0 {
		response.Diagnostics = d
		if d[0].Code == "incomplete-source" {
			response.Status = "incomplete"
		}
		return response, true
	}
	return response, false
}

// convertProven is the proven subset, the engine that answered before the
// total translation did: it never returns a best-effort or partial
// translation. Success carries an explicit schema/domain caveat and is
// therefore represented as a warning. A native-complete same-language request
// preserves its exact source instead. It answers only a ConvertWith with
// ProvenFirst, where what it refuses goes to the total translation (see
// dispatch.go).
func convertProven(request Request) (response Response) {
	response = Response{ID: request.ID, Status: "error", Diagnostics: []Diagnostic{}, Versions: versions()}
	defer func() {
		if failure := recover(); failure != nil {
			response.Output = ""
			response.Reportable = false
			response.Status = "error"
			if limit, ok := failure.(*conversionResourceError); ok {
				response.Diagnostics = diagnostic("resource-limit", limit.Error())
				return
			}
			response.Diagnostics = diagnostic("engine-failure", "Conversion could not finish safely. Nothing was translated.")
		}
	}()
	if refusal, refused := inputRefusal(request); refused {
		return refusal
	}
	parsed := parseWithTimeout(request.Source, request.Query)
	if !parsed.complete {
		response.Status, response.Diagnostics = parseStatus(parsed)
		return
	}
	if request.Source == request.Target {
		response.Status, response.Output = "success", request.Query
		return
	}
	if parsed.invalid != "" {
		response.Status, response.Diagnostics = parseStatus(parsed)
		return
	}
	if request.Source == "spl" {
		parsed = lowerSPLMissingCopies(parsed)
		parsed = lowerSPLSourceMetadata(parsed)
		parsed = lowerSPLStringUnionFilters(parsed, request.Target)
	}
	parsed.stages = normalizeStages(parsed.stages)
	parsed = mapPlanSources(parsed, request.Target)
	response.Reportable = true
	if parsed.unsupported != "" {
		response.Status = "unsupported"
		response.Diagnostics = diagnostic("unsupported-semantics", parsed.unsupported)
		return
	}
	var sourceMapping *filterSourceMapping
	var sourceMappingErr error
	parsed, sourceMapping, sourceMappingErr = lowerFilterSourceUnion(parsed, request.Target)
	if sourceMappingErr != nil {
		response.Status = "unsupported"
		response.Diagnostics = diagnostic("unsupported-semantics", sourceMappingErr.Error())
		return
	}
	if request.Target == "leql" {
		var err error
		parsed, err = lowerLEQLProjection(parsed)
		if err != nil {
			response.Status = "unsupported"
			response.Diagnostics = diagnostic("unsupported-semantics", err.Error())
			return
		}
	}
	if err := validateQuery(parsed, request.Target); err != nil {
		if _, resource := err.(*conversionResourceError); resource {
			response.Reportable = false
			response.Diagnostics = diagnostic("resource-limit", err.Error())
			return
		}
		response.Status = "unsupported"
		response.Diagnostics = diagnostic("unsupported-semantics", err.Error())
		return
	}
	output := emitQuery(parsed, request.Target)
	if len(output) > SourceByteLimit(request.Target) {
		response.Diagnostics = diagnostic("resource-limit", "The translated query exceeds the target parser's input budget.")
		response.Reportable = false
		return
	}
	// Validate both syntax and authoritative typed shape. Parser acceptance alone
	// cannot detect a target that interpreted a quoted literal as an expression.
	target := parseWithTimeout(request.Target, output)
	if target.resource {
		response.Reportable = false
		response.Diagnostics = diagnostic("resource-limit", "Target validation reached a resource or time limit. Shorten the query.")
		return
	}
	if request.Target == "leql" && target.complete && target.unsupported == "" {
		var err error
		target, err = lowerLEQLProjection(target)
		if err != nil {
			target.unsupported = err.Error()
		}
	}
	if !target.complete || target.invalid != "" || target.unsupported != "" || !sameQuery(parsed, target, request.Target) {
		response.Diagnostics = diagnostic("target-validation", "The target parser could not verify a faithful translation. No output is shown.")
		return
	}
	response.Status, response.Output, response.Reportable = "warning", output, false
	assumptions := "Verify target field names and scalar types. Case rules, numeric range, precision, multivalue fields and execution settings require matching deployment profiles."
	verifiedNullProfile := func(language string) bool { return language == "kql" || language == "spl" || language == "sigma" }
	if !verifiedNullProfile(request.Source) || !verifiedNullProfile(request.Target) {
		assumptions += " Null/missing behavior for the EQL, FQL or LEQL backend profile remains unverified; comparisons involving that profile assume present, non-null scalar values."
	}
	response.Diagnostics = []Diagnostic{{Severity: "warning", Code: "schema-assumptions", Message: assumptions}}
	if request.Target == "spl" && usesAssignmentSnapshot(parsed) {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "target-compatibility", Message: "This simultaneous assignment uses classic SPL json_array and json_extract. The target deployment must support both functions and the proved non-null single-scalar string/exact-integer profile; every numeric operand and intermediate is within ±(2^53−1)."})
	}
	mapping := ""
	switch request.Target {
	case "spl":
		mapping = "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
	case "kql":
		mapping = "Replace the placeholder table Source with the matching target table."
	case "sigma":
		mapping = "Set the empty logsource to match your target data source; only the filter is translated."
	default:
		if request.Source == "kql" || request.Source == "sigma" {
			mapping = "Select the matching data source in your target SIEM; the source table/logsource is not a target dataset mapping."
		}
	}
	if parsed.selector.name != "" {
		mapping = fmt.Sprintf("Source %s: %q. %s", request.Source, parsed.selector.name, mapping)
	}
	if len(parsed.selector.names) > 1 {
		mapped := mappedSourceNames(parsed.selector, request.Target)
		parts := make([]string, len(mapped))
		for i, name := range parsed.selector.names {
			parts[i] = fmt.Sprintf("Map %s source %q to %s", request.Source, name, mapped[i])
		}
		mapping = strings.Join(parts, "; ") + ". Replace every placeholder with a distinct matching dataset. Each source must map one-to-one without overlapping events, and the combined schema, field names and scalar types must match in both systems, including fields absent from a source."
	}
	if hasPlanBranches(parsed) {
		mapping = strings.Join(planSourceMappings(parsed, request.Target), "; ") + ". Replace every placeholder with the matching physical dataset, reusing it for repeated branches over the same source. Combined schema, field names and scalar types must match in both systems. Union retains duplicate rows."
	}
	if parsed.selector.category != "" {
		mapping = fmt.Sprintf("EQL category %q maps to event.category; verify this field mapping. %s", parsed.selector.category, mapping)
	}
	if sourceMapping != nil {
		mapping = sourceMapping.warning()
	}
	if mapping != "" {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "data-source-mapping", Message: mapping})
	}
	if request.Source == "fql" || request.Target == "fql" {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "falcon-endpoint", Message: "Verify Falcon endpoint property types and supported operators; filter support varies by API collection."})
	}
	var hasLimit func(parsedSource) bool
	hasLimit = func(plan parsedSource) bool {
		selectionBound := rowSelectionBound{}
		for _, stage := range plan.stages {
			if stage.kind == "limit" && selectionBound.needsOrder(stage.count) {
				return true
			}
			for _, branch := range stage.branches {
				if hasLimit(branch) {
					return true
				}
			}
			selectionBound.observe(stage)
		}
		return false
	}
	if hasLimit(parsed) {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "row-order", Message: "For this row limit, mapped sort keys must define the same total order in both systems, including timestamp and unique tiebreakers where needed. Equal-key rows can otherwise change which rows are kept."})
	}
	for _, stage := range parsed.stages {
		if stage.kind == "sort" || stage.kind == "project" {
			response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "pipeline-types", Message: "Sort/projection requires matching scalar field types. Verify target coercion, string collation, nonfinite numeric values and projected output fields; supported null ordering is preserved explicitly."})
			break
		}
	}
	return
}

// CheckCompleteness is shared with the report collector. It returns true only
// when a bounded nonempty input passes conservative draft checks and the real
// source parser supplies no recovery/error/incomplete marker and no known
// source-semantic contradiction is present. It does not imply that this
// converter supports the source semantics.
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
	preflightDiagnostics := preflight(source, query)
	deferredLEQLHeuristic := source == "leql" && len(preflightDiagnostics) != 0 && preflightDiagnostics[0].Code == "incomplete-source"
	if len(preflightDiagnostics) != 0 && !deferredLEQLHeuristic {
		return false, preflightDiagnostics
	}
	var p parsedSource
	if source == "sigma" {
		p = withParseTimeout(func(ctx context.Context) parsedSource {
			return parseCompletenessContext(ctx, source, query, parseSource, parseSigmaFileCompleteness)
		})
	} else {
		p = parseWithTimeout(source, query)
	}
	if deferredLEQLHeuristic {
		if p.complete && !p.resource && p.invalid == "" {
			return true, []Diagnostic{}
		}
		return false, preflightDiagnostics
	}
	if !p.complete || p.invalid != "" {
		_, d := parseStatus(p)
		return false, d
	}
	return true, []Diagnostic{}
}

func parseStatus(p parsedSource) (string, []Diagnostic) {
	if p.resource {
		return "error", diagnostic("resource-limit", "The source parser reached a resource or time limit. Shorten the query.")
	}
	if p.invalid != "" {
		return "error", diagnostic("invalid-source", p.invalid)
	}
	return "incomplete", diagnostic("incomplete-source", "The source parser could not confirm a complete query. Finish or correct the source before reporting.")
}

var trailingOperator = regexp.MustCompile(`(?i)(?:\b(?:and|or|not|where|by|as)|[=!:<>+~|,])\s*$`)

func preflight(language, query string) []Diagnostic {
	if !utf8.ValidString(query) {
		return diagnostic("invalid-utf8", "Source must be valid UTF-8.")
	}
	if len(query) > SourceByteLimit(language) {
		return diagnostic("resource-limit", fmt.Sprintf("Source exceeds the selected parser's %d KiB UTF-8 limit.", SourceByteLimit(language)/1024))
	}
	stack := []byte{}
	var quote byte
	verbatim := false
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			if c == '\\' && quote != '`' && !verbatim {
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
			verbatim = language == "kql" && i > 0 && query[i-1] == '@'
			continue
		}
		switch c {
		case '(', '[', '{':
			stack = append(stack, c)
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
	trailing := trailingOperator.MatchString(strings.TrimSpace(query))
	if trailing && language == "spl" && completedSPLFieldList(query) {
		trailing = false
	}
	if quote != 0 || len(stack) != 0 || trailing {
		return diagnostic("incomplete-source", "Source appears unfinished; close quotes/groups and complete the final expression.")
	}
	return nil
}

type parsedSource struct {
	complete, resource bool
	expression         *filter
	unsupported        string
	invalid            string
	selector           selector
	stages             []queryStage
}

func result(incomplete bool, errors []string, expression *filter, unsupported string) parsedSource {
	p := parsedSource{complete: !incomplete && len(errors) == 0, expression: expression, unsupported: unsupported}
	for _, e := range errors {
		e = strings.ToLower(e)
		if strings.Contains(e, "limit") || strings.Contains(e, "budget") || strings.Contains(e, "timeout") || strings.Contains(e, "deadline") || strings.Contains(e, "cancel") || strings.Contains(e, "nesting too deep") || strings.Contains(e, "input too large") {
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
