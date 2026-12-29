package converter

import (
	"errors"
	"fmt"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Convert translates a query with the total translation. It returns target
// output only when the whole query can be translated; unsupported source parts
// are retained as source-local details on an error response. The proven subset
// no longer answers; its reading of the source still decides what may be
// reported and what is said against a source that contradicts itself (see
// Total).
func Convert(request Request) Response {
	response, _ := ConvertWith(request, Total)
	return response
}

// Engines says which of the two engines may answer a request.
type Engines int

const (
	// Total is Convert. The total translation answers. The completeness
	// check the report collector shares (CheckCompleteness) reads the source
	// beside it: an unsupported-translation error is reportable when the check
	// accepts the source, and what it says against a source whose own names
	// contradict each other is repeated in the answer, which is then never exact.
	Total Engines = iota
	// ProvenFirst is the order before: the proven subset answers first, the
	// total translation takes what it refuses. It is kept to measure one
	// engine against the other.
	ProvenFirst
	// TotalOnly is the total translation alone. Of the proven subset only the
	// checks of the input that need no parse stay (language, encoding, size,
	// an empty query), and an unsupported-translation error is not reportable.
	TotalOnly
)

// invalidSource is the code of the completeness check for a source whose own
// names contradict each other.
const invalidSource = "invalid-source"

// judgement is what the reading of the source beside the total translation
// found: whether the source may be reported, and what is said against it.
type judgement struct {
	reportable bool
	problem    *Diagnostic
}

// declare puts what the parser says against the source into an answer and
// reports whether there was something to say. What a query means whose own
// names contradict each other is not defined: the answer says what the text
// says, and is not exact.
func (j judgement) declare(response *Response) bool {
	p := j.problem
	if p == nil {
		return false
	}
	response.Notes = append(response.Notes, Note{Code: p.Code, Message: p.Message})
	response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: p.Code, Message: p.Message})
	if response.Fidelity == translate.Exact {
		response.Fidelity = translate.Notes
	}
	return true
}

// judge reads the source with the completeness check. Only a contradiction
// in the query itself is a problem of the query: that the pinned parser does
// not read it whole says nothing against a query the translation reads.
func judge(request Request) judgement {
	complete, problems := CheckCompleteness(request.Source, request.Query)
	if !complete && len(problems) > 0 && problems[0].Code == invalidSource {
		return judgement{problem: &problems[0]}
	}
	return judgement{reportable: complete}
}

// ConvertWith is Convert with a choice of engines. It also returns the total
// translation the answer was made from, nil when the answer is not one.
func ConvertWith(request Request, engines Engines) (Response, *translate.Outcome) {
	// Only the checks of the input settle a request for both engines. A
	// resource limit that the proven subset's own parser or proofs report is
	// its refusal, not a limit of the input.
	first, _ := inputRefusal(request)
	switch first.Status {
	case "empty":
		return first, nil
	case "error":
		if len(first.Diagnostics) > 0 {
			switch first.Diagnostics[0].Code {
			case "invalid-language", "invalid-utf8", "resource-limit":
				return first, nil
			}
		}
	}
	switch engines {
	case ProvenFirst:
		// The legacy first tier can answer without calling Translate. Read the
		// native plan once before that shortcut so source admission also applies
		// to tier-one successes, and reuse it if the total translation answers.
		q := translate.Read(request.Source, request.Query)
		if !q.Draft {
			if failure := translate.Admit(q); failure != nil {
				out := translate.Outcome{Fidelity: translate.Unread, SourceFailure: failure}
				return sourceFailureResponse(request, failure), &out
			}
		}
		first = convertProven(request)
		switch first.Status {
		case "success", "warning":
			return gradeProven(first), nil
		}
		// Reporting keeps its gate: only a source the first tier accepted
		// as complete can be reported.
		return convertTotalPlan(request, judgement{reportable: first.Reportable}, q)
	case TotalOnly:
		return convertTotal(request, judgement{})
	}
	return convertTotal(request, judge(request))
}

// gradeProven gives a first-tier result its fidelity: exact when it carries
// only the generic schema and data-source caveats, notes when it names a
// specific assumption.
func gradeProven(response Response) Response {
	response.Tier = 1
	response.Fidelity = translate.Exact
	for _, d := range response.Diagnostics {
		switch d.Code {
		case "row-order", "pipeline-types", "target-compatibility", "falcon-endpoint":
			response.Fidelity = translate.Notes
		}
	}
	return response
}

// accepts is the independent syntax check of tier-two output: the pinned
// parser of the target language reads it without an error. A text beyond the
// parser's limits is reported as not checked.
func accepts(language, text string) error {
	if len(text) > SourceByteLimit(language) {
		return fmt.Errorf("%w: %d bytes", translate.ErrUnchecked, len(text))
	}
	errs, resource := syntaxErrors(language, text)
	switch {
	case resource:
		return fmt.Errorf("%w: parser budget", translate.ErrUnchecked)
	case len(errs) > 0:
		return errors.New(errs[0])
	}
	return nil
}

func position(text string, offset int) (line, column int) {
	if offset < 0 || offset > len(text) {
		return 0, 0
	}
	before := text[:offset]
	return strings.Count(before, "\n") + 1, offset - strings.LastIndex(before, "\n")
}

// convertTotal is the second tier. source is what the reading of the source
// beside it found. made is the translation behind the answer, nil when the
// engine failed.
func convertTotal(request Request, source judgement) (response Response, made *translate.Outcome) {
	defer func() {
		if recover() != nil {
			response = engineFailureResponse(request)
			made = nil
		}
	}()
	out := translate.Translate(request.Source, request.Target, request.Query, accepts)
	return convertTotalOutcome(request, source, out)
}

func convertTotalPlan(request Request, source judgement, q *plan.Query) (response Response, made *translate.Outcome) {
	defer func() {
		if recover() != nil {
			response = engineFailureResponse(request)
			made = nil
		}
	}()
	out := translate.TranslatePlan(q, request.Target, accepts)
	return convertTotalOutcome(request, source, out)
}

func convertTotalOutcome(request Request, source judgement, out translate.Outcome) (response Response, made *translate.Outcome) {
	response = Response{ID: request.ID, Status: "error", Diagnostics: []Diagnostic{}, Versions: versions(), Tier: 2}
	defer func() {
		if recover() != nil {
			response = engineFailureResponse(request)
			made = nil
		}
	}()
	if out.Draft {
		response.Status = "incomplete"
		response.Diagnostics = diagnostic("incomplete-source", "The source looks unfinished. Close open quotes and brackets and complete the last step.")
		return response, &out
	}
	if out.SourceFailure != nil {
		return sourceFailureResponse(request, out.SourceFailure), &out
	}
	if request.Source == request.Target {
		response.Status, response.Output, response.Fidelity = "success", request.Query, translate.Exact
		if source.declare(&response) {
			response.Status = "warning"
		}
		return response, &out
	}
	response.Output, response.Fidelity = out.Text, out.Fidelity
	lossy := 0
	firstLossyStart := -1
	for i, c := range out.Carried {
		part := CarriedPart{
			Language: c.Lang, Text: c.Text, Reason: string(c.Reason), What: c.What,
			Lossy: c.Reason.Lossy(), Why: carry.ExplainPart(request.Target, c.Reason, c.What),
			Start: c.Span.Start, End: c.Span.End,
		}
		if out.Fidelity == translate.Exact || out.Fidelity == translate.Notes {
			if place := out.Places[i]; !place.Empty() {
				part.Place = &Place{Start: place.Start, End: place.End}
			}
		}
		response.Carried = append(response.Carried, part)
		if c.Reason.Lossy() {
			lossy++
			if firstLossyStart < 0 {
				firstLossyStart = c.Span.Start
			}
		}
	}
	for _, n := range out.Notes {
		response.Notes = append(response.Notes, Note{Code: n.Code, Message: n.Message, Start: n.Span.Start, End: n.Span.End})
		line, column := position(request.Query, n.Span.Start)
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: n.Code, Message: n.Message, Line: line, Column: column})
	}
	response.Beside = carry.Beside(request.Target, out.Carried)
	source.declare(&response)
	switch response.Fidelity {
	case translate.Exact:
		response.Status = "success"
	case translate.Notes:
		response.Status = "warning"
	default:
		response.Status = "error"
		response.Output = ""
		response.Beside = ""
		response.Reportable = source.reportable
		message := "The query cannot be fully translated to the selected language. No output was generated."
		unsupported := Diagnostic{Severity: "error", Code: "unsupported-translation", Message: message}
		if lossy > 0 {
			unsupported.Message = fmt.Sprintf("The query cannot be fully translated: %d part(s) are unsupported. No output was generated.", lossy)
			unsupported.Line, unsupported.Column = position(request.Query, firstLossyStart)
		}
		response.Diagnostics = append(response.Diagnostics, unsupported)
	}
	if out.SelfCheck != "" {
		response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "self-check", Message: translate.Explain(out.SelfCheck)})
	}
	if response.Output != "" {
		if mapping := placeholderAdvice(request.Target); mapping != "" {
			response.Diagnostics = append(response.Diagnostics, Diagnostic{Severity: "warning", Code: "data-source-mapping", Message: mapping})
		}
	}
	return response, &out
}

func sourceFailureResponse(request Request, failure *translate.SourceFailure) Response {
	if failure.EngineFailure() {
		return engineFailureResponse(request)
	}
	if failure.ResourceFailure() {
		return Response{ID: request.ID, Status: "error", Versions: versions(), Tier: 2,
			Diagnostics: diagnostic("resource-limit", "The source parser reached a resource or time limit. Shorten the query.")}
	}
	if failure.InvalidSourceFailure() {
		line, column := position(request.Query, failure.Span.Start)
		return Response{ID: request.ID, Status: "error", Versions: versions(), Tier: 2,
			Diagnostics: []Diagnostic{{Severity: "error", Code: "invalid-source",
				Message: "The source query is invalid according to its language semantics. Correct it before converting.",
				Line:    line, Column: column}}}
	}
	line, column := position(request.Query, failure.Span.Start)
	return Response{ID: request.ID, Status: "error", Versions: versions(), Tier: 2,
		Diagnostics: []Diagnostic{{Severity: "error", Code: "unreadable-source",
			Message: "The selected source reader could not read this part of the query. Complete or correct the source before converting it.",
			Line:    line, Column: column}}}
}

func engineFailureResponse(request Request) Response {
	return Response{ID: request.ID, Status: "error", Versions: versions(), Tier: 2,
		Diagnostics: diagnostic("engine-failure", "Conversion could not finish safely. Nothing was translated.")}
}

// placeholderAdvice is the standing instruction for a target's data-source
// placeholder, in the first tier's wording.
func placeholderAdvice(target string) string {
	switch target {
	case "spl":
		return "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
	case "kql":
		return "Replace the placeholder table Source with the matching target table."
	case "sigma":
		return "Set the empty logsource to match your target data source; only the filter is translated."
	}
	return "Select the matching data source in your target SIEM; the source's data-source selector is not a target dataset mapping."
}
