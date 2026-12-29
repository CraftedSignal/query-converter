package converter

import (
	"context"
	"strconv"
	"testing"
)

func TestNullTruthPoliciesHaveIndependentExpectedTargets(t *testing.T) {
	for _, tt := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | where x != 1`, `search index=YOUR_INDEX | where (isnull(x) OR x != 1)`},
		{"kql", "spl", `T | where isnull(x) and x != 1`, `search index=YOUR_INDEX | where (isnull(x) AND (isnull(x) OR x != 1))`},
		{"spl", "kql", `search index=a | where NOT (x=1)`, `Source | where (not (isnull(x)) and not (x == 1))`},
		{"spl", "kql", `search index=a | where isnull(x) AND NOT (x=1)`, `Source | where (isnull(x) and (not (isnull(x)) and not (x == 1)))`},
		{"sigma", "spl", "detection:\n  s:\n    x: 1\n  condition: not s\n", `search index=YOUR_INDEX | where (isnull(x) OR NOT (x = 1))`},
		{"spl", "kql", `search index=a NOT x=1`, `Source | where not (x == 1)`},
	} {
		t.Run(tt.source+"-"+tt.target+"-"+tt.query, func(t *testing.T) {
			r := convertProven(Request{Source: tt.source, Target: tt.target, Query: tt.query})
			if r.Status != "warning" || r.Output != tt.want {
				t.Fatalf("got%+v, want%q", r, tt.want)
			}
		})
	}
}

func TestDottedSPLFilterFieldsAreQuotedAsFields(t *testing.T) {
	r := convertProven(Request{Source: "sigma", Target: "spl", Query: "detection:\n  s:\n    process.name|cased: cmd.exe\n  condition: s\n"})
	if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | where 'process.name' = "cmd.exe"` {
		t.Fatalf("dotted field became concatenation: %+v", r)
	}
}

func TestSigmaInequalityUsesItsTypedModifierAndNullPolicy(t *testing.T) {
	for _, tt := range []struct{ source, query, want string }{
		{"spl", `search index=a | where x != 1`, "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    x: null\n  s1:\n    x|neq: 1\n  condition: (not (s0) and s1)\n"},
		{"kql", `T | where x != 1`, "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    x|neq: 1\n  condition: s0\n"},
	} {
		r := convertProven(Request{Source: tt.source, Target: "sigma", Query: tt.query})
		if r.Status != "warning" || r.Output != tt.want {
			t.Fatalf("typed inequality lost: %+v want%q", r, tt.want)
		}
	}
}

func TestCaseInsensitiveInequalityRetainsMatchingAndNullPolicy(t *testing.T) {
	r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | where user !~ "Alice"`})
	if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | where (isnull(user) OR NOT (match(user, "(?is)\\AAlice\\z")))` {
		t.Fatalf("case-folded inequality lost: %+v", r)
	}
	sigma := convertProven(Request{Source: "kql", Target: "sigma", Query: `T | where user !~ "a*b?"`})
	want := "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    user|re: \"(?is)\\\\Aa\\\\*b\\\\?\\\\z\"\n  condition: not (s0)\n"
	if sigma.Status != "warning" || sigma.Output != want {
		t.Fatalf("literal wildcard inequality became a pattern: %+v want%q", sigma, want)
	}
}

func TestNullableFieldReferencesPreserveAuthoredRows(t *testing.T) {
	one, two := 1, 2
	values := []*int{nil, &one, &two}
	for _, query := range []string{`T | where a != b`, `T | where not (a == b)`} {
		for _, target := range []string{"spl", "sigma"} {
			r := convertProven(Request{Source: "kql", Target: target, Query: query})
			if r.Status != "warning" {
				t.Fatalf("fieldref %s: %+v", target, r)
			}
			p := parseSource(context.Background(), target, r.Output)
			for _, a := range values {
				for _, b := range values {
					// Independently authored Kusto selection: exactly one null
					// differs; two nulls are unknown and do not select a row.
					want := a == nil && b != nil || b == nil && a != nil || a != nil && b != nil && *a != *b
					event := map[string]*int{"a": a, "b": b}
					got := evaluateNativeNullFixture(t, p.stages[0].expression, target, event)
					if (got == 1) != want {
						t.Fatalf("%s query%q a%v b%v selected%t want%t output%q", target, query, a, b, got == 1, want, r.Output)
					}
				}
			}
		}
	}
}

// Test-only three-valued interpreter for the finite emitted native grammar.
// It uses no production null policy, lowering, truth proof or matching helper.
func evaluateNativeNullFixture(t *testing.T, f *filter, language string, event map[string]*int) int {
	t.Helper()
	if f.op == "not" {
		v := evaluateNativeNullFixture(t, f.children[0], language, event)
		if v == 2 {
			return 2
		}
		return 1 - v
	}
	if f.op == "and" || f.op == "or" {
		unknown := false
		for _, c := range f.children {
			v := evaluateNativeNullFixture(t, c, language, event)
			if f.op == "and" && v == 0 {
				return 0
			}
			if f.op == "or" && v == 1 {
				return 1
			}
			unknown = unknown || v == 2
		}
		if unknown {
			return 2
		}
		if f.op == "and" {
			return 1
		}
		return 0
	}
	x := event[f.field]
	if f.op == "isnull" {
		if x == nil {
			return 1
		}
		return 0
	}
	var y *int
	if f.kind == "field" {
		y = event[f.value]
	} else if f.kind == "number" {
		n, err := strconv.Atoi(f.value)
		if err != nil {
			t.Fatal(err)
		}
		y = &n
	} else {
		t.Fatalf("unmodeled operand: %+v", f)
	}
	if x == nil || y == nil {
		if language == "sigma" {
			return 0
		}
		if language == "kql" && ((x == nil) != (y == nil)) {
			if f.op == "eq" {
				return 0
			}
			if f.op == "ne" {
				return 1
			}
		}
		return 2
	}
	match := false
	switch f.op {
	case "eq":
		match = *x == *y
	case "ne":
		match = *x != *y
	case "gt":
		match = *x > *y
	case "ge":
		match = *x >= *y
	case "lt":
		match = *x < *y
	case "le":
		match = *x <= *y
	default:
		t.Fatalf("unmodeled operator:%+v", f)
	}
	if match {
		return 1
	}
	return 0
}
