package converter

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type sigmaAdmissionMode struct {
	name string
	run  func(Request) Response
}

func sigmaAdmissionModes() []sigmaAdmissionMode {
	return []sigmaAdmissionMode{
		{"Convert", func(r Request) Response { return Convert(r) }},
		{"ConvertWith(Total)", func(r Request) Response { response, _ := ConvertWith(r, Total); return response }},
		{"ConvertWith(ProvenFirst)", func(r Request) Response { response, _ := ConvertWith(r, ProvenFirst); return response }},
		{"ConvertWith(TotalOnly)", func(r Request) Response { response, _ := ConvertWith(r, TotalOnly); return response }},
	}
}

func sigmaAdmissionTargets() []string {
	return []string{plan.KQL, plan.SPL, plan.Sigma, plan.EQL, plan.LEQL, plan.FQL}
}

func sigmaAdmissionJSONResponse(t *testing.T, request Request) Response {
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

func sigmaAdmissionRejected(response Response) bool {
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

// A native positive selector-key rejection is a whole-input admission failure.
// This matrix covers independently authored invalid boundaries and every public
// engine/target route; it does not infer a fact from errors or candidate output.
func TestSigmaNativeAdmissionOracleInvalid(t *testing.T) {
	queries := []string{
		"title: boolean selector\nlogsource: {category: test}\ndetection:\n  true: {Field: value}\n  condition: 'true'\n",
		"title: unused typed selector\nlogsource: {category: test}\ndetection:\n  selection: {Field: value}\n  true: {Other: value}\n  condition: selection\n",
		"title: merged typed selector conflict\nlogsource: {category: test}\ndefaults: &defaults {true: {A: x}}\ndetection:\n  <<: *defaults\n  'true': {B: y}\n  condition: 'true'\n",
		"title: aliased typed selector\nlogsource: {category: test}\nselector: &selector true\ndetection:\n  *selector: {Field: value}\n  condition: 'true'\n",
	}
	checks := 0
	for queryIndex, query := range queries {
		for _, mode := range sigmaAdmissionModes() {
			for _, target := range sigmaAdmissionTargets() {
				checks++
				name := fmt.Sprintf("q%d/%s/%s", queryIndex+1, mode.name, target)
				t.Run(name, func(t *testing.T) {
					request := Request{Source: plan.Sigma, Target: target, Query: query}
					if response := mode.run(request); !sigmaAdmissionRejected(response) {
						t.Errorf("response = %+v; want blocking unreadable-source with no output, carried parts, notes or beside text", response)
					}
				})
			}
		}
		checks++
		t.Run(fmt.Sprintf("q%d/ConvertJSON", queryIndex+1), func(t *testing.T) {
			response := sigmaAdmissionJSONResponse(t, Request{Source: plan.Sigma, Target: plan.Sigma, Query: query})
			if !sigmaAdmissionRejected(response) {
				t.Errorf("response = %+v; want blocking unreadable-source with no output, carried parts, notes or beside text", response)
			}
		})
	}
	if checks != 100 {
		t.Fatalf("invalid oracle check count = %d, want 100", checks)
	}
	t.Logf("invalid oracle checks: %d (4 authored inputs × 6 targets × 4 modes + 4 JSON)", checks)
}

func TestSigmaNativeAdmissionOracleValidSameLanguage(t *testing.T) {
	queries := []string{
		"title: ordinary valid rule\nlogsource: {category: test}\ndetection:\n  selection: {Field: value}\n  condition: selection\n",
		"title: quoted Boolean spelling\nlogsource: {category: test}\ndetection:\n  'true': {Field: value}\n  condition: 'true'\n",
	}
	checks := 0
	for queryIndex, query := range queries {
		for _, mode := range sigmaAdmissionModes() {
			checks++
			t.Run(fmt.Sprintf("q%d/%s", queryIndex+1, mode.name), func(t *testing.T) {
				response := mode.run(Request{Source: plan.Sigma, Target: plan.Sigma, Query: query})
				if response.Status != "success" || response.Output != query || response.Fidelity != "exact" || response.Reportable {
					t.Errorf("response = %+v; want successful exact same-language identity and non-reportable", response)
				}
			})
		}
	}
	if checks != 8 {
		t.Fatalf("valid same-language checks = %d, want 8", checks)
	}
	t.Logf("valid same-language checks: %d (2 authored inputs × 4 modes)", checks)
}

func TestSigmaNativeAdmissionOracleDraft(t *testing.T) {
	const query = "title: typed key draft\nlogsource: {category: test}\ndetection:\n  true: {Field: value}\n  condition: 'true'\n  unfinished: [\n"
	checks := 0
	for _, mode := range sigmaAdmissionModes() {
		for _, target := range sigmaAdmissionTargets() {
			checks++
			t.Run(mode.name+"/"+target, func(t *testing.T) {
				response := mode.run(Request{Source: plan.Sigma, Target: target, Query: query})
				if response.Status != "incomplete" || response.Output != "" || response.Reportable {
					t.Errorf("response = %+v; want incomplete draft with no output and not reportable", response)
				}
			})
		}
	}
	checks++
	t.Run("ConvertJSON", func(t *testing.T) {
		response := sigmaAdmissionJSONResponse(t, Request{Source: plan.Sigma, Target: plan.Sigma, Query: query})
		if response.Status != "incomplete" || response.Output != "" || response.Reportable {
			t.Errorf("response = %+v; want incomplete draft with no output and not reportable", response)
		}
	})
	if checks != 25 {
		t.Fatalf("draft oracle check count = %d, want 25", checks)
	}
	t.Logf("draft oracle checks: %d (6 targets × 4 modes + JSON)", checks)
}
