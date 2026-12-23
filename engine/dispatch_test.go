package converter

import (
	"strings"
	"testing"
)

// The public entry point after the change of contract:
//
//  1. What the proven tier translates is returned unchanged, with tier 1.
//  2. What it refuses is no longer "unsupported": the answer is a partial
//     result in which every part of the source is present.
//  3. Requests the proven tier settles for good (empty, unknown language,
//     over the size limit) keep their answer.

func TestProvenTierAnswersUnchanged(t *testing.T) {
	request := Request{ID: 7, Source: "kql", Target: "spl", Query: `T | where User == "admin"`}
	old, now := convertProven(request), Convert(request)
	if old.Status != "warning" || old.Output == "" {
		t.Fatalf("fixture is not a proven translation: %+v", old)
	}
	if now.Output != old.Output || now.Status != old.Status || len(now.Diagnostics) != len(old.Diagnostics) {
		t.Errorf("proven output changed:\n old %q\n now %q", old.Output, now.Output)
	}
	if now.Tier != 1 || now.Fidelity != "exact" {
		t.Errorf("tier and fidelity: got %d %q, want 1 exact", now.Tier, now.Fidelity)
	}
}

func TestRefusedQueryGetsEveryPartBack(t *testing.T) {
	query := "index=main sourcetype=WinEventLog:Security EventCode=4688\n| transaction host maxspan=5m\n| where duration > 60"
	for _, target := range []string{"kql", "sigma", "eql", "leql", "fql"} {
		request := Request{Source: "spl", Target: target, Query: query}
		if old := convertProven(request); old.Output != "" {
			t.Fatalf("fixture must be refused by the proven tier for %s", target)
		}
		got := Convert(request)
		if got.Status != "partial" || got.Tier != 2 || got.Fidelity != "partial" {
			t.Errorf("%s: status %q tier %d fidelity %q, want partial 2 partial", target, got.Status, got.Tier, got.Fidelity)
		}
		kept := got.Output
		for _, c := range got.Carried {
			kept += "\n" + c.Text
		}
		for _, part := range []string{"index=main", "sourcetype=WinEventLog:Security", "4688", "transaction host maxspan=5m", "duration", "60"} {
			if !strings.Contains(kept, part) {
				t.Errorf("%s: %q is neither in the output nor in a carried part", target, part)
			}
		}
	}
}

func TestSettledAnswersStay(t *testing.T) {
	if got := Convert(Request{Source: "kql", Target: "spl", Query: "  "}); got.Status != "empty" {
		t.Errorf("empty query: status %q", got.Status)
	}
	if got := Convert(Request{Source: "sql", Target: "spl", Query: "x"}); got.Status != "error" || got.Diagnostics[0].Code != "invalid-language" {
		t.Errorf("unknown language: %+v", got)
	}
	big := Request{Source: "kql", Target: "spl", Query: "T | where a == \"" + strings.Repeat("x", SourceByteLimit("kql")) + "\""}
	if got := Convert(big); got.Status != "error" || got.Diagnostics[0].Code != "resource-limit" || got.Output != "" {
		t.Errorf("oversized query: %+v", got.Diagnostics)
	}
	same := Request{Source: "kql", Target: "kql", Query: `T | where User == "admin"`}
	if got := Convert(same); got.Status != "success" || got.Output != same.Query {
		t.Errorf("same language: %+v", got)
	}
}
