package converter

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type leqlAllCardinalityMode struct {
	name string
	run  func(Request) Response
}

func leqlAllCardinalityModes() []leqlAllCardinalityMode {
	return []leqlAllCardinalityMode{
		{"Convert", func(r Request) Response { return Convert(r) }},
		{"ConvertWith(Total)", func(r Request) Response { response, _ := ConvertWith(r, Total); return response }},
		{"ConvertWith(ProvenFirst)", func(r Request) Response { response, _ := ConvertWith(r, ProvenFirst); return response }},
		{"ConvertWith(TotalOnly)", func(r Request) Response { response, _ := ConvertWith(r, TotalOnly); return response }},
	}
}

func leqlAllCardinalityTargets() []string {
	return []string{plan.KQL, plan.SPL, plan.EQL, plan.FQL, plan.LEQL, plan.Sigma}
}

func leqlAllCardinalityJSON(t *testing.T, request Request) Response {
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

func leqlAllCardinalityRejected(response Response) bool {
	if response.Status != "error" || response.Output != "" || response.Beside != "" || response.Reportable || len(response.Carried) != 0 || len(response.Notes) != 0 {
		return false
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Severity == "error" && diagnostic.Code == "unreadable-source" && diagnostic.Line == 1 && diagnostic.Column == 1 {
			return true
		}
	}
	return false
}

func leqlAllCardinalityInvalidQueries() []struct{ name, query string } {
	return []struct{ name, query string }{
		{"comparison", `where(ALL(a)="x")`},
		{"ip", `where(ALL(a)=IP(10.0.0.0/8))`},
		{"set", `where(ALL(a) IN [x,y])`},
		{"string", `where(ALL(a) CONTAINS "x")`},
		{"list-string", `where(ALL(a) CONTAINS-ANY ["x","y"])`},
		{"nocase", `where(ALL(a)=NOCASE("x"))`},
		{"quoted-comma-single-field", `where(ALL("a,b")="x")`},
	}
}

func TestLEQLAllKeyCardinalityPublicAdmissionInvalid(t *testing.T) {
	checks := 0
	for _, tc := range leqlAllCardinalityInvalidQueries() {
		for _, mode := range leqlAllCardinalityModes() {
			for _, target := range leqlAllCardinalityTargets() {
				checks++
				t.Run(fmt.Sprintf("%s/%s/%s", tc.name, mode.name, target), func(t *testing.T) {
					response := mode.run(Request{Source: plan.LEQL, Target: target, Query: tc.query})
					if !leqlAllCardinalityRejected(response) {
						t.Errorf("response = %+v; want error unreadable-source with no output, beside text, carried parts, notes or reportability", response)
					}
				})
			}
		}
		checks++
		t.Run(tc.name+"/ConvertJSON", func(t *testing.T) {
			response := leqlAllCardinalityJSON(t, Request{Source: plan.LEQL, Target: plan.LEQL, Query: tc.query})
			if !leqlAllCardinalityRejected(response) {
				t.Errorf("response = %+v; want error unreadable-source with no output, beside text, carried parts, notes or reportability", response)
			}
		})
	}
	if checks != 175 {
		t.Fatalf("invalid public checks = %d, want 175", checks)
	}
	t.Logf("invalid public checks: %d (7 singleton forms × 6 targets × 4 modes + 7 JSON)", checks)
}

func TestLEQLAllKeyCardinalityPublicAdmissionValidControl(t *testing.T) {
	const query = `where(ALL(a,b)="x")`
	checks := 0
	for _, mode := range leqlAllCardinalityModes() {
		checks++
		t.Run(mode.name, func(t *testing.T) {
			response := mode.run(Request{Source: plan.LEQL, Target: plan.LEQL, Query: query})
			if response.Status != "success" || response.Output != query || response.Fidelity != "exact" {
				t.Errorf("response = %+v; want exact same-language identity success", response)
			}
		})
	}
	if checks != 4 {
		t.Fatalf("valid same-language checks = %d, want 4", checks)
	}
	t.Logf("valid same-language checks: %d", checks)
}

func TestLEQLAllKeyCardinalityPublicAdmissionDraft(t *testing.T) {
	const query = `where(ALL(a,b)="x"`
	checks := 0
	for _, mode := range leqlAllCardinalityModes() {
		for _, target := range leqlAllCardinalityTargets() {
			checks++
			t.Run(mode.name+"/"+target, func(t *testing.T) {
				response := mode.run(Request{Source: plan.LEQL, Target: target, Query: query})
				if response.Status != "incomplete" || response.Output != "" || response.Beside != "" || response.Reportable || len(response.Carried) != 0 || len(response.Notes) != 0 {
					t.Errorf("response = %+v; want empty non-reportable incomplete draft", response)
				}
			})
		}
	}
	checks++
	t.Run("ConvertJSON", func(t *testing.T) {
		response := leqlAllCardinalityJSON(t, Request{Source: plan.LEQL, Target: plan.LEQL, Query: query})
		if response.Status != "incomplete" || response.Output != "" || response.Beside != "" || response.Reportable || len(response.Carried) != 0 || len(response.Notes) != 0 {
			t.Errorf("response = %+v; want empty non-reportable incomplete draft", response)
		}
	})
	if checks != 25 {
		t.Fatalf("draft public checks = %d, want 25", checks)
	}
	t.Logf("draft public checks: %d (6 targets × 4 modes + JSON)", checks)
}
