package converter

import "testing"

func TestSPLRepeatedAssignmentDestinationsPreserveSequentialWrites(t *testing.T) {
	for _, fixture := range []struct {
		query, want string
		rows        []planRow
	}{
		{`search index=events | eval a=1,a=2 | table a`, `Source | extend a=1 | extend a=2 | project a`, []planRow{{"a": float64(2)}}},
		{`search index=events | eval a=1,a=a+2,b=a,a=4 | table a b`, `Source | extend a=1 | extend a=(a + 2) | extend b=a | extend a=4 | project a, b`, []planRow{{"a": float64(4), "b": float64(3)}}},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: fixture.query})
			if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
				t.Fatalf("sequential writes were lost or refused: %+v; want %q", r, fixture.want)
			}
			rows := runPlanOracle(t, parseWithTimeout("kql", r.Output), map[string][]planRow{"Source": {{}}})
			assertPlanRows(t, rows, fixture.rows)
		})
	}
}
