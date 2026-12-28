package converter

import (
	"strings"
	"testing"
)

// Kusto's primary binder rejects a second LET name already present in the
// current local scope. Native extraction accepting such text is not evidence
// of a valid query or of a latest-declaration-wins rule:
// https://github.com/microsoft/Kusto-Query-Language/blob/master/src/Kusto.Language/Binder/Binder_NodeBinder.cs#L4087-L4105
func TestCorpusLETTemplatesUseVendorValidDistinctDeclarations(t *testing.T) {
	for _, fixture := range []struct {
		mixed                  uint64
		variant, query, source string
	}{
		{0, "distinct-scalar-names-explicit-selected-value", `let thresholdFirst0=5; let thresholdSelected0=7; CorpusEvents | where x==thresholdSelected0 | extend y=x+1 | project y`, "CorpusEvents"},
		{1, "selected-tabular-source-with-unused-other-binding", `let unused0=CorpusLeft | where x==5; let data0=CorpusRight | where x==7; data0 | extend y=x+1 | project y`, "CorpusRight"},
		{2, "captured-distinct-tabular-chain-with-unused-later-binding", `let data0=CorpusLeft | where x==5; let captured0=data0; let unused0=CorpusRight | where x==7; captured0 | extend y=x+1 | project y`, "CorpusLeft"},
		{3, "chained-ordered-binding-calculation", `let data0=CorpusEvents | where x==5; let next0=data0 | extend y=x+1; next0 | project y`, "CorpusEvents"},
	} {
		f := corpusRichFixture(19, 0, fixture.mixed, "x", "y", "z", "5", "7")
		if f.source[1] != fixture.query || f.variant != fixture.variant || len(f.physicalSources[1]) != 1 || f.physicalSources[1][0] != fixture.source {
			t.Errorf("valid captured-binding template %d: query=%q variant=%q physical=%v", fixture.mixed, f.source[1], f.variant, f.physicalSources[1])
		}
		// This deliberately tiny declaration inventory is for these authored
		// templates only. It does not derive validity from a production parser.
		seen := map[string]bool{}
		for _, statement := range strings.Split(f.source[1], ";") {
			statement = strings.TrimSpace(statement)
			if !strings.HasPrefix(statement, "let ") {
				continue
			}
			name, _, ok := strings.Cut(strings.TrimPrefix(statement, "let "), "=")
			if !ok || name == "" || seen[name] {
				t.Errorf("positive finite corpus has an invalid duplicate LET declaration: %q", f.source[1])
			}
			seen[name] = true
		}
	}
}

// These invalid-source specimens are separate from the 21*65536 corpus
// denominator. A rejected duplicate is never counted as a translation, a
// target-language capability refusal, or an unverified type-profile refusal.
func TestCorpusVendorInvalidDuplicateLETIsSeparateSourceFailure(t *testing.T) {
	for _, query := range []string{
		`let n=1; let n=2; T | where x==n`,
		`let n=1; let n=1; T | where x==n`,
		`let n="first"; let n="second"; T | where x==n`,
		`let a=T | where x==1; let a=U | where x==2; a | project x`,
		`let a=T | where x==1; let b=a; let a=U | where x==2; b | project x`,
		`let unused=1; let unused=2; T | where x==1`,
	} {
		if complete, diagnostics := CheckCompleteness("kql", query); complete || len(diagnostics) == 0 || diagnostics[0].Code != "invalid-source" {
			t.Errorf("vendor-invalid duplicate declarations passed source completeness: %q: complete=%v diagnostics=%+v", query, complete, diagnostics)
		}
		for _, target := range []string{"spl", "eql", "fql", "leql", "sigma"} {
			r := convertProven(Request{Source: "kql", Target: target, Query: query})
			if r.Status != "error" || r.Output != "" || r.Reportable || len(r.Diagnostics) == 0 || r.Diagnostics[0].Code != "invalid-source" {
				t.Errorf("vendor-invalid source became a translation/capability/profile case: %q -> %s: %+v", query, target, r)
			}
		}
	}
}

func TestCorpusLETSourceOwnershipRejectsUnusedMappingMutation(t *testing.T) {
	for _, fixture := range []struct {
		mixed            uint64
		physical, unused string
	}{{1, "CorpusRight", "CorpusLeft"}, {2, "CorpusLeft", "CorpusRight"}} {
		f := corpusRichFixture(19, 0, fixture.mixed, "x", "y", "z", "5", "7")
		c := corpusCase{Request: Request{ID: 1, Source: "kql", Target: "spl", Query: f.source[1]}, Want: f.pairWant[[2]int{1, 2}], PhysicalSources: f.physicalSources[1], UnusedPhysicalSources: f.unusedPhysicalSources[1]}
		if len(c.UnusedPhysicalSources) != 1 || c.UnusedPhysicalSources[0] != fixture.unused {
			t.Fatalf("unused declaration ownership absent: %+v", c)
		}
		r := Response{ID: 1, Status: "warning", Output: c.Want,
			Versions:    map[string]string{"kql": "authored", "spl": "authored", "eql": "authored", "fql": "authored", "leql": "authored", "sigma": "authored"},
			Diagnostics: []Diagnostic{{Code: "schema-assumptions"}, {Code: "data-source-mapping", Message: `Source kql: "` + fixture.physical + `".`}},
		}
		if kind := corpusClassify(c, r); kind != "translation" {
			t.Fatalf("authored selected-source answer rejected: %s", kind)
		}
		r.Diagnostics = append(r.Diagnostics, Diagnostic{Code: "data-source-mapping", Message: `Source kql: "` + fixture.unused + `".`})
		if kind := corpusClassify(c, r); kind != "semantic_failure" {
			t.Fatalf("unused declaration leaked into physical-source mapping without failure: %s", kind)
		}
	}
}
