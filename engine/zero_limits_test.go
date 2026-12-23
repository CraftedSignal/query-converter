package converter

import "testing"

func TestZeroRowLimitsDoNotNeedAnOrderingAssumption(t *testing.T) {
	for _, tc := range []struct{ source, target, query, want string }{
		{"kql", "spl", `Events | take 0`, `search index=YOUR_INDEX | head 0`},
		{"kql", "spl", `Events | limit 0`, `search index=YOUR_INDEX | head 0`},
		{"spl", "kql", `index=alpha | head 0`, `Source | take 0`},
		{"kql", "spl", `Events | where code==1 | take 0`, `search index=YOUR_INDEX | where code = 1 | head 0`},
		{"kql", "spl", `Events | take 0 | summarize n=count()`, `search index=YOUR_INDEX | head 0 | stats count AS n`},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: tc.source, Target: tc.target, Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("empty rowset needed an ordering profile: %+v; want %q", r, tc.want)
			}
			for _, d := range r.Diagnostics {
				if d.Code == "row-order" {
					t.Fatalf("empty rowset has no row-selection ordering assumption: %+v", r)
				}
			}
			want := []planRow{}
			if tc.query == `Events | take 0 | summarize n=count()` {
				want = []planRow{{"n": float64(0)}}
			}
			datasets := map[string][]planRow{"Events": {{"code": float64(1)}, {"code": float64(2)}}, "alpha": {{"code": float64(1)}}}
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout(tc.source, tc.query), datasets), want)
			mapped := map[string][]planRow{"Source": datasets["alpha"], "YOUR_INDEX": datasets["Events"]}
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout(tc.target, r.Output), mapped), want)
		})
	}
}

func TestPositiveRowLimitsStillNeedAnOrderingAssumption(t *testing.T) {
	for _, tc := range []struct{ source, target, query string }{
		{"kql", "spl", `Events | take 1`},
		{"spl", "kql", `index=alpha | head 1`},
	} {
		r := convertProven(Request{Source: tc.source, Target: tc.target, Query: tc.query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("positive unsorted row selection lost ordering policy: %+v", r)
		}
	}
}
