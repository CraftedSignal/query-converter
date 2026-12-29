package converter

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// These expectations come from the public source-admission contract: source
// text the native KQL reader cannot read blocks every executable translation,
// while a documented reader-supported display operator remains readable.
func TestUnreadableSourceBlocksEveryPublicConversionMode(t *testing.T) {
	cases := []struct {
		name, query  string
		line, column int
		start        int
	}{
		{"unreadable trailing step", "Foo\n| wher", 2, 3, 6},
		{"valid earlier step cannot escape", "Foo\n| where X == 1\n| wher", 3, 3, 21},
		{"later let cannot escape", "let a = T | where X == 1;\nlet b = U | wher;\nb | where Y == 2", 2, 13, 38},
		{"nested pipeline cannot escape", "T | join (U | where X == 1 | wher) on Key", 1, 30, 29},
		{"deferred later statement", "Foo | where X == 1;\nBar | where Y == 2 | wher", 2, 22, 41},
		{"deferred statement inherits let", "let bound = 1;\nFoo | where X == bound;\nBar | where Y == bound | wher", 3, 26, 64},
		{"deferred statement rebinds let", "let bound = 1;\nFoo | where X == bound;\nlet bound = 2;\nBar | where Y == bound | wher", 4, 26, 79},
	}
	modes := []struct {
		name    string
		convert func(Request) (Response, *translate.Outcome)
	}{
		{"Convert", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, Total) }},
		{"TotalOnly", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, TotalOnly) }},
		{"ProvenFirst", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, ProvenFirst) }},
	}
	targets := []string{plan.KQL, plan.SPL, plan.Sigma, plan.EQL, plan.LEQL, plan.FQL}
	for _, tc := range cases {
		for _, target := range targets {
			out := translate.Translate(plan.KQL, target, tc.query, nil)
			if out.Text != "" || out.Fidelity != translate.Unread || out.SelfCheck != "" {
				t.Errorf("Translate %s -> %s: text %q fidelity %q self-check %q; want blocking unreadable result", tc.name, target, out.Text, out.Fidelity, out.SelfCheck)
			}
			if out.SourceFailure == nil || out.SourceFailure.Reason != plan.Unreadable || out.SourceFailure.Span.Start != tc.start || out.SourceFailure.Span.End != tc.start+len("wher") {
				t.Errorf("Translate %s -> %s: source failure %+v; want native unreadable span of wher", tc.name, target, out.SourceFailure)
			}
		}
		for _, mode := range modes {
			for _, target := range targets {
				request := Request{Source: plan.KQL, Target: target, Query: tc.query}
				response, _ := mode.convert(request)
				if response.Status != "error" || response.Output != "" || response.Reportable {
					t.Errorf("%s %s -> %s: status %q output %q reportable %v; want blocking error without output", tc.name, mode.name, target, response.Status, response.Output, response.Reportable)
				}
				found := false
				for _, diagnostic := range response.Diagnostics {
					if diagnostic.Code == "unreadable-source" && diagnostic.Severity == "error" && diagnostic.Line == tc.line && diagnostic.Column == tc.column {
						found = true
					}
				}
				if !found {
					t.Errorf("%s %s -> %s: diagnostics %+v; want unreadable-source at %d:%d", tc.name, mode.name, target, response.Diagnostics, tc.line, tc.column)
				}
			}
		}
	}
}

func TestUnreadableSourceDoesNotCollapseValidUnsupportedPlan(t *testing.T) {
	for _, tc := range []struct {
		query  string
		reason plan.Reason
	}{
		{"Foo | render timechart", plan.Display},
		{"Foo | getschema", plan.NotMapped},
	} {
		read := translate.Read(plan.KQL, tc.query)
		found := false
		for _, opaque := range plan.Opaques(read) {
			if opaque.Reason == tc.reason {
				found = true
			}
		}
		if !found {
			t.Fatalf("fixture %q: native KQL reader must represent it as %s", tc.query, tc.reason)
		}
		response := Convert(Request{Source: plan.KQL, Target: plan.SPL, Query: tc.query})
		if tc.reason == plan.Display {
			if response.Status != "success" || response.Output == "" {
				t.Errorf("display-only operator %q: status %q output %q; want preserved supported output", tc.query, response.Status, response.Output)
			}
			for _, diagnostic := range response.Diagnostics {
				if diagnostic.Code == "unreadable-source" || diagnostic.Code == "unsupported-translation" {
					t.Errorf("display-only operator %q: unexpected diagnostic %+v", tc.query, diagnostic)
				}
			}
			continue
		}
		if response.Status != "error" || response.Output != "" || response.Fidelity != "partial" {
			t.Errorf("valid unsupported operator %q: status %q output %q fidelity %q diagnostics %+v; want unsupported-translation error with no output", tc.query, response.Status, response.Output, response.Fidelity, response.Diagnostics)
		}
		foundUnsupported := false
		for _, diagnostic := range response.Diagnostics {
			if diagnostic.Code == "unreadable-source" {
				t.Errorf("valid unsupported operator %q was diagnosed as unreadable: %+v", tc.query, diagnostic)
			}
			foundUnsupported = foundUnsupported || diagnostic.Code == "unsupported-translation" && diagnostic.Severity == "error"
		}
		if !foundUnsupported {
			t.Errorf("valid unsupported operator %q lacks unsupported-translation diagnostic: %+v", tc.query, response.Diagnostics)
		}
	}
}

func TestSyntaxFailureBlocksButOrdinaryReaderCoverageDoesNot(t *testing.T) {
	const invalid = "Foo\n| wher"
	invalidPlan := translate.Read(plan.KQL, invalid)
	var foundSyntaxFailure bool
	for _, opaque := range plan.Opaques(invalidPlan) {
		if opaque.Text == "wher" && opaque.SyntaxFailure && opaque.Reason == plan.Unreadable && opaque.Span == (plan.Span{Start: 6, End: 10}) {
			foundSyntaxFailure = true
		}
	}
	if !foundSyntaxFailure {
		t.Fatalf("native KQL reader did not mark the exact wher stage as syntax failure: %+v", plan.Opaques(invalidPlan))
	}
	if failure := translate.Admit(invalidPlan); failure == nil || failure.Span != (plan.Span{Start: 6, End: 10}) {
		t.Fatalf("syntax failure admission = %+v; want native failure span [6,10)", failure)
	}
	blocked := Convert(Request{Source: plan.KQL, Target: plan.SPL, Query: invalid})
	if blocked.Status != "error" || blocked.Output != "" {
		t.Fatalf("syntax failure: status %q output %q; want blocking source error", blocked.Status, blocked.Output)
	}

	// This well-formed summarize expression is a reader-coverage gap. The
	// established behavior translates the supported prefix and carries the
	// stage; it must not be called syntax-invalid.
	const coverage = "T | summarize xs=make_list_if(v, ResponseCategory=0) by DeviceId"
	coveragePlan := translate.Read(plan.KQL, coverage)
	var foundCoverage bool
	for _, opaque := range plan.Opaques(coveragePlan) {
		if opaque.Reason == plan.Unreadable && opaque.What == "summarize" && !opaque.SyntaxFailure && opaque.Span == (plan.Span{Start: 4, End: len(coverage)}) {
			foundCoverage = true
		}
	}
	if !foundCoverage {
		t.Fatalf("coverage fixture does not have the frozen native summarize fact: %+v", plan.Opaques(coveragePlan))
	}
	if failure := translate.Admit(coveragePlan); failure != nil {
		t.Fatalf("valid summarize reader-coverage fact was admitted as source failure: %+v", failure)
	}
	out := translate.Translate(plan.KQL, plan.SPL, coverage, nil)
	var carriedSummarize bool
	for _, carried := range out.Carried {
		carriedSummarize = carriedSummarize || carried.Reason == plan.Unreadable && carried.What == "summarize"
	}
	if out.SourceFailure != nil || out.Fidelity != translate.Partial || !carriedSummarize {
		t.Fatalf("coverage translation = %+v; want partial translation with summarize carried", out)
	}
	if !strings.Contains(out.Text, "NOT TRANSLATED (kql, unreadable, summarize)") {
		t.Fatalf("coverage output %q does not retain unreadable summarize", out.Text)
	}
	response := Convert(Request{Source: plan.KQL, Target: plan.SPL, Query: coverage})
	if response.Status != "error" || response.Output != "" || response.Fidelity != "partial" || !response.Reportable {
		t.Fatalf("coverage response: status %q output %q fidelity %q reportable %v; want unsupported error, no output, preserved capability grade and source reportability", response.Status, response.Output, response.Fidelity, response.Reportable)
	}
	foundCarriedSummarize := false
	for _, part := range response.Carried {
		if part.Reason == "unreadable" && part.What == "summarize" && part.Text == coverage[4:] && part.Place == nil {
			foundCarriedSummarize = true
		}
	}
	if !foundCarriedSummarize {
		t.Fatalf("coverage response did not preserve source-local summarize details: %+v", response.Carried)
	}
	foundUnsupported := false
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Code == "unsupported-translation" && diagnostic.Severity == "error" && diagnostic.Line == 1 && diagnostic.Column == 5 {
			foundUnsupported = true
		}
	}
	if !foundUnsupported {
		t.Fatalf("coverage response lacks source-located unsupported diagnostic: %+v", response.Diagnostics)
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Code == "unreadable-source" {
			t.Fatalf("reader-coverage was diagnosed as syntax-invalid: %+v", diagnostic)
		}
	}
}

func TestUnreadableSourceKeepsExistingIncompleteDraftBehavior(t *testing.T) {
	modes := []struct {
		name    string
		convert func(Request) (Response, *translate.Outcome)
	}{
		{"Convert", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, Total) }},
		{"TotalOnly", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, TotalOnly) }},
		{"ProvenFirst", func(r Request) (Response, *translate.Outcome) { return ConvertWith(r, ProvenFirst) }},
	}
	for _, query := range []string{"Foo\n| where", "Foo\n| where X =="} {
		for _, mode := range modes {
			response, _ := mode.convert(Request{Source: plan.KQL, Target: plan.SPL, Query: query})
			if response.Status != "incomplete" || response.Output != "" || response.Reportable {
				t.Errorf("%s draft %q: status %q output %q reportable %v; want incomplete without output", mode.name, query, response.Status, response.Output, response.Reportable)
			}
		}
	}
	valid := Convert(Request{Source: plan.KQL, Target: plan.SPL, Query: "Foo\n| where X == 1"})
	if valid.Status == "error" || valid.Status == "incomplete" || valid.Output == "" {
		t.Errorf("supported query: status %q output %q diagnostics %+v; want normal conversion", valid.Status, valid.Output, valid.Diagnostics)
	}
}

func TestReaderInternalFailuresKeepEngineFailureClassification(t *testing.T) {
	for _, what := range []string{"reader-failure", "reader-coverage"} {
		const query = "Foo\n| wher"
		q := &plan.Query{Lang: plan.KQL, Text: query, Root: &plan.Pipeline{
			Source: &plan.Source{Kind: plan.SourceNone},
			Stages: []plan.Stage{&plan.Opaque{Span: plan.Span{Start: 6, End: 10}, Lang: plan.KQL, Text: "wher", Reason: plan.Unreadable, What: what}},
		}}
		out := translate.TranslatePlan(q, plan.SPL, nil)
		response, _ := convertTotalOutcome(Request{Source: plan.KQL, Target: plan.SPL, Query: query}, judgement{}, out)
		if response.Status != "error" || response.Output != "" || response.Reportable || response.Tier != 2 {
			t.Errorf("%s: status %q output %q reportable %v tier %d; want engine error without output", what, response.Status, response.Output, response.Reportable, response.Tier)
		}
		if len(response.Diagnostics) != 1 || response.Diagnostics[0].Code != "engine-failure" || response.Diagnostics[0].Message != "Conversion could not finish safely. Nothing was translated." {
			t.Errorf("%s: diagnostics %+v; want the established engine-failure diagnostic", what, response.Diagnostics)
		}
	}
}

func TestCarrierCommentsDoNotBecomeReaderFailures(t *testing.T) {
	for _, what := range []string{"reader-failure", "reader-coverage"} {
		query := "Foo\n// NOT TRANSLATED (kql, unreadable, " + what + "): carried source note\n// > text from a prior conversion"
		read := translate.Read(plan.KQL, query)
		var foundCarrier bool
		for _, opaque := range plan.Opaques(read) {
			if opaque.Carrier && opaque.Reason == plan.Unreadable && opaque.What == what {
				foundCarrier = true
			}
		}
		if !foundCarrier {
			t.Fatalf("fixture %q did not decode as a carried unreadable %s fact: %+v", query, what, plan.Opaques(read))
		}
		response := Convert(Request{Source: plan.KQL, Target: plan.SPL, Query: query})
		if response.Status != "error" || response.Output != "" || response.Fidelity != "partial" {
			t.Errorf("carried %s comment: status %q output %q fidelity %q diagnostics %+v; want unsupported-translation error with no output", what, response.Status, response.Output, response.Fidelity, response.Diagnostics)
		}
		foundUnsupported := false
		for _, diagnostic := range response.Diagnostics {
			if diagnostic.Code == "engine-failure" || diagnostic.Code == "unreadable-source" {
				t.Errorf("carried %s comment became source/engine failure: %+v", what, response.Diagnostics)
			}
			foundUnsupported = foundUnsupported || diagnostic.Code == "unsupported-translation" && diagnostic.Severity == "error"
		}
		if !foundUnsupported {
			t.Errorf("carried %s comment lacks unsupported-translation diagnostic: %+v", what, response.Diagnostics)
		}
	}
}
