package converter

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type splAdmissionMode struct {
	name string
	run  func(Request) Response
}

func splAdmissionModes() []splAdmissionMode {
	return []splAdmissionMode{
		{"Convert", func(r Request) Response { return Convert(r) }},
		{"ConvertWith(Total)", func(r Request) Response { response, _ := ConvertWith(r, Total); return response }},
		{"ConvertWith(ProvenFirst)", func(r Request) Response { response, _ := ConvertWith(r, ProvenFirst); return response }},
		{"ConvertWith(TotalOnly)", func(r Request) Response { response, _ := ConvertWith(r, TotalOnly); return response }},
	}
}

func splAdmissionTargets() []string {
	return []string{plan.KQL, plan.SPL, plan.Sigma, plan.EQL, plan.LEQL, plan.FQL}
}

func splAdmissionJSONResponse(t *testing.T, request Request) Response {
	t.Helper()
	input, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var response Response
	if err := json.Unmarshal([]byte(ConvertJSON(string(input))), &response); err != nil {
		t.Fatalf("decode ConvertJSON response: %v", err)
	}
	return response
}

func splAdmissionHasDiagnostic(response Response, code string) bool {
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func splAdmissionRejected(response Response) bool {
	if response.Status != "error" || response.Output != "" || response.Reportable || response.Beside != "" || len(response.Carried) != 0 || len(response.Notes) != 0 {
		return false
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Severity == "error" && diagnostic.Code == "unreadable-source" && diagnostic.Line == 1 && diagnostic.Column == 1 {
			return true
		}
	}
	return false
}

// The four direct Boolean-value counterexamples come from the frozen native
// option contract. Their converter expectation is source admission: no target
// receives a partial plan after a positive static native rejection.
func TestSPLNativeAdmissionOracleInvalid(t *testing.T) {
	queries := []string{
		"search index=main | stats allnum=maybe avg(bytes) AS n BY host | where n>1",
		"search index=main | join host [ search index=other | stats allnum=maybe avg(bytes) AS n BY host ]",
		"search index=main | stats allnum=2 count by host",
		"search index=main | streamstats current=1h count by host",
	}
	checks := 0
	for queryIndex, query := range queries {
		for _, mode := range splAdmissionModes() {
			for _, target := range splAdmissionTargets() {
				checks++
				name := fmt.Sprintf("q%d/%s/%s", queryIndex+1, mode.name, target)
				t.Run(name, func(t *testing.T) {
					request := Request{Source: plan.SPL, Target: target, Query: query}
					if response := mode.run(request); !splAdmissionRejected(response) {
						t.Errorf("response = %+v; want blocking unreadable-source with no output, carried parts, notes or beside text", response)
					}
				})
			}
		}
		checks++
		t.Run(fmt.Sprintf("q%d/ConvertJSON", queryIndex+1), func(t *testing.T) {
			response := splAdmissionJSONResponse(t, Request{Source: plan.SPL, Target: plan.SPL, Query: query})
			if !splAdmissionRejected(response) {
				t.Errorf("response = %+v; want blocking unreadable-source with no output, carried parts, notes or beside text", response)
			}
		})
	}
	if checks != 100 {
		t.Fatalf("invalid oracle check count = %d, want 100", checks)
	}
	t.Logf("invalid oracle checks: %d (4 authored inputs × 6 targets × 4 modes + 4 JSON)", checks)
}

func TestSPLNativeAdmissionOracleValidSameLanguage(t *testing.T) {
	queries := []string{
		"search index=main | stats allnum=f avg(bytes) AS n BY host | where n>1",
		"search index=main | stats allnum=\"true\" count by host",
	}
	checks := 0
	for queryIndex, query := range queries {
		for _, mode := range splAdmissionModes() {
			checks++
			t.Run(fmt.Sprintf("q%d/%s", queryIndex+1, mode.name), func(t *testing.T) {
				response := mode.run(Request{Source: plan.SPL, Target: plan.SPL, Query: query})
				if response.Status != "success" || response.Output != query || response.Fidelity != "exact" || response.Reportable {
					t.Errorf("response = %+v; want successful exact same-language identity and non-reportable", response)
				}
			})
		}
	}
	if checks != 8 {
		t.Fatalf("valid oracle check count = %d, want 8", checks)
	}
	t.Logf("valid same-language checks: %d (2 authored inputs × 4 modes)", checks)
}

func TestSPLNativeAdmissionOracleDraft(t *testing.T) {
	const query = "search index=main | stats allnum=maybe count ["
	checks := 0
	for _, mode := range splAdmissionModes() {
		for _, target := range splAdmissionTargets() {
			checks++
			t.Run(mode.name+"/"+target, func(t *testing.T) {
				response := mode.run(Request{Source: plan.SPL, Target: target, Query: query})
				if response.Status != "incomplete" || response.Output != "" || response.Reportable {
					t.Errorf("response = %+v; want incomplete draft with no output and not reportable", response)
				}
			})
		}
	}
	checks++
	t.Run("ConvertJSON", func(t *testing.T) {
		response := splAdmissionJSONResponse(t, Request{Source: plan.SPL, Target: plan.SPL, Query: query})
		if response.Status != "incomplete" || response.Output != "" || response.Reportable {
			t.Errorf("response = %+v; want incomplete draft with no output and not reportable", response)
		}
	})
	if checks != 25 {
		t.Fatalf("draft oracle check count = %d, want 25", checks)
	}
	t.Logf("draft oracle checks: %d (6 targets × 4 modes + JSON)", checks)
}

// These inputs are deliberately inconclusive: templates and quoted strings do
// not establish a positive static native Boolean-value fact, while eventstats
// window is an unsupported checker option. This asserts classification only;
// it does not claim that any input is a valid vendor query.
func TestSPLNativeAdmissionOracleInconclusive(t *testing.T) {
	queries := []string{
		"search index=main | stats allnum=<<FIELD>> count by host",
		"search index=main | stats allnum=\"<<FIELD>>\" count by host",
		"search index=main | stats allnum=\"maybe\" count by host",
		"search index=main | eventstats window=3 count by host",
	}
	checks := 0
	checkNoUnreadable := func(t *testing.T, response Response) {
		t.Helper()
		if splAdmissionHasDiagnostic(response, "unreadable-source") {
			t.Errorf("response = %+v; inconclusive input acquired unreadable-source classification", response)
		}
	}
	for queryIndex, query := range queries {
		for _, mode := range splAdmissionModes() {
			checks++
			t.Run(fmt.Sprintf("q%d/%s", queryIndex+1, mode.name), func(t *testing.T) {
				checkNoUnreadable(t, mode.run(Request{Source: plan.SPL, Target: plan.SPL, Query: query}))
			})
		}
		checks++
		t.Run(fmt.Sprintf("q%d/ConvertJSON", queryIndex+1), func(t *testing.T) {
			checkNoUnreadable(t, splAdmissionJSONResponse(t, Request{Source: plan.SPL, Target: plan.SPL, Query: query}))
		})
	}
	if checks != 20 {
		t.Fatalf("inconclusive oracle check count = %d, want 20", checks)
	}
	t.Logf("inconclusive classification checks: %d (4 inputs × 4 modes + JSON); no vendor-validity claim", checks)
}
