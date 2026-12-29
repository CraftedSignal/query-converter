package converter

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const signedSearchOriginalGrouped = `(index=alpha AND (x = -6)) OR (index=beta AND (x = -6)) OR (index=gamma AND (y = -3)) | table index id x y`

func TestSPLSignedSearchOriginalGroupedKeepsSourceRows(t *testing.T) {
	// This is the unchanged first original signed-SEARCH failure. The finite
	// profile has canonical scalar integers, nullable x/y, explicit physical
	// source mappings and bag duplicates; it makes no coercion/backend claim.
	data := map[string][]planRow{
		"Source_1": {
			{"id": float64(1), "x": float64(-6), "y": float64(0)},
			{"id": float64(2), "x": float64(6), "y": float64(-3)},
			{"id": float64(3), "y": float64(-3)},
			{"id": float64(4), "x": nil, "y": float64(-3)},
			{"id": float64(1), "x": float64(-6), "y": float64(0)},
		},
		"Source_2": {
			{"id": float64(5), "x": float64(-6), "y": float64(0)},
			{"id": float64(6), "x": float64(6), "y": float64(-3)},
			{"id": float64(7), "x": nil, "y": float64(-3)},
			{"id": float64(5), "x": float64(-6), "y": float64(0)},
		},
		"Source_3": {
			{"id": float64(8), "x": float64(0), "y": float64(-3)},
			{"id": float64(9), "x": float64(-6), "y": float64(3)},
			{"id": float64(10), "x": float64(-6)},
			{"id": float64(11), "x": float64(-6), "y": nil},
			{"id": float64(8), "x": float64(0), "y": float64(-3)},
		},
		"Unrelated": {{"id": float64(12), "x": float64(-6), "y": float64(-3)}},
	}
	want := []planRow{
		{"index": "alpha", "id": float64(1), "x": float64(-6), "y": float64(0)},
		{"index": "alpha", "id": float64(1), "x": float64(-6), "y": float64(0)},
		{"index": "beta", "id": float64(5), "x": float64(-6), "y": float64(0)},
		{"index": "beta", "id": float64(5), "x": float64(-6), "y": float64(0)},
		{"index": "gamma", "id": float64(8), "x": float64(0), "y": float64(-3)},
		{"index": "gamma", "id": float64(8), "x": float64(0), "y": float64(-3)},
	}
	before, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	r := convertProven(Request{Source: "spl", Target: "kql", Query: signedSearchOriginalGrouped})
	wantText := `Source_1 | extend index="alpha" | where x == -6 | union (Source_2 | extend index="beta" | where x == -6), (Source_3 | extend index="gamma" | where y == -3) | project index, id, x, y`
	if r.Status != "warning" || r.Output != wantText || r.Reportable {
		t.Fatalf("original signed source changed/refused: %+v; want %q", r, wantText)
	}
	for _, source := range []string{"alpha", "beta", "gamma"} {
		mapped := false
		for _, d := range r.Diagnostics {
			mapped = mapped || d.Code == "data-source-mapping" && strings.Contains(d.Message, source)
		}
		if !mapped {
			t.Fatalf("missing explicit mapping for %s: %+v", source, r.Diagnostics)
		}
	}
	assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, data), want)
	after, err := json.Marshal(data)
	if err != nil || string(before) != string(after) {
		t.Fatal("emitted-syntax row reader mutated caller data")
	}
}

func TestSPLSignedSearchKeepsNullableTruthPolicy(t *testing.T) {
	// SEARCH NOT equality includes missing/null rows. SEARCH != and WHERE NOT
	// equality exclude those rows. Every duplicate input occurrence survives
	// independently. Expected IDs are handwritten, not another converter pass.
	rows := []planRow{
		{"id": float64(1)}, {"id": float64(2), "x": nil},
		{"id": float64(3), "x": float64(-7)}, {"id": float64(4), "x": float64(-6)},
		{"id": float64(5), "x": float64(-5)}, {"id": float64(6), "x": float64(0)},
		{"id": float64(4), "x": float64(-6)}, {"id": float64(5), "x": float64(-5)},
	}
	for _, tc := range []struct {
		name, query, want string
		ids               []int
	}{
		{"equality", `index=alpha x=-6 | table id`, `Source | where x == -6 | project id`, []int{4, 4}},
		{"SEARCH NOT", `index=alpha NOT x=-6 | table id`, `Source | where not (x == -6) | project id`, []int{1, 2, 3, 5, 5, 6}},
		{"SEARCH inequality", `index=alpha x!=-6 | table id`, `Source | where (not (isnull(x)) and x != -6) | project id`, []int{3, 5, 5, 6}},
		{"WHERE NOT remains distinct", `index=alpha | where NOT (x=-6) | table id`, `Source | where (not (isnull(x)) and not (x == -6)) | project id`, []int{3, 5, 5, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("signed source truth changed/refused: %+v; want %q", r, tc.want)
			}
			got := []int{}
			for _, row := range splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source": rows}) {
				got = append(got, int(row["id"].(float64)))
			}
			sort.Ints(got)
			if !reflect.DeepEqual(got, tc.ids) {
				t.Fatalf("actual emitted native query selected %v; want %v", got, tc.ids)
			}
		})
	}
}

func TestSPLSignedSearchNativeCompletenessKeepsOriginalBytes(t *testing.T) {
	for _, query := range []string{
		signedSearchOriginalGrouped,
		`index=alpha x=-6 | table id`,
		`index=alpha NOT x=-6 | table id`,
		`index=alpha x!=-6 | table id`,
	} {
		t.Run(query, func(t *testing.T) {
			if complete, ds := CheckCompleteness("spl", query); !complete {
				t.Fatalf("complete signed SEARCH withheld: %+v", ds)
			}
			r := convertProven(Request{Source: "spl", Target: "spl", Query: query})
			if r.Status != "success" || r.Output != query || r.Reportable {
				t.Fatalf("native signed SEARCH bytes changed: %+v", r)
			}
		})
	}
}

func TestSPLSignedSearchDoesNotSplitContiguousUnknownOperands(t *testing.T) {
	// These spellings are outside the proved canonical signed-number extent.
	// Native incompleteness does not establish vendor invalidity.
	for _, query := range []string{
		`index=alpha x=-6foo | table x`,
		`index=alpha x=-6ANDy=1 | table x`,
		`index=alpha x=-6+7 | table x`,
		`index=alpha x=- 6 | table x`,
	} {
		t.Run(query, func(t *testing.T) {
			if complete, _ := CheckCompleteness("spl", query); complete {
				t.Fatal("unproved contiguous operand became complete")
			}
			for _, target := range []string{"kql", "spl"} {
				r := convertProven(Request{Source: "spl", Target: target, Query: query})
				if r.Output != "" || r.Status == "success" || r.Status == "warning" || r.Reportable {
					t.Fatalf("unproved operand emitted %s output: %+v", target, r)
				}
			}
		})
	}
}
