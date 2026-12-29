package converter

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

func TestTypedNativeResourceUsesPublicResourceLimitResponse(t *testing.T) {
	query := "T | where x == 1"
	failure := &translate.SourceFailure{Span: plan.Span{Start: 4, End: len(query)}, Reason: plan.Resource, What: "native-expansion"}
	response := sourceFailureResponse(Request{ID: 91, Source: plan.KQL, Target: plan.SPL, Query: query}, failure)
	if response.Status != "error" || response.Output != "" || response.Beside != "" || response.Reportable || response.Fidelity != "" {
		t.Fatalf("resource response exposed output or reportability: %+v", response)
	}
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].Code != "resource-limit" || response.Diagnostics[0].Message != "The source parser reached a resource or time limit. Shorten the query." {
		t.Fatalf("resource response did not use the public resource-limit owner: %+v", response.Diagnostics)
	}
	if len(response.Carried) != 0 || len(response.Notes) != 0 {
		t.Fatalf("resource response exposed source detail as conversion output: %+v", response)
	}
	if failure.EngineFailure() || !failure.ResourceFailure() {
		t.Fatalf("typed resource classification changed: %+v", failure)
	}
}
