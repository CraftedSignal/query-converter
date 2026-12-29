package converter

import (
	"reflect"
	"strings"
	"testing"
)

func TestSPLStringUnionNonnullFilterCanExposePresentStrings(t *testing.T) {
	for _, tc := range []struct {
		source, want string
		rows         []planRow
	}{
		{`index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnotnull(v) | table v`, `Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | project v`, []planRow{{"v": "x"}, {"v": "x"}, {"v": "x"}}},
		{`index=alpha | fields - v | union [search index=beta | eval v=""] | where isnotnull(v) | table v`, `Source_1 | project-away v | take 0 | union (Source_2 | extend v="") | project v`, []planRow{{"v": ""}, {"v": ""}, {"v": ""}}},
		{`index=alpha | fields - v | union [search index=beta | eval v="x"] | where NOT isnull(v) | table code v`, `Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | project code, v`, []planRow{{"code": float64(2), "v": "x"}, {"code": float64(2), "v": "x"}, {"code": float64(3), "v": "x"}}},
		{`index=alpha | eval v="x" | union [search index=beta | fields - v] | where isnotnull(v) | table v`, `Source_1 | extend v="x" | union (Source_2 | project-away v | take 0) | project v`, []planRow{{"v": "x"}, {"v": "x"}}},
		{`index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnotnull(v) | eval copy=v | table copy`, `Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | extend copy=v | project copy`, []planRow{{"copy": "x"}, {"copy": "x"}, {"copy": "x"}}},
		{`index=alpha | fields - v w | union [search index=beta | eval v="x",w="y"] | where isnotnull(v) | table v w`, `Source_1 | project-away v, w | take 0 | union (Source_2 | extend v="x" | extend w="y") | project v, w`, []planRow{{"v": "x", "w": "y"}, {"v": "x", "w": "y"}, {"v": "x", "w": "y"}}},
		{`index=alpha | eval v="x" | fields - w | union [search index=beta | eval w="y" | fields - v] | where isnotnull(v) | table v`, `Source_1 | extend v="x" | project-away w | union (Source_2 | extend w="y" | project-away v | take 0) | project v`, []planRow{{"v": "x"}, {"v": "x"}}},
		{`index=alpha | fields - v | union [search index=beta | eval v="" | sort 0 +code | head 1] | where isnotnull(v) | table code v`, `Source_1 | project-away v | take 0 | union (Source_2 | extend v="" | sort by code asc nulls last | take 1) | project code, v`, []planRow{{"code": float64(2), "v": ""}}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			left := []planRow{{"code": float64(1), "v": "discarded"}, {"code": float64(1)}}
			right := []planRow{{"code": float64(2), "v": "original"}, {"code": float64(2), "v": "original"}, {"code": float64(3), "v": nil}}
			assertPlanRows(t, splStringNativeRows(t, "spl", tc.source, map[string][]planRow{"alpha": left, "beta": right}), tc.rows)
			if native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source}); native.Status != "success" || native.Output != tc.source {
				t.Fatalf("native bytes changed: %+v", native)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("proved nonnull string output refused/changed: %+v; want %q", r, tc.want)
			}
			assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": left, "Source_2": right}), tc.rows)
		})
	}
}

func TestSPLStringUnionNonnullFilterMustEliminateEveryMissingInput(t *testing.T) {
	for _, source := range []string{
		`index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnull(v) | table v`,
		`index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnull(v) OR code=2 | table v`,
		`index=alpha | fields - v | union [search index=beta | eval v="x"] [search index=gamma | eval v=external] | where isnotnull(v) | table v`,
		`index=alpha | fields - v | union [search index=beta | eval v="x"] | where true() | table v`,
		`index=alpha | fields - v | union [search index=beta | eval v="x"] | where isnotnull(v) OR isnum(v) | table v`,
		`index=alpha | eval v="x" | fields - w | union [search index=beta | eval w="y" | fields - v] | where isnotnull(v) | table v w`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("missing/unknown/opaque input became executable: %+v", r)
		}
	}
}

func TestSPLStringUnionUnknownCopyRetainsNumericProfile(t *testing.T) {
	// An unknown copy is not a string witness. Its established numeric mapping
	// profile remains legal; it must not be reclassified as a string refusal.
	source := `index=alpha | fields - v | union [search index=beta | eval v=external] | where isnotnull(v) | table v`
	want := []planRow{{"v": float64(4)}}
	left := []planRow{{"code": float64(1), "external": float64(9)}}
	right := []planRow{{"code": float64(2), "external": float64(4)}, {"code": float64(3), "external": nil}}
	assertPlanRows(t, splStringNativeRows(t, "spl", source, map[string][]planRow{"alpha": left, "beta": right}), want)
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Status != "warning" || r.Output == "" {
		t.Fatalf("existing numeric copy profile changed: %+v", r)
	}
	assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": left, "Source_2": right}), want)
}

func TestSPLStringUnionNonnullLoweringDoesNotMutateInput(t *testing.T) {
	source := `index=alpha | fields - v w | union [search index=beta | eval v="x",w="y"] | where isnotnull(v) | table v w`
	input := lowerSPLSourceMetadata(parseWithTimeout("spl", source))
	before := lowerSPLSourceMetadata(parseWithTimeout("spl", source))
	result := lowerSPLStringUnionFilters(input, "kql")
	if result.unsupported != "" {
		t.Fatalf("positive fixture refused: %s", result.unsupported)
	}
	if !reflect.DeepEqual(input, before) {
		t.Fatal("nonnull specialization changed its input plan")
	}
}

func TestSPLStringUnionNonnullGroupUsesSourceNullDropping(t *testing.T) {
	for _, predicate := range []string{"", " | where isnotnull(v)"} {
		source := `index=alpha | fields - v | union [search index=beta | eval v="x"]` + predicate + ` | stats count AS n by v | table v n`
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		want := `Source_1 | project-away v | take 0 | union (Source_2 | extend v="x") | where isnotnull(v) | summarize n=count() by v | project v, n`
		if r.Status != "warning" || r.Output != want {
			t.Errorf("implicit group-null rejection did not eliminate missing input: %+v; want %q", r, want)
			continue
		}
		// Independently read the complete prefix before the fixed COUNT BY stage.
		// SPL drops missing group keys; after target specialization only x remains.
		data := map[string][]planRow{"Source_1": {{"code": float64(1)}}, "Source_2": {{"code": float64(2)}, {"code": float64(2)}, {"code": float64(3)}}}
		suffix := ` | summarize n=count() by v | project v, n`
		if !strings.HasSuffix(r.Output, suffix) {
			t.Fatalf("unknown complete aggregate/projection envelope: %q", r.Output)
		}
		rows := splStringNativeRows(t, "kql", strings.TrimSuffix(r.Output, suffix), data)
		counts := map[string]int{}
		for _, row := range rows {
			value, ok := row["v"].(string)
			if !ok {
				t.Fatalf("missing/nonstring key remained: %+v", row)
			}
			counts[value]++
		}
		if !reflect.DeepEqual(counts, map[string]int{"x": 3}) {
			t.Fatalf("wrong authored grouped bag: %+v", counts)
		}
	}
}
