package converter

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestKQLWhereOwnedOpaqueScalarIsNeverDropped(t *testing.T) {
	for _, query := range []string{
		`Events | where unknown(code)`,
		`Events | take 0 | where unknown(code)`,
		`Events | take 0 | where unknown(code) | take 1`,
		`Events | summarize n=count() | where unknown(n)`,
		`Events | summarize n=count() | where unknown(n) | take 1`,
		`Events | where isnan(code)`,
		`Events | summarize n=count() | where isnan(n)`,
		`Events | summarize n=count() | where isnan(n) | take 1`,
		`Events | summarize n=count() | where n==3 and isnan(n) | take 1`,
		`Events | summarize n=count() | where n==3 or isnan(n) | take 1`,
		`Events | summarize n=count() | where not(isnan(n)) | take 1`,
		`Events | summarize n=count() | where false and isnan(n) | take 1`,
		`Events | summarize n=count() | where true or isnan(n) | take 1`,
	} {
		t.Run(query, func(t *testing.T) {
			if complete, diagnostics := CheckCompleteness("kql", query); !complete {
				t.Fatalf("authored native query must remain complete: %+v", diagnostics)
			}
			native := convertProven(Request{Source: "kql", Target: "kql", Query: query})
			if native.Status != "success" || native.Output != query {
				t.Fatalf("native bytes changed: %+v", native)
			}
			got := convertProven(Request{Source: "kql", Target: "spl", Query: query})
			if got.Status != "unsupported" || got.Output != "" {
				t.Fatalf("an owned opaque WHERE cannot disappear, including after an empty/singleton input: %+v", got)
			}
		})
	}
}

func TestKQLWhereOwnedLiteralConstantsMatchAuthoredRows(t *testing.T) {
	// The row expectations are authored directly. In particular a finite count
	// followed by false/isnan(count) cannot retain the aggregate's singleton.
	for _, tc := range []struct {
		query, want string
		rows        []map[string]int
	}{
		{`Events | where false`, `search index=YOUR_INDEX | where false()`, []map[string]int{}},
		{`Events | where true`, `search index=YOUR_INDEX`, []map[string]int{{"code": 1}, {"code": 1}, {"code": 2}}},
		{`Events | take 0 | where true | take 1`, `search index=YOUR_INDEX | head 0 | head 1`, []map[string]int{}},
		{`Events | summarize n=count() | where false`, `search index=YOUR_INDEX | stats count AS n | where false()`, []map[string]int{}},
		{`Events | summarize n=count() | where false | take 1`, `search index=YOUR_INDEX | stats count AS n | where false() | head 1`, []map[string]int{}},
		{`Events | summarize n=count() | where true | take 1`, `search index=YOUR_INDEX | stats count AS n | head 1`, []map[string]int{{"n": 3}}},
		{`Events | summarize n=count() | where n==0 | take 1`, `search index=YOUR_INDEX | stats count AS n | where n = 0 | head 1`, []map[string]int{}},
		{`Events | take 0 | where isnull(code) | take 1`, `search index=YOUR_INDEX | head 0 | where isnull(code) | head 1`, []map[string]int{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got := convertProven(Request{Source: "kql", Target: "spl", Query: tc.query})
			if got.Status != "warning" || got.Output != tc.want {
				t.Fatalf("owned constant/filter stage changed: %+v; want %q", got, tc.want)
			}
			native := convertProven(Request{Source: "kql", Target: "kql", Query: tc.query})
			if native.Status != "success" || native.Output != tc.query {
				t.Fatalf("native bytes changed: %+v", native)
			}
			if rows := kqlWhereAuthoredSPLRows(t, got.Output); !reflect.DeepEqual(rows, tc.rows) {
				t.Fatalf("native target stages changed authored rows: got %+v; want %+v", rows, tc.rows)
			}
		})
	}
}

// Read the small emitted native syntax directly; do not call the converter's
// parser, IR, predicate compiler or emitter to establish these expected rows.
func kqlWhereAuthoredSPLRows(t *testing.T, query string) []map[string]int {
	t.Helper()
	rows := []map[string]int{{"code": 1}, {"code": 1}, {"code": 2}}
	parts := strings.Split(query, "|")
	if strings.TrimSpace(parts[0]) != "search index=YOUR_INDEX" {
		t.Fatalf("unexpected target source: %q", parts[0])
	}
	for _, raw := range parts[1:] {
		stage := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(stage, "head "):
			n, err := strconv.Atoi(strings.TrimPrefix(stage, "head "))
			if err != nil || n < 0 {
				t.Fatalf("invalid target limit %q", stage)
			}
			if n < len(rows) {
				rows = rows[:n]
			}
		case stage == "stats count AS n":
			rows = []map[string]int{{"n": len(rows)}}
		case stage == "where false()":
			rows = []map[string]int{}
		case stage == "where true()":
		case stage == "where n = 0":
			kept := []map[string]int{}
			for _, row := range rows {
				if n, present := row["n"]; present && n == 0 {
					kept = append(kept, row)
				}
			}
			rows = kept
		case stage == "where isnull(code)":
			kept := []map[string]int{}
			for _, row := range rows {
				if _, present := row["code"]; !present {
					kept = append(kept, row)
				}
			}
			rows = kept
		default:
			t.Fatalf("unmodeled emitted native stage %q", stage)
		}
	}
	return rows
}
