package converter

import "testing"

func TestSPLNumbersUseExactNativeDecimalSpelling(t *testing.T) {
	for _, fixture := range []struct{ source, query, want string }{
		{"kql", `T | where score >= 165.125e-2`, `search index=YOUR_INDEX | where score >= 1.65125`},
		{"eql", `any where score > -547.5E+1`, `search index=YOUR_INDEX | where score > -5475`},
		{"fql", `score:<=-227.125e-2`, `search index=YOUR_INDEX | where score <= -2.27125`},
		{"kql", `T | where score == 9007199254740993e0`, `search index=YOUR_INDEX | where score = 9007199254740993`},
		{"kql", `T | where score == 0e1000000000`, `search index=YOUR_INDEX | where score = 0`},
		{"kql", `T | where score == "165.125e-2"`, `search index=YOUR_INDEX | where score = "165.125e-2"`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			result := convertProven(Request{Source: fixture.source, Target: "spl", Query: fixture.query})
			if result.Status != "warning" || result.Output != fixture.want || result.Reportable {
				t.Fatalf("exact SPL numeric operand: %+v; want %q", result, fixture.want)
			}
		})
	}
}

func TestOpaqueSPLDigitWordsNeverBecomeGuessedNumbers(t *testing.T) {
	// The pinned SPL grammar distinguishes NUMBER from DIGIT_WORD. A scalar
	// projection of a digit word is not proof of an authored numeric literal.
	for _, query := range []string{`search index=x | where score > 1e3`, `search index=x | where score > -1e3`} {
		result := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if result.Output != "" || result.Status == "warning" {
			t.Fatalf("opaque SPL scalar was guessed to be a number: %+v", result)
		}
	}
}

func TestExactDecimalExpansionRespectsNativeOutputBudget(t *testing.T) {
	result := convertProven(Request{Source: "eql", Target: "spl", Query: `any where score == 1.5e1000000000`})
	if result.Status != "error" || result.Output != "" || result.Reportable || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("decimal expansion must stay bounded and local: %+v", result)
	}
}
