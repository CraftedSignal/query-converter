package converter

import "testing"

func TestNonSelectingLimitsPreserveEmptyAndSingletonRows(t *testing.T) {
	for _, tc := range []struct {
		source, target, query, want string
		rows                        []planRow
	}{
		{"kql", "spl", `Events | take 0 | take 1`, `search index=YOUR_INDEX | head 0 | head 1`, []planRow{}},
		{"spl", "kql", `index=alpha | head 0 | head 1`, `Source | take 0 | take 1`, []planRow{}},
		{"kql", "spl", `Events | take 0 | extend code=7 | project code | take 1`, `search index=YOUR_INDEX | head 0 | eval code=7 | table code | head 1`, []planRow{}},
		{"kql", "spl", `Events | summarize n=count() | take 1`, `search index=YOUR_INDEX | stats count AS n | head 1`, []planRow{{"n": float64(3)}}},
		{"spl", "kql", `index=alpha | stats count AS n | head 1`, `Source | summarize n=count() | take 1`, []planRow{{"n": float64(3)}}},
		{"kql", "spl", `Events | take 0 | summarize n=count() | take 1`, `search index=YOUR_INDEX | head 0 | stats count AS n | head 1`, []planRow{{"n": float64(0)}}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: tc.source, Target: tc.target, Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("nonselecting limit changed rows: %+v; want %q", r, tc.want)
			}
			for _, d := range r.Diagnostics {
				if d.Code == "row-order" {
					t.Fatalf("a limit retaining every possible input row has no selection-order dependency: %+v", r)
				}
			}
			input := []planRow{{"code": float64(1)}, {"code": float64(1)}, {"code": float64(2)}}
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout(tc.source, tc.query), map[string][]planRow{"Events": input, "alpha": input}), tc.rows)
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout(tc.target, r.Output), map[string][]planRow{"Source": input, "YOUR_INDEX": input}), tc.rows)
		})
	}
}

func TestSelectingLimitsStillNeedProvedOrder(t *testing.T) {
	for _, query := range []string{
		`Events | take 1 | take 2`,
		`Events | summarize n=count() by code | take 1`,
		`Events | take 0 | union OtherEvents | take 1`,
		`Events | summarize n=count() | union OtherEvents | take 1`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("limit may choose a different subset without a total order: %s: %+v", query, r)
		}
	}
}
