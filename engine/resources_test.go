package converter

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestSharedLimitsMatchPinnedParserInputBudgets(t *testing.T) {
	var manifest struct {
		SourceBytes    map[string]int `json:"sourceBytes"`
		MaxSourceBytes int            `json:"maxSourceBytes"`
	}
	data, err := os.ReadFile("limits.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if MaxSourceBytes != 1048576 || manifest.MaxSourceBytes != MaxSourceBytes {
		t.Fatalf("global input ceiling does not match manifest: %d / %d", MaxSourceBytes, manifest.MaxSourceBytes)
	}
	for language, want := range map[string]int{"kql": 131072, "spl": 131072, "fql": 131072, "leql": 131072, "eql": 1048576, "sigma": 1048576} {
		if SourceByteLimit(language) != want || manifest.SourceBytes[language] != want {
			t.Fatalf("%s budget: API %d manifest %d want native %d", language, SourceByteLimit(language), manifest.SourceBytes[language], want)
		}
	}
}

func TestNullProofDoesNotIntroduceAFlatPredicateCountLimit(t *testing.T) {
	parts := make([]string, 129)
	for i := range parts {
		parts[i] = fmt.Sprintf("field%d == %d", i, i)
	}
	r := convertProven(Request{Source: "kql", Target: "spl", Query: "T | where " + strings.Join(parts, " and ")})
	if r.Status != "warning" || !strings.Contains(r.Output, "field128 = 128") || r.Reportable {
		t.Fatalf("linear predicate proof was capped: %+v", r)
	}
}

func TestTruthProofBudgetFailureIsLocalAndNonreportable(t *testing.T) {
	budget := limits.SemanticProofNodes
	limits.SemanticProofNodes = 2
	defer func() { limits.SemanticProofNodes = budget }()
	r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | where x != 1`})
	if r.Status != "error" || r.Output != "" || r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("proof budget failure was exposed as a reportable conversion: %+v", r)
	}
}

func TestConverterDoesNotAddSmallQueryLeafOrNestingLimits(t *testing.T) {
	for _, query := range []string{
		`any where user == "` + strings.Repeat("a", 17000) + `"`,
		`any where ` + strings.Repeat(`user == "Alice" and `, 128) + `user == "Alice"`,
		`any where ` + strings.Repeat("(", 13) + `user == "Alice"` + strings.Repeat(")", 13),
	} {
		r := convertProven(Request{Source: "eql", Target: "fql", Query: query})
		if r.Status != "warning" || r.Output == "" || r.Reportable {
			t.Fatalf("converter invented a smaller budget: status=%s diagnostics=%+v", r.Status, r.Diagnostics)
		}
		if ok, d := CheckCompleteness("eql", query); !ok {
			t.Fatalf("valid native query marked incomplete: %+v", d)
		}
	}
}

func TestResourceFailuresUseSelectedSourceAndTargetNativeByteBudgets(t *testing.T) {
	for _, source := range []string{"kql", "spl", "fql", "leql", "eql", "sigma"} {
		query := strings.Repeat(" ", SourceByteLimit(source)+1) + "x"
		r := convertProven(Request{Source: source, Target: "eql", Query: query})
		if r.Status != "error" || r.Reportable || len(r.Diagnostics) == 0 || r.Diagnostics[0].Code != "resource-limit" {
			t.Fatalf("source %s resource: %+v", source, r)
		}
	}
	query := `any where user == "` + strings.Repeat("a", 131072) + `"`
	r := convertProven(Request{Source: "eql", Target: "fql", Query: query})
	if r.Status != "error" || r.Reportable || len(r.Diagnostics) == 0 || r.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("target resource: status=%s diagnostics=%+v", r.Status, r.Diagnostics)
	}
}
