package converter

import (
	"context"
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
)

func TestKQLStructuredFieldAccessNeedsExplicitSchemaMapping(t *testing.T) {
	for _, query := range []string{
		`T | where p.n == 1`, `T | where p["n"] == 1`, `T | where x == p.n`,
		`T | where p.true == 1`, `T | where p.false == 1`, `T | where x == p.true`, `T | where isnull(p.false)`,
		`T | where isnull(p.n)`, `T | where isnotnull(p["n"])`,
		`T | where ["p"].n == 1`,
		`T | where ["p.n"] == 1 | where p.n == 2`,
		`T | where p.n == 1 | where ["p.n"] == 2`,
		`T | where p.n == 1 or ["p.n"] == 2`,
		`T | sort by p.n asc`,
		`T | summarize n=count() by p.n`,
		`T | project p.n`,
		`T | where isnotnull(p.n) | summarize n=count() by ["p.n"]`,
		`union (T1 | where ["p.n"]==1),(T2 | where p.n==1)`,
		`T1 | project key,a | join kind=inner (T2 | where p.n==1 | sort by record_id asc | take 7 | project key,b) on key`,
	} {
		t.Run(query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
			if r.Output != "" || r.Status != "unsupported" || len(r.Diagnostics) == 0 || !strings.Contains(strings.ToLower(r.Diagnostics[0].Message), "schema mapping") {
				t.Fatalf("structured access flattened or unclassified: %+v", r)
			}
			same := convertProven(Request{Source: "kql", Target: "kql", Query: query})
			if same.Output != query || same.Status != "success" {
				t.Fatalf("native complete source lost exact passthrough: %+v", same)
			}
		})
	}
}
func TestKQLAccessorTokensRetainRootAndSelectorIdentity(t *testing.T) {
	for _, f := range []struct {
		text, root, kind, value string
	}{
		{`p.n`, "p", "member", "n"},
		{`p["n"]`, "p", "member", "n"},
		{`["p"].n`, "p", "member", "n"},
		{`["p"]["n"]`, "p", "member", "n"},
		{`dict.['where']`, "dict", "member", "where"},
		{`dict['where']`, "dict", "member", "where"},
		{`dict[col]`, "dict", "computed", ""},
		{`arr[index]`, "arr", "computed", ""},
		{`arr[(-1)]`, "arr", "computed", ""},
		{`p /* comment */ . n`, "p", "member", "n"},
	} {
		t.Run(f.text, func(t *testing.T) {
			accesses, err := kqlStageFieldAccesses(context.Background(), kql.DataflowStage{Command: "where", Source: "where " + f.text + " == 1"})
			if err != nil || len(accesses) != 1 || accesses[0].root != f.root || !accesses[0].rootKnown || len(accesses[0].selectors) != 1 {
				t.Fatalf("access identity lost: %#v; %v", accesses, err)
			}
			s := accesses[0].selectors[0]
			if s.kind != f.kind || (f.value != "" && s.value != f.value) {
				t.Fatalf("selector identity lost: %#v", s)
			}
		})
	}
}
func TestKQLAccessIdentityMatchesAuthoredNestedAndFlatRow(t *testing.T) {
	row := map[string]any{"p": map[string]any{"n": 1}, "p.n": 2}
	for _, f := range []struct {
		text string
		want int
	}{{`p.n`, 1}, {`p["n"]`, 1}, {`["p.n"]`, 2}} {
		accesses, err := kqlStageFieldAccesses(context.Background(), kql.DataflowStage{Command: "where", Source: "where " + f.text + " == 1"})
		if err != nil || len(accesses) != 1 || !accesses[0].rootKnown {
			t.Fatalf("unverified source access: %#v; %v", accesses, err)
		}
		a := accesses[0]
		value := row[a.root]
		for _, s := range a.selectors {
			if s.kind != "member" || !s.known {
				t.Fatalf("fixture accessor not a member: %#v", s)
			}
			value = value.(map[string]any)[s.value]
		}
		if value != f.want {
			t.Fatalf("%s selected %v, want %v", f.text, value, f.want)
		}
	}
}
func TestKQLNativeNestedAccessUsesIdentityAndRequiresTargetSchemaMapping(t *testing.T) {
	const query = `T | where ["p"]["n"] == 1`
	if complete, problems := CheckCompleteness("kql", query); !complete {
		t.Fatalf("native nested access is complete: %v", problems)
	}
	same := convertProven(Request{Source: "kql", Target: "kql", Query: query})
	if same.Output != query || same.Status != "success" {
		t.Fatalf("native-complete identity source lost exact passthrough: %+v", same)
	}
	cross := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if cross.Output != "" || cross.Status != "unsupported" || len(cross.Diagnostics) == 0 || !strings.Contains(strings.ToLower(cross.Diagnostics[0].Message), "schema mapping") {
		t.Fatalf("native nested access flattened without a target schema mapping: %+v", cross)
	}
}
func TestKQLFlatDottedColumnsKeepTheirIdentity(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | where ["p.n"] == 1`, `search index=YOUR_INDEX | where 'p.n' = 1`},
		{"kql", "spl", `T | where x == ["p.n"]`, `search index=YOUR_INDEX | where x = 'p.n'`},
		{"kql", "spl", `T | where isnull(["p.n"])`, `search index=YOUR_INDEX | where isnull('p.n')`},
		{"kql", "spl", `T | where ["p.n"]==1 or ["p.n"]==2`, `search index=YOUR_INDEX | where ('p.n' = 1 OR 'p.n' = 2)`},
		{"kql", "spl", `T | where p == "literal.dots"`, `search index=YOUR_INDEX | where p = "literal.dots"`},
		{"kql", "spl", `T | where p == @"literal.dots"`, `search index=YOUR_INDEX | where p = "literal.dots"`},
		{"spl", "kql", `search index=a | where 'p.n'=1`, `Source | where ["p.n"] == 1`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Output != f.want || r.Status != "warning" {
			t.Fatalf("whole-column access changed: %+v; want %q", r, f.want)
		}
	}
}
