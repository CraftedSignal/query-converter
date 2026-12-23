package converter

import (
	"reflect"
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
//  4. ConvertWith(TotalOnly) is the total translation alone. Ways it can go
//     wrong: the proven tier answers after all; a check of the input that
//     needs no parse is skipped (an oversized text reaches the translation);
//     the translation returned is not the one the answer was made from, or
//     one is returned for an answer that is no translation; Convert itself
//     changes.
//  5. Only the checks of the input settle a request with a resource limit.
//     The proven tier's own parser also gives up with one: the pinned SPL
//     parser stops after a number of syntax errors, which lines of prose
//     above a search reach. That is no limit of the input, and the total
//     translation, which keeps such lines as comments, must still answer.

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

func TestParserLimitOfTheProvenTierIsNotFinal(t *testing.T) {
	prose := strings.Repeat("## Tuning: filter out known hosts (`src`) with the `my_filter` macro.\n", 20)
	request := Request{Source: "spl", Target: "kql", Query: prose + "index=main EventCode=4688\n| stats count by host\n"}
	if old := convertProven(request); old.Status != "error" || old.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("fixture: the proven tier must give up with a resource limit: %+v", old)
	}
	got, out := ConvertWith(request, ProvenFirst)
	if got.Tier != 2 || got.Status == "error" || out == nil {
		t.Fatalf("status %q tier %d (%+v); want the total translation's answer", got.Status, got.Tier, got.Diagnostics)
	}
	for _, part := range []string{"4688", "summarize", "host"} {
		if !strings.Contains(got.Output, part) {
			t.Errorf("%q is not in the translation:\n%s", part, got.Output)
		}
	}
	kept := got.Output
	for _, c := range got.Carried {
		kept += "\n" + c.Text
	}
	if !strings.Contains(kept, "my_filter") {
		t.Errorf("the lines above the search are neither in the output nor carried")
	}
}

func TestTotalOnly(t *testing.T) {
	request := Request{ID: 7, Source: "kql", Target: "spl", Query: `T | where User == "admin"`}
	proven, none := ConvertWith(request, ProvenFirst)
	if proven.Tier != 1 || none != nil {
		t.Errorf("proven first: tier %d, translation %v; want tier 1 and none", proven.Tier, none)
	}
	if !reflect.DeepEqual(proven, Convert(request)) {
		t.Errorf("Convert is not ConvertWith(ProvenFirst):\n%+v\n%+v", Convert(request), proven)
	}
	total, out := ConvertWith(request, TotalOnly)
	if total.Tier != 2 || total.ID != 7 || total.Output == "" || out == nil || out.Text != total.Output {
		t.Errorf("total only: tier %d, output %q, translation %+v; want tier 2 and the translation of the output", total.Tier, total.Output, out)
	}

	refused := Request{Source: "spl", Target: "kql", Query: "index=main | transaction host maxspan=5m"}
	both, behind := ConvertWith(refused, ProvenFirst)
	if both.Tier != 2 || behind == nil || behind.Text != both.Output || len(behind.Carried) != len(both.Carried) {
		t.Errorf("refused by the proven tier: tier %d, translation %+v; want the translation behind the answer", both.Tier, behind)
	}

	settled := map[string]Request{
		"no query":         {Source: "kql", Target: "spl", Query: "  "},
		"unknown language": {Source: "sql", Target: "spl", Query: "x"},
		"oversized":        {Source: "kql", Target: "spl", Query: "T | where a == \"" + strings.Repeat("x", SourceByteLimit("kql")) + "\""},
		"not UTF-8":        {Source: "kql", Target: "spl", Query: "T | where a == \"\xff\""},
	}
	for name, request := range settled {
		got, out := ConvertWith(request, TotalOnly)
		if want := Convert(request); !reflect.DeepEqual(got, want) || out != nil {
			t.Errorf("%s: total only answers %+v with translation %v; want Convert's answer %+v and none", name, got, out, want)
		}
	}
	if got := Convert(settled["not UTF-8"]); got.Status != "error" || got.Diagnostics[0].Code != "invalid-utf8" {
		t.Errorf("not UTF-8: %+v", got)
	}

	same := Request{Source: "kql", Target: "kql", Query: `T | where User == "admin"`}
	if got, _ := ConvertWith(same, TotalOnly); got.Status != "success" || got.Output != same.Query {
		t.Errorf("same language, total only: %+v", got)
	}
}
