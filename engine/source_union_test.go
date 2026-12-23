package converter

import (
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
)

func TestMultiKeySortEmitsSPLCommaGrammar(t *testing.T) {
	for _, fixture := range []struct{ source, query, want string }{
		{"kql", `T | sort by timestamp asc, record_id asc | take 7`, `search index=YOUR_INDEX | sort 0 -timestamp, -record_id | reverse | head 7`},
		{"eql", `any where x == 1 | sort timestamp, -record_id | head 7`, `search index=YOUR_INDEX | where x = 1 | sort 0 +timestamp, -record_id | head 7`},
	} {
		t.Run(fixture.source, func(t *testing.T) {
			response := convertProven(Request{Source: fixture.source, Target: "spl", Query: fixture.query})
			if response.Status != "warning" || response.Output != fixture.want || response.Reportable {
				t.Fatalf("multi-key ordering lost: %+v; want %q", response, fixture.want)
			}
		})
	}
}

func TestPlainKQLUnionMapsEverySourceToSPL(t *testing.T) {
	for _, fixture := range []struct {
		query, want string
		mapping     []string
	}{
		{`union SecurityEvent, SigninLogs | where EventID == 4625`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | where EventID = 4625`, []string{`"SecurityEvent" to YOUR_INDEX_1`, `"SigninLogs" to YOUR_INDEX_2`}},
		{`SecurityEvent | union SigninLogs, AuditLogs | where x == 1`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2 OR index=YOUR_INDEX_3) | where x = 1`, []string{`"SecurityEvent" to YOUR_INDEX_1`, `"SigninLogs" to YOUR_INDEX_2`, `"AuditLogs" to YOUR_INDEX_3`}},
		{`union SecurityEvent, SigninLogs`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2)`, []string{`"SecurityEvent" to YOUR_INDEX_1`, `"SigninLogs" to YOUR_INDEX_2`}},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			response := convertProven(Request{Source: "kql", Target: "spl", Query: fixture.query})
			if response.Status != "warning" || response.Output != fixture.want || response.Reportable {
				t.Fatalf("union scope lost: %+v; want %q", response, fixture.want)
			}
			assertUnionMapping(t, response, fixture.mapping)
		})
	}
}

func TestKQLUnionPreservesOrderedOperations(t *testing.T) {
	for _, fixture := range []struct{ query, want string }{
		{`union T1,T2 | where score > 1 | where score < 3 | sort by timestamp asc, record_id asc | take 7`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | where (score > 1 AND score < 3) | sort 0 -timestamp, -record_id | reverse | head 7`},
		{`T1 | union T2 | sort by timestamp asc, record_id asc | take 7 | where score > 1 | project score, record_id`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | sort 0 -timestamp, -record_id | reverse | head 7 | where score > 1 | table score record_id`},
		{`union T1,T2 | project x,y | where x == 1`, `search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2) | table x y | where x = 1`},
	} {
		response := convertProven(Request{Source: "kql", Target: "spl", Query: fixture.query})
		if response.Status != "warning" || response.Output != fixture.want {
			t.Fatalf("union stages changed: %q: %+v; want %q", fixture.query, response, fixture.want)
		}
	}
}

func TestPositiveSPLIndexUnionMapsToKQL(t *testing.T) {
	for _, fixture := range []struct{ query, want string }{
		{`search (index=security OR index=identity) | where x = 1`, `union Source_1, Source_2 | where x == 1`},
		{`search (index=security OR index=identity) (x=1 OR y=2)`, `union Source_1, Source_2 | where (x == 1 or y == 2)`},
		{`search (index=security OR index=identity) | sort 0 +timestamp, -record_id | head 7 | where x = 1`, `union Source_1, Source_2 | sort by timestamp asc nulls last, record_id desc | take 7 | where x == 1`},
		{`search (index=security OR index=identity)`, `union Source_1, Source_2`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			response := convertProven(Request{Source: "spl", Target: "kql", Query: fixture.query})
			if response.Status != "warning" || response.Output != fixture.want || response.Reportable {
				t.Fatalf("index union changed: %+v; want %q", response, fixture.want)
			}
			assertUnionMapping(t, response, []string{`"security" to Source_1`, `"identity" to Source_2`})
		})
	}
}

func assertUnionMapping(t *testing.T, response Response, expected []string) {
	t.Helper()
	mapping := ""
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.Code == "data-source-mapping" {
			mapping = diagnostic.Message
		}
	}
	for _, text := range append(expected, "distinct", "schema", "types") {
		if !strings.Contains(mapping, text) {
			t.Fatalf("missing explicit union mapping %q: %q", text, mapping)
		}
	}
}

// Keep the original refusal specimens as source-preserving native positives.
func TestUnionRetainsSourceSelectionInFilterTargets(t *testing.T) {
	for _, source := range []struct{ language, query string }{
		{"kql", `union T1,T2 | where x == 1`},
		{"spl", `search (index=a OR index=b) | where x = 1`},
	} {
		for _, target := range []string{"eql", "sigma", "fql", "leql"} {
			response := convertProven(Request{Source: source.language, Target: target, Query: source.query})
			if response.Status != "warning" || response.Output == "" || response.Reportable {
				t.Fatalf("source union not translated for %s -> %s: %+v", source.language, target, response)
			}
			predicate := scopeReadNative(t, target, response.Output)
			rows := []planRow{{"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"}, {"x": 2, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": 1, "YOUR_SOURCE_FIELD": "OTHER"}}
			got := []planRow{}
			for _, row := range rows {
				if predicate(row) == 1 {
					got = append(got, row)
				}
			}
			assertPlanRows(t, got, []planRow{{"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_1"}, {"x": 1, "YOUR_SOURCE_FIELD": "YOUR_SOURCE_2"}})
		}
	}
}

func TestKQLUnionRejectsUnrecoverableEnvelopes(t *testing.T) {
	for _, query := range []string{
		`union kind=inner T1,T2 | where x == 1`,
		`union kind=outer T1,T2 | where x == 1`,
		`union withsource=origin T1,T2 | where x == 1`,
		`union isfuzzy=true T1,T2 | where x == 1`,
		`union hint.concurrency=2 T1,T2 | where x == 1`,
		`T1 | sort by x asc | union T2 | where x == 1`,
		`union T*,T2 | where x == 1`,
		`union database("D").T1,T2 | where x == 1`,
		`let A=T1; union A,T2 | where x == 1`,
		`union T1,T2 | join (T3) on x | where x == 1`,
	} {
		response := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if response.Output != "" || response.Status == "success" || response.Status == "warning" {
			t.Fatalf("unsafe union envelope accepted: %s: %+v", query, response)
		}
	}
}

func TestSPLUnionRejectsMixedAndAmbiguousScopes(t *testing.T) {
	for _, query := range []string{
		`search (index=a OR x=1)`,
		`search NOT (index=a OR index=b) | where x=1`,
		`search (index=a* OR index=b) | where x=1`,
		`search (index=a OR index=b) | sort 0 x | head 7 | search index=c`,
	} {
		response := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if response.Output != "" || response.Status == "success" || response.Status == "warning" {
			t.Fatalf("unsafe index envelope accepted: %s: %+v", query, response)
		}
	}
}

// Retain the original refusal specimens as positive semantic assertions now
// that source-local filters and contradictory finite intersections are modeled.
func TestSPLPreviouslyRefusedFiniteScopesPreserveRows(t *testing.T) {
	for _, tc := range []struct {
		query, want string
		rows        []planRow
	}{
		{`search ((index=a x=1) OR (index=b x=2))`, `Source_1 | where x == 1 | union (Source_2 | where x == 2)`, []planRow{{"x": float64(1)}, {"x": float64(1)}, {"x": float64(2)}}},
		{`search (index=a OR index=b) index=c | where x=1`, `Source | take 0 | where x == 1`, []planRow{}},
		{`search index=a index=b | where x=1`, `Source | take 0 | where x == 1`, []planRow{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("original finite source case is not represented: %+v; want %q", r, tc.want)
			}
			data := map[string][]planRow{
				"Source": {{"x": float64(1)}}, "Source_1": {{"x": float64(1)}, {"x": float64(1)}, {"x": float64(2)}},
				"Source_2": {{"x": float64(1)}, {"x": float64(2)}}, "Unrelated": {{"x": float64(1)}},
			}
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout("kql", r.Output), data), tc.rows)
		})
	}
}

func TestUnionRecoveryRejectsUnrelatedDataflowDiagnostics(t *testing.T) {
	query := `union T1,T2 | where x == 1`
	for _, diagnostic := range []kql.DataflowDiagnostic{
		{Code: "unsupported_source_dataflow", Message: "unknown source lineage"},
		{Code: "unsupported_stage_dataflow", StageID: "t1", Message: "unrepresented where output"},
		{Code: "unresolved_field_binding", StageID: "missing", Message: "field cannot be resolved"},
	} {
		model := kql.AnalyzeQuery(query)
		model.Dataflow.Diagnostics = append(model.Dataflow.Diagnostics, diagnostic)
		if parsed := sourceFromKQL(model, query); parsed.unsupported == "" {
			t.Fatalf("unrelated incomplete lineage accepted: %+v", diagnostic)
		}
	}
}

// The original case-only OR specimen remains an actual translation assertion:
// SPL source selection is case-insensitive and OR does not duplicate its rows.
func TestSPLSourceCaseAliasesInORSelectOnce(t *testing.T) {
	q := `search (index=a OR index=A) | where x=1`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: q})
	if r.Status != "warning" || r.Output != `Source | where x == 1` || r.Reportable {
		t.Fatalf("source identity changed: %+v", r)
	}
	want := []planRow{{"x": float64(1)}, {"x": float64(1)}}
	source := parseWithTimeout("spl", q)
	assertPlanRows(t, runPlanOracle(t, source, map[string][]planRow{"a": {{"x": float64(1)}, {"x": float64(2)}, {"x": float64(1)}}}), want)
	target := parseWithTimeout("kql", r.Output)
	assertPlanRows(t, runPlanOracle(t, target, map[string][]planRow{"Source": {{"x": float64(1)}, {"x": float64(2)}, {"x": float64(1)}}}), want)
}
