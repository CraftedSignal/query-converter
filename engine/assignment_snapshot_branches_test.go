package converter

import (
	"strings"
	"testing"
)

func TestAssignmentSnapshotBranchCommonAndJoinRows(t *testing.T) {
	// Duplicate rows are deliberate. Snapshot regions must not become set unions
	// or move across branch-local ordering and selection.
	data := map[string][]planRow{
		"Alpha": {{"id": float64(1), "key": float64(7)}, {"id": float64(2), "key": float64(7)}, {"id": float64(2), "key": float64(7)}},
		"Beta":  {{"id": float64(3), "key": float64(7)}, {"id": float64(4), "key": float64(7)}},
	}
	for _, tc := range []struct {
		name, query string
		want        []planRow
	}{
		{"branch local", `union (Alpha | extend a=1,b=2 | extend a=b,b=a),(Beta | extend a=3,b=4 | extend a=b,b=a) | project id,a,b`, []planRow{{"id": float64(1), "a": float64(2), "b": float64(1)}, {"id": float64(2), "a": float64(2), "b": float64(1)}, {"id": float64(2), "a": float64(2), "b": float64(1)}, {"id": float64(3), "a": float64(4), "b": float64(3)}, {"id": float64(4), "a": float64(4), "b": float64(3)}}},
		{"common after union", `union (Alpha | extend a=1,b=2),(Beta | extend a=1,b=2) | extend a=b,b=a | project id,a,b`, []planRow{{"id": float64(1), "a": float64(2), "b": float64(1)}, {"id": float64(2), "a": float64(2), "b": float64(1)}, {"id": float64(2), "a": float64(2), "b": float64(1)}, {"id": float64(3), "a": float64(2), "b": float64(1)}, {"id": float64(4), "a": float64(2), "b": float64(1)}}},
		{"common string family", `union (Alpha | extend a="001",b="x"),(Beta | extend a="1",b="y") | extend a=b,b=a | project id,a,b`, []planRow{{"id": float64(1), "a": "x", "b": "001"}, {"id": float64(2), "a": "x", "b": "001"}, {"id": float64(2), "a": "x", "b": "001"}, {"id": float64(3), "a": "y", "b": "1"}, {"id": float64(4), "a": "y", "b": "1"}}},
		{"branch cut", `union (Alpha | extend a=1,b=2 | extend a=b,b=a | sort by id asc | take 1 | project id,a,b),(Beta | extend a=3,b=4 | extend a=b,b=a | sort by id asc | take 1 | project id,a,b)`, []planRow{{"id": float64(1), "a": float64(2), "b": float64(1)}, {"id": float64(3), "a": float64(4), "b": float64(3)}}},
		{"empty region", `Alpha | take 0 | extend a=1,b=2 | extend a=b,b=a | project a,b`, []planRow{}},
		{"right join region", `Alpha | extend a=1,b=2 | project key,a,b | join kind=inner (Beta | extend c=3,d=4 | extend c=d,d=c | sort by id asc | take 1 | project key,c,d) on key | extend a=b,b=a | project a,b,c,d`, []planRow{{"a": float64(2), "b": float64(1), "c": float64(4), "d": float64(3)}, {"a": float64(2), "b": float64(1), "c": float64(4), "d": float64(3)}, {"a": float64(2), "b": float64(1), "c": float64(4), "d": float64(3)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: tc.query})
			if r.Status != "warning" {
				t.Fatalf("owned branch snapshot refused: %+v", r)
			}
			source := parseWithTimeout("kql", tc.query)
			mapped := mapPlanSources(source, "spl")
			targetData := map[string][]planRow{}
			walkPlanSources(&mapped, func(s *selector) {
				for i, n := range scopeSourceNames(*s) {
					targetData[mappedSourceNames(*s, "spl")[i]] = data[n]
				}
			})
			assertPlanRows(t, snapshotSyntaxBag(t, "kql", tc.query, data), tc.want)
			assertPlanRows(t, snapshotSyntaxBag(t, "spl", r.Output, targetData), tc.want)
			back := convertProven(Request{Source: "spl", Target: "kql", Query: r.Output})
			if back.Status != "warning" {
				t.Fatalf("original region isolation lost: %+v", back)
			}
			// Rebinding uses separately authored physical tables, solely for routing.
			backData := map[string][]planRow{}
			source2 := mapPlanSources(parseWithTimeout("spl", r.Output), "kql")
			walkPlanSources(&source2, func(s *selector) {
				for i, n := range scopeSourceNames(*s) {
					backData[mappedSourceNames(*s, "kql")[i]] = targetData[n]
				}
			})
			assertPlanRows(t, snapshotSyntaxBag(t, "kql", back.Output, backData), tc.want)
			found := false
			for _, d := range r.Diagnostics {
				found = found || d.Code == "target-compatibility" && strings.Contains(d.Message, "json_array") && strings.Contains(d.Message, "json_extract")
			}
			if !found {
				t.Fatal("missing tuple target compatibility contract")
			}
		})
	}
}

func TestAssignmentSnapshotUnboundedProjectedUnionKeepsCapabilityBoundary(t *testing.T) {
	query := `union (Alpha | extend a=1,b=2 | extend a=b,b=a | project id,a,b),(Beta | extend a=3,b=4 | extend a=b,b=a | project id,a,b)`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Status != "unsupported" || r.Output != "" || len(r.Diagnostics) != 1 || !strings.Contains(r.Diagnostics[0].Message, "nonstreaming SPL union") {
		t.Fatalf("unbounded branch cap policy changed %+v", r)
	}
}
