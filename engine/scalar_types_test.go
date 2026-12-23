package converter

import (
	"strings"
	"testing"
)

// Expected spellings follow the backend function contracts, not our parser's
// permissive grammar: classic SPL eval cannot assign Boolean results; Kusto
// bin/floor requires a bin-size argument; SPL + can concatenate two strings.
func TestScalarBackendTypeContracts(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"spl", "kql", `search index=a | eval s="x"+"y" | table s`, `Source | extend s=strcat("x", "y") | project s`},
		{"spl", "kql", `search index=a | eval s="x", joined=s+"y" | table joined`, `Source | extend s="x" | extend joined=strcat(s, "y") | project joined`},
		{"spl", "kql", `search index=a | eval s="x" | eval joined=s+"y" | table joined`, `Source | extend s="x" | extend joined=strcat(s, "y") | project joined`},
		{"kql", "spl", `T | extend name="x" | extend label=strcat("id-", name) | project label`, `search index=YOUR_INDEX | eval name="x" | eval label=("id-" . name) | table label`},
		{"spl", "kql", `search index=a | eval name="X", s=lower(name), n=len(s) | table s n`, `Source | extend name="X" | extend s=tolower(name) | extend n=strlen(s) | project s, n`},
		{"spl", "kql", `search index=a | eval n='process.name' | table n`, `Source | extend n=["process.name"] | project n`},
		{"spl", "kql", `search index=a | eval n='true' | table n`, `Source | extend n=["true"] | project n`},
		{"spl", "kql", `search index=a | eval n='null' | table n`, `Source | extend n=["null"] | project n`},
		{"kql", "spl", `T | extend s="old" | extend s=1, joined=strcat(s, "y") | project joined`, `search index=YOUR_INDEX | eval s="old" | eval joined=(s . "y") | eval s=1 | table joined`},
		{"spl", "kql", `search index=a | eval n=floor(1.5) | table n`, `Source | extend n=bin(1.5, 1) | project n`},
		{"kql", "spl", `T | extend n=bin(1.5, 1) | project n`, `search index=YOUR_INDEX | eval n=floor(1.5) | table n`},
		{"kql", "spl", `T | extend n=floor(1.5, 1) | project n`, `search index=YOUR_INDEX | eval n=floor(1.5) | table n`},
		{"spl", "kql", `search index=a | eval n=x+1 | table n`, `Source | extend n=(x + 1) | project n`},
		{"kql", "spl", `T | extend s=strcat("x") | project s`, `search index=YOUR_INDEX | eval s="x" | table s`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Output != f.want || r.Status != "warning" {
				t.Fatalf("backend scalar contract: %+v; want %q", r, f.want)
			}
		})
	}
}
func TestScalarNeverGuessesBackendTypeOrFunctionPolicy(t *testing.T) {
	for _, f := range []struct{ source, target, query string }{
		{"kql", "spl", `T | extend b=true | project b`},
		{"kql", "spl", `T | extend b=false | project b`},
		{"spl", "kql", `search index=a | eval n=x+y | table n`},
		{"spl", "kql", `search index=a | eval s="x"+1 | table s`},
		{"spl", "kql", `search index=a | eval s=lower(1) | table s`},
		{"spl", "kql", `search index=a | eval s=lower() | table s`},
		{"spl", "kql", `search index=a | eval s=lower("x", "y") | table s`},
		{"spl", "kql", `search index=a | eval n=floor() | table n`},
		{"spl", "kql", `search index=a | eval s=lower(name) | table s`},
		{"spl", "kql", `search index=a | eval n=len(name) | table n`},
		{"spl", "kql", `search index=a | eval s="x" | eval s=1, joined=s+"y" | table joined`},
		{"spl", "kql", `search index=a | eval s=name."x" | table s`},
		{"kql", "spl", `T | extend s=strcat("x", name) | project s`},
		{"kql", "spl", `T | extend s=strcat("x", 1) | project s`},
		{"kql", "spl", `T | extend s=tolower(name) | project s`},
		{"kql", "spl", `T | extend name="x", s=strcat("prefix-", name) | project s`},
		{"kql", "spl", `T | extend s=tolower(1) | project s`},
		{"kql", "spl", `T | extend n=floor(1.5) | project n`},
		{"kql", "spl", `T | extend n=bin(1.5, 2) | project n`},
		{"kql", "spl", `T | extend s=strcat() | project s`},
		{"kql", "spl", `T | extend s=strcat(` + strings.Repeat(`"x",`, 64) + `"x") | project s`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Output != "" {
				t.Fatalf("unproved scalar typing was emitted: %+v", r)
			}
			for _, d := range r.Diagnostics {
				if d.Code == "engine-failure" {
					t.Fatalf("scalar arity refusal panicked: %+v", r)
				}
			}
		})
	}
}
