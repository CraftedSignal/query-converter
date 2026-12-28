package converter

import (
	"reflect"
	"strings"
	"testing"
)

func TestUnionMixedLiteralColumnsRequireExplicitSchemaMapping(t *testing.T) {
	for _, fixture := range []struct{ source, target, query string }{
		{"kql", "spl", `union (Left | extend a=1),(Right | extend a="x")`},
		{"kql", "spl", `union (Left | extend a=1),(Right | extend a=1.0)`},
		{"kql", "spl", `union (Left | extend a=-1),(Right | extend a=-1e0)`},
		{"kql", "spl", `union (Left | extend a=1 | sort by record_id asc | take 1 | project a),(Right | extend a="x" | sort by record_id asc | take 1 | project a)`},
		{"kql", "spl", `union (Left | extend a=1),(Right | extend a=2 | union (Third | extend a="x"))`},
		{"kql", "spl", `Left | extend original=1 | project-rename a=original | union (Right | extend original="x" | project-rename a=original)`},
		{"kql", "spl", `Left | extend original=1 | extend a=original | union (Right | extend original="x" | extend a=original)`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | union (Right | extend a="x")`},
		{"kql", "spl", `Left | extend a=1 | project key,a | join kind=inner (Middle | project key,b | sort by key asc | take 1) on key | union (Right | extend a="x" | sort by record_id asc | take 1 | project a)`},
		{"kql", "spl", `Left | extend a=abs(x) | union (Right | extend a="x")`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | extend a=abs(a) | union (Right | extend a=2.5)`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | extend a=-a | union (Right | extend a=2.5)`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | extend a=a+1 | union (Right | extend a=2.5)`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | extend a=a-1 | union (Right | extend a=2.5)`},
		{"kql", "spl", `Left | extend a=1 | union (Middle | where x==1) | extend a=a*2 | union (Right | extend a=2.5)`},
		{"kql", "spl", `union (Left | extend a=strlen("x")),(Right | extend a=1.5)`},
		{"kql", "spl", `union (Left | extend a=ceiling(1.2)),(Right | extend a=1)`},
		{"kql", "spl", `union (Left | extend a=bin(1.2,1)),(Right | extend a=1)`},
		{"kql", "spl", `union (Left | extend a=bin(1,1.0)),(Right | extend a=1)`},
		{"kql", "spl", `union (Left | extend a=floor(1,1e0)),(Right | extend a=1)`},
		{"spl", "kql", `| union [search index=left | eval a=1] [search index=right | eval a="x"]`},
		{"spl", "kql", `| union [search index=left | eval a=1] [search index=right | eval a=1.0]`},
		{"spl", "kql", `search index=left | eval a=1 | table a | append [search index=right | eval a="x" | sort 0 +record_id | head 1 | table a]`},
		{"spl", "kql", `search index=left | eval original=1,a=original | union [search index=right | eval original="x",a=original]`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
			if r.Status != "unsupported" || r.Output != "" || !r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "unsupported-semantics" || !strings.Contains(r.Diagnostics[0].Message, "UNION") || !strings.Contains(r.Diagnostics[0].Message, "type") || !strings.Contains(r.Diagnostics[0].Message, "schema") {
				t.Fatalf("forced UNION column splitting was silently emitted: %+v", r)
			}
			if complete, d := CheckCompleteness(fixture.source, fixture.query); !complete {
				t.Fatalf("valid mixed-type source became incomplete: %+v", d)
			}
			if native := convertProven(Request{Source: fixture.source, Target: fixture.source, Query: fixture.query}); native.Status != "success" || native.Output != fixture.query || native.Reportable {
				t.Fatalf("native UNION preservation changed: %+v", native)
			}
		})
	}
}

func TestUnionLiteralTypeMismatchChangesAuthoredSchemaAndRows(t *testing.T) {
	// Microsoft UNION outer's typed columns are fixed by these authored
	// literals, independently of event values or an external field mapping.
	// KQL 1 is long, "x" is string, and 1.0 is real even when numerically equal.
	for _, fixture := range []struct {
		query, flatTarget string
		wantKQL, wantFlat []planRow
	}{
		{`union (Left | extend a=1),(Right | extend a="x")`, `search index=left | eval a=1 | union [search index=right | eval a="x"]`, []planRow{{"a_long": float64(1)}, {"a_string": "x"}}, []planRow{{"a": float64(1)}, {"a": "x"}}},
		{`union (Left | extend a=1),(Right | extend a=1.0)`, `search index=left | eval a=1 | union [search index=right | eval a=1.0]`, []planRow{{"a_long": float64(1)}, {"a_real": float64(1)}}, []planRow{{"a": float64(1)}, {"a": float64(1)}}},
	} {
		flat := parseWithTimeout("spl", fixture.flatTarget)
		got := runPlanOracle(t, flat, map[string][]planRow{"left": {{}}, "right": {{}}})
		if reflect.DeepEqual(got, fixture.wantKQL) {
			t.Fatal("the independent row fixture failed to expose merged vs typed column identities")
		}
		assertPlanRows(t, got, fixture.wantFlat)
		r := convertProven(Request{Source: "kql", Target: "spl", Query: fixture.query})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("the emitted target cannot have the authored KQL columns %+v: %+v", fixture.wantKQL, r)
		}
	}
}

func TestUnionNumericTransformationRetainsAuthoredTypeWitness(t *testing.T) {
	// Give Middle an explicit long input. Both first-UNION legs then have a
	// long column a, and adding a long preserves it before the real-valued leg.
	query := `Left | extend a=1 | union (Middle | where x==1) | extend a=a+1 | project a | union (Right | extend a=2.5)`
	flat := `search index=left | eval a=1 | union [search index=middle | where x=1] | eval a=a+1 | table a | union [search index=right | eval a=2.5]`
	wantKQL := []planRow{{"a_long": float64(2)}, {"a_long": float64(3)}, {"a_real": float64(2.5)}}
	gotFlat := runPlanOracle(t, parseWithTimeout("spl", flat), map[string][]planRow{
		"left": {{}}, "middle": {{"a": float64(2), "x": float64(1)}}, "right": {{}},
	})
	assertPlanRows(t, gotFlat, []planRow{{"a": float64(2)}, {"a": float64(3)}, {"a": float64(2.5)}})
	if reflect.DeepEqual(gotFlat, wantKQL) {
		t.Fatal("the independently authored typed columns were lost in the row fixture")
	}
	if r := convertProven(Request{Source: "kql", Target: "spl", Query: query}); r.Status != "unsupported" || r.Output != "" || !strings.Contains(r.Diagnostics[0].Message, "UNION") {
		t.Fatalf("numeric transformation erased the witnessed type and changed %+v: %+v", wantKQL, r)
	}
}

func TestUnionCompatibleLiteralTypesRetainBranchesBagsAndMappings(t *testing.T) {
	for _, fixture := range []struct{ source, target, query, want string }{
		{"kql", "spl", `union (Same | extend a=1),(Same | extend a=1)`, `search index=YOUR_INDEX | eval a=1 | union [ search index=YOUR_INDEX | eval a=1 ]`},
		{"kql", "spl", `union (Left | extend a="x"),(Right | extend a="y")`, `search index=YOUR_INDEX_1 | eval a="x" | union [ search index=YOUR_INDEX_2 | eval a="y" ]`},
		{"kql", "spl", `union (Left | extend a=1.5),(Right | extend a=2.5)`, `search index=YOUR_INDEX_1 | eval a=1.5 | union [ search index=YOUR_INDEX_2 | eval a=2.5 ]`},
		{"kql", "spl", `union (Left | extend a=bin(1,1.0)),(Right | extend a=1.5)`, `search index=YOUR_INDEX_1 | eval a=floor(1) | union [ search index=YOUR_INDEX_2 | eval a=1.5 ]`},
		{"spl", "kql", `| union [search index=left | eval a=1] [search index=right | eval a=2]`, `Source_1 | extend a=1 | union (Source_2 | extend a=2)`},
		{"kql", "spl", `Left | extend a=1 | extend a=x | union (Right | extend a="x")`, `search index=YOUR_INDEX_1 | eval a=1 | eval a=x | union [ search index=YOUR_INDEX_2 | eval a="x" ]`},
		{"kql", "spl", `Left | extend a=x | union (Right | extend a=1)`, `search index=YOUR_INDEX_1 | eval a=x | union [ search index=YOUR_INDEX_2 | eval a=1 ]`},
		{"kql", "spl", `Left | extend a=1 | project-away a | union (Right | extend a="x" | sort by record_id asc | take 1)`, `search index=YOUR_INDEX_1 | eval a=1 | fields - a | append [ search index=YOUR_INDEX_2 | eval a="x" | sort 0 -record_id | reverse | head 1 ]`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
			if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
				t.Fatalf("compatible or unknown types acquired a fabricated mismatch: %+v; want %q", r, fixture.want)
			}
		})
	}
	q := `union (Same | extend a=1),(Same | extend a=1)`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: q})
	assertPlanRows(t, runPlanOracle(t, parseWithTimeout("spl", r.Output), map[string][]planRow{"YOUR_INDEX": {{}}}), []planRow{{"a": float64(1)}, {"a": float64(1)}})
}
