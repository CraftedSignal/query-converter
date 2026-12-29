package converter

import (
	"fmt"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestEQLElasticCallAdmissionInvalid(t *testing.T) {
	queries := []struct{ name, query string }{
		{"wildcard-trailing-comma", `process where wildcard(name,"a*",)`},
		{"line-comment-trailing-comma", "process where foo(x, // line\n)"},
		{"block-comment-trailing-comma", "process where foo(x, /* block */)"},
		{"nested-call-and-comma-string", `process where outer(inner(x,), "a,)",)`},
		{"nocase-call-and-comma-string", `process where endsWith~(name, "a,)",)`},
	}
	checks := 0
	for _, tc := range queries {
		for _, mode := range leqlAllCardinalityModes() {
			for _, target := range leqlAllCardinalityTargets() {
				checks++
				t.Run(fmt.Sprintf("%s/%s/%s", tc.name, mode.name, target), func(t *testing.T) {
					response := mode.run(Request{Source: plan.EQL, Target: target, Query: tc.query})
					if !leqlAllCardinalityRejected(response) {
						t.Errorf("response = %+v; want blocking unreadable-source with no output, beside text, carried parts, notes or reportability", response)
					}
				})
			}
		}
		checks++
		t.Run(tc.name+"/ConvertJSON", func(t *testing.T) {
			response := leqlAllCardinalityJSON(t, Request{Source: plan.EQL, Target: plan.EQL, Query: tc.query})
			if !leqlAllCardinalityRejected(response) {
				t.Errorf("response = %+v; want blocking unreadable-source with no output, beside text, carried parts, notes or reportability", response)
			}
		})
	}
	if checks != 125 {
		t.Fatalf("invalid public checks = %d, want 125", checks)
	}
	t.Logf("invalid public checks: %d (5 authored inputs × 6 targets × 4 modes + 5 JSON)", checks)
}

func TestEQLElasticCallAdmissionValidSameLanguage(t *testing.T) {
	queries := []string{
		`process where wildcard(name, "a*")`,
		`process where wildcard(name, "a,)")`,
		`process where endsWith~(name, "a,)")`,
	}
	checks := 0
	for queryIndex, query := range queries {
		for _, mode := range leqlAllCardinalityModes() {
			checks++
			t.Run(fmt.Sprintf("q%d/%s", queryIndex+1, mode.name), func(t *testing.T) {
				response := mode.run(Request{Source: plan.EQL, Target: plan.EQL, Query: query})
				if response.Status != "success" || response.Output != query || response.Fidelity != "exact" || response.Reportable {
					t.Errorf("response = %+v; want exact same-language identity success and non-reportable", response)
				}
			})
		}
		checks++
		t.Run(fmt.Sprintf("q%d/ConvertJSON", queryIndex+1), func(t *testing.T) {
			response := leqlAllCardinalityJSON(t, Request{Source: plan.EQL, Target: plan.EQL, Query: query})
			if response.Status != "success" || response.Output != query || response.Fidelity != "exact" || response.Reportable {
				t.Errorf("response = %+v; want exact same-language identity success and non-reportable", response)
			}
		})
	}
	if checks != 15 {
		t.Fatalf("valid same-language checks = %d, want 15", checks)
	}
	t.Logf("valid same-language checks: %d (3 authored inputs × 4 modes + 3 JSON)", checks)
}

func TestEQLElasticCallAdmissionDraft(t *testing.T) {
	const query = `process where wildcard(name,`
	checks := 0
	for _, mode := range leqlAllCardinalityModes() {
		for _, target := range leqlAllCardinalityTargets() {
			checks++
			t.Run(mode.name+"/"+target, func(t *testing.T) {
				response := mode.run(Request{Source: plan.EQL, Target: target, Query: query})
				if response.Status != "incomplete" || response.Output != "" || response.Beside != "" || response.Reportable || len(response.Carried) != 0 || len(response.Notes) != 0 {
					t.Errorf("response = %+v; want empty non-reportable incomplete draft", response)
				}
			})
		}
	}
	checks++
	t.Run("ConvertJSON", func(t *testing.T) {
		response := leqlAllCardinalityJSON(t, Request{Source: plan.EQL, Target: plan.EQL, Query: query})
		if response.Status != "incomplete" || response.Output != "" || response.Beside != "" || response.Reportable || len(response.Carried) != 0 || len(response.Notes) != 0 {
			t.Errorf("response = %+v; want empty non-reportable incomplete draft", response)
		}
	})
	if checks != 25 {
		t.Fatalf("draft public checks = %d, want 25", checks)
	}
	t.Logf("draft public checks: %d (6 targets × 4 modes + JSON)", checks)
}
