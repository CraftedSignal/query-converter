package extremal_semantics_spec_test

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Authored before production from the source defaults/operand expectations.
// This checks real public API output, including complete metadata and ownership.
func TestMixedGlobalPublicContract(t *testing.T) {
	var cases []publicCase
	readJSON(t, "mixed_future.json", &cases)
	if len(cases) != 18 {
		t.Fatalf("got %d cases, want 18 frozen cases", len(cases))
	}
	checkPublicContract(t, cases, "MIXED_GLOBAL_CAPTURE_PATH")
}

func TestMixedGlobalReadbackControls(t *testing.T) {
	var negatives []negativeCase
	readJSON(t, "mixed_negative.json", &negatives)
	if len(negatives) != 20 {
		t.Fatalf("got %d corruptions, want 20", len(negatives))
	}
	var captures []readbackCapture
	seen := map[string]bool{}
	for _, tc := range negatives {
		if seen[tc.ID] || tc.Agreement != translate.Differs || !tc.RequireDifference {
			t.Fatalf("invalid negative %q", tc.ID)
		}
		seen[tc.ID] = true
		t.Run(tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Target)
			captures = append(captures, readbackCapture{tc.ID, tc.Query, tc.Target, agreement, difference})
			if agreement != tc.Agreement || difference == "" {
				t.Errorf("corrupted complete idiom: %s %s; want differs and a named difference", agreement, difference)
			}
		})
	}
	writeCapture(t, "MIXED_GLOBAL_READBACK_CAPTURE_PATH", captures)
}
