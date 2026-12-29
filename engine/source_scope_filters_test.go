package converter

import (
	"fmt"
	"strings"
	"testing"
)

// Catch source selection being dropped or the original no-filter UNION being
// refused despite an explicit, source-preserving native metadata-field mapping.
func TestReportedKQLSourceUnionAcrossFilterTargets(t *testing.T) {
	for _, tc := range []struct{ target, want string }{
		{"sigma", "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    YOUR_SOURCE_FIELD|cased: \"YOUR_SOURCE_1\"\n  s1:\n    YOUR_SOURCE_FIELD|cased: \"YOUR_SOURCE_2\"\n  condition: (s0 or s1)\n"},
		{"eql", `any where (YOUR_SOURCE_FIELD == "YOUR_SOURCE_1" or YOUR_SOURCE_FIELD == "YOUR_SOURCE_2")`},
		{"fql", `(YOUR_SOURCE_FIELD:['YOUR_SOURCE_1'],YOUR_SOURCE_FIELD:['YOUR_SOURCE_2'])`},
		{"leql", `where((YOUR_SOURCE_FIELD = "YOUR_SOURCE_1" OR YOUR_SOURCE_FIELD = "YOUR_SOURCE_2"))`},
	} {
		t.Run(tc.target, func(t *testing.T) {
			const query = "DeviceEvents\n| union Foo"
			r := convertProven(Request{Source: "kql", Target: tc.target, Query: query})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("reported source UNION: %+v; want %q", r, tc.want)
			}
			mapping := ""
			for _, d := range r.Diagnostics {
				if d.Code == "data-source-mapping" {
					mapping = d.Message
				}
			}
			for _, required := range []string{"YOUR_SOURCE_FIELD", "DeviceEvents", "Foo", "YOUR_SOURCE_1", "YOUR_SOURCE_2", "non-null", "scalar", "disjoint", "identical complete field schemas", "field presence", "null/empty-string", "missing-string", "type-suffixed"} {
				if !strings.Contains(mapping, required) {
					t.Fatalf("missing mapping obligation %q: %s", required, mapping)
				}
			}
			p := parseWithTimeout(tc.target, r.Output)
			if !p.complete || len(p.stages) != 1 {
				t.Fatalf("unverified target: %+v", p)
			}
			rows := []planRow{
				{"id": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
				{"id": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
				{"id": 2, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"},
				{"id": 3, "YOUR_SOURCE_FIELD": "UNRELATED"},
				{"id": 4}, {"id": 5, "YOUR_SOURCE_FIELD": nil},
				{"id": 6, "YOUR_SOURCE_FIELD": "your_source_1"},
			}
			predicate := scopeReadNative(t, tc.target, r.Output)
			got := []planRow{}
			for _, row := range rows {
				if predicate(row) == 1 {
					got = append(got, row)
				}
			}
			assertPlanRows(t, got, []planRow{{"id": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"id": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"id": 2, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"}})
		})
	}
}

func TestSourceScopeExpansionBudgetBeforeReadyPlan(t *testing.T) {
	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("Source%d", i)
	}
	query := "union " + strings.Join(names, ",") + ` | where message == "` + strings.Repeat("a", 8192) + `"`
	p := parseWithTimeout("kql", query)
	if !p.complete {
		t.Fatal("resource specimen needs a complete original source")
	}
	defer func() {
		r := recover()
		if _, ok := r.(*conversionResourceError); !ok {
			t.Fatalf("known oversized target plan was not stopped before expansion: %v", r)
		}
	}()
	_, _, err := lowerFilterSourceUnion(p, "leql")
	if err != nil {
		t.Fatalf("source specimen was refused for another reason: %v", err)
	}
}

func TestSourceScopeBudgetUsesCompactNumericSpelling(t *testing.T) {
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("Dataset%d", i)
	}
	query := "union " + strings.Join(names, ",") + " | where x==0x" + strings.Repeat("0", 4096) + "1"
	r := convertProven(Request{Source: "kql", Target: "eql", Query: query})
	if r.Status != "warning" || r.Reportable || !strings.Contains(r.Output, "x == 1") {
		t.Fatalf("compact exact numeric output was overcharged: %+v", r)
	}
	predicate := scopeReadNative(t, "eql", r.Output)
	if predicate(planRow{"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}) != 1 || predicate(planRow{"x": 2, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}) == 1 {
		t.Fatal("normalization changed the number")
	}
	// The native parser already normalizes this specimen. Also exercise the
	// lowerer's valid exact-number IR contract without relying on that upstream
	// normalization: equivalent long spelling must not consume output bytes.
	plan := parseWithTimeout("kql", query)
	if !plan.complete || len(plan.stages) != 1 {
		t.Fatal("invalid original numeric fixture")
	}
	plan.stages[0].expression.value = "0x" + strings.Repeat("0", 4096) + "1"
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("valid compact numeric IR was overcharged: %v", r)
		}
	}()
	lowered, _, err := lowerFilterSourceUnion(plan, "leql")
	if err != nil {
		t.Fatal(err)
	}
	if scopeReadNative(t, "leql", emitQuery(lowered, "leql"))(planRow{"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}) != 1 {
		t.Fatal("compact numeric IR changed value")
	}
}

func TestSourceScopeNativeReaderRejectsUnmodeledDeadSyntax(t *testing.T) {
	for _, tc := range []struct{ language, query string }{
		{"fql", `YOUR_SOURCE_FIELD:'YOUR_SOURCE_1'`},
		{"fql", `YOUR_SOURCE_FIELD:['YOUR_SOURCE_1','YOUR_SOURCE_2']`},
		{"sigma", "title: x\nlogsource: {}\ndetection:\n  s:\n    x: [1, 2]\n  condition: s\n"},
		{"sigma", "title: x\nlogsource: {}\ndetection:\n  s:\n    x: {unknown: 1}\n  condition: s\n"},
		{"sigma", "title: x\nlogsource: {}\ndetection:\n  s:\n    x: true\n  condition: s\n"},
		{"eql", `any where x == 1 | unsupported`},
		{"sigma", "title: x\nlogsource: {product: windows}\ndetection:\n  s:\n    x: 1\n  condition: s\n"},
		{"sigma", "title: x\nlogsource: {}\ndetection:\n  s:\n    x: 1\n  condition: s\n---\nunknown: true\n"},
	} {
		if _, err := scopeCompileNative(tc.language, tc.query); err == nil {
			t.Fatalf("unmodeled syntax accepted before empty-row evaluation: %s %s", tc.language, tc.query)
		}
	}
}

func TestSourceScopeBranchOwnershipAndLiteralBags(t *testing.T) {
	for _, source := range []struct{ language, query string }{
		{"kql", `DeviceEvents | where x==1 | union (Foo | where x==2) | where y==3`},
		{"kql", `union (DeviceEvents | where x==1),(Foo | where x==2) | where y==3`},
		{"spl", `search index=alpha | where x=1 | union [search index=beta | where x=2] | where y=3`},
	} {
		for _, target := range []string{"sigma", "eql", "fql", "leql"} {
			t.Run(source.language+target+source.query, func(t *testing.T) {
				r := convertProven(Request{Source: source.language, Target: target, Query: source.query})
				if r.Status != "warning" || r.Reportable {
					t.Fatalf("owned branch filters not translated: %+v", r)
				}
				predicate := scopeReadNative(t, target, r.Output)
				rows := []planRow{
					{"id": 1, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
					{"id": 1, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
					{"id": 2, "x": 2, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
					{"id": 3, "x": 1, "y": 4, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"},
					{"id": 4, "x": 2, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"},
					{"id": 5, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"},
					{"id": 6, "x": 2, "y": 4, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"},
					{"id": 7, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "UNRELATED"},
				}
				got := []planRow{}
				for _, row := range rows {
					if predicate(row) == 1 {
						got = append(got, row)
					}
				}
				assertPlanRows(t, got, []planRow{{"id": 1, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"id": 1, "x": 1, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"id": 4, "x": 2, "y": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"}})
			})
		}
	}
}

func TestSourceScopeRepeatedSourceDisjointnessAndNativePreservation(t *testing.T) {
	for _, target := range []string{"sigma", "eql", "fql", "leql"} {
		for _, source := range []struct{ language, query string }{
			{"kql", `DeviceEvents | where x==1 | union (DeviceEvents | where not(x==1) and x==2)`},
			{"spl", `search index=alpha | where x=1 | union [search index=ALPHA | where NOT x=1 AND x=2]`},
		} {
			r := convertProven(Request{Source: source.language, Target: target, Query: source.query})
			if r.Status != "warning" || r.Reportable {
				t.Fatalf("disjoint repeated source %s: %+v", target, r)
			}
			if strings.Contains(r.Output, "YOUR_SOURCE_2") {
				t.Fatal("one physical source allocated twice")
			}
			predicate := scopeReadNative(t, target, r.Output)
			for _, row := range []planRow{{"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": 2, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": 3, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": nil, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}} {
				want := row["x"] == 1 || row["x"] == 2
				if (predicate(row) == 1) != want {
					t.Fatalf("repeated-source row %v changed: %s", row, r.Output)
				}
			}
		}
		for _, query := range []string{`DeviceEvents | union DeviceEvents`, `DeviceEvents | where x==1 | union (DeviceEvents | where x==1)`} {
			r := convertProven(Request{Source: "kql", Target: target, Query: query})
			if r.Status != "unsupported" || r.Output != "" || !r.Reportable {
				t.Fatalf("duplicate rows silently removed: %+v", r)
			}
			n := convertProven(Request{Source: "kql", Target: "kql", Query: query})
			if n.Status != "success" || n.Output != query {
				t.Fatalf("native UNION bytes changed: %+v", n)
			}
		}
	}
}

func TestSourceScopePlaceholderCollisionAndStageRetention(t *testing.T) {
	for _, target := range []string{"sigma", "eql", "fql", "leql"} {
		r := convertProven(Request{Source: "kql", Target: target, Query: `DeviceEvents | where YOUR_SOURCE_FIELD==1 | union Foo`})
		if r.Status != "warning" || !strings.Contains(r.Output, "YOUR_SOURCE_FIELD_2") {
			t.Fatalf("discriminator overwrote authored field: %+v", r)
		}
		predicate := scopeReadNative(t, target, r.Output)
		for _, row := range []planRow{{"YOUR_SOURCE_FIELD": 1, "YOUR_SOURCE_FIELD_2": "YOUR_SOURCE_1"}, {"YOUR_SOURCE_FIELD": 2, "YOUR_SOURCE_FIELD_2": "YOUR_SOURCE_1"}, {"YOUR_SOURCE_FIELD": 2, "YOUR_SOURCE_FIELD_2": "YOUR_SOURCE_2"}} {
			want := row["YOUR_SOURCE_FIELD"] == 1 || row["YOUR_SOURCE_FIELD_2"] == "YOUR_SOURCE_2"
			if (predicate(row) == 1) != want {
				t.Fatalf("placeholder collision changed row %v: %s", row, r.Output)
			}
		}
		for _, query := range []string{`DeviceEvents | union (Foo | extend y=1)`, `DeviceEvents | union Foo | project x`, `DeviceEvents | union Foo | sort by x asc`} {
			r := convertProven(Request{Source: "kql", Target: target, Query: query})
			if r.Output != "" || r.Status != "unsupported" {
				t.Fatalf("tabular stage discarded: %+v", r)
			}
		}
	}
}
