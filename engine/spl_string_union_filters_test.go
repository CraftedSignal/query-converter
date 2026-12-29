package converter

import (
	"reflect"
	"strings"
	"testing"
)

func TestSPLStringUnionFiltersMatchAuthoredBranchEnvelopes(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code`, `Source_1 | project-away index | union (Source_2 | extend index="beta" | take 0) | project code`},
		{`index=alpha | fields - index | union [search index=beta] | where index!="beta" | table code`, `Source_1 | project-away index | take 0 | union (Source_2 | extend index="beta" | where (not (isnull(index)) and index != "beta")) | project code`},
	} {
		if r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source}); r.Output != tc.want {
			t.Fatalf("branch-local predicate envelope differs: %+v; want %q", r, tc.want)
		}
	}
}

func TestSPLStringUnionFiltersStayAfterCompletedBranchLimit(t *testing.T) {
	source := `index=alpha | fields - v | union [search index=beta | eval v="001" | sort 0 +code | head 1] | where isnull(v) OR code=2 | table code`
	want := []planRow{{"code": float64(1)}}
	assertPlanRows(t, splStringNativeRows(t, "spl", source, map[string][]planRow{"alpha": {{"code": float64(1)}}, "beta": {{"code": float64(2)}, {"code": float64(1)}}}), want)
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output == "" {
		t.Fatalf("bounded completed branch was not translated: %+v", r)
	}
	assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": {{"code": float64(1)}}, "Source_2": {{"code": float64(2)}, {"code": float64(1)}}}), want)
}

// KQL strings have no null value: an absent cell in a unioned string column is
// empty. These fixtures deliberately model that native rule, independently of
// the converter's scalar-null acceptance compiler.
func TestSPLStringUnionFiltersPreserveMissingVersusEmptyRows(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []planRow
	}{
		{`index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code`, []planRow{{"code": float64(1)}}},
		{`index=alpha | fields - index | union [search index=beta] | where index!="beta" | table code`, []planRow{}},
		{`index=alpha | union [search index=beta | fields - index] | where index!="alpha" | table code`, []planRow{}},
		{`index=alpha | eval index="" | union [search index=beta] | where index!="beta" | table code`, []planRow{{"code": float64(1)}}},
		{`index=alpha | eval index="" | union [search index=beta] | where isnull(index) | table code`, []planRow{}},
		{`index=alpha | fields - v | union [search index=beta | eval v="001"] | where isnull(v) | table code`, []planRow{{"code": float64(1)}}},
		{`index=alpha | fields - v | union [search index=beta | eval v="001"] | where NOT (v="001") | table code`, []planRow{}},
		{`index=alpha | fields - v | union [search index=beta | eval v="001"] | where NOT (v="001" AND code=2) | table code`, []planRow{{"code": float64(1)}}},
		{`index=alpha | fields - v | union [search index=beta | eval v="001"] | where isnull(v) OR code=2 | table code`, []planRow{{"code": float64(1)}, {"code": float64(2)}}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			assertPlanRows(t, splStringNativeRows(t, "spl", tc.source, map[string][]planRow{"alpha": {{"code": float64(1)}}, "beta": {{"code": float64(2)}}}), tc.want)
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Output == "" {
				t.Fatalf("expected a faithful branch-local filter: %+v", r)
			}
			data := map[string][]planRow{"Source_1": {{"code": float64(1)}}, "Source_2": {{"code": float64(2)}}}
			assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, data), tc.want)
		})
	}
}

func TestSPLStringUnionFiltersKeepUnprovedSchemasExplicit(t *testing.T) {
	for _, source := range []string{
		`index=alpha | fields - index | union [search index=beta] | table index`,
		`index=alpha | fields - v | union [search index=beta | eval v="001"] | where isnull(v) | table v`,
		`index=alpha | fields - v | union [search index=beta | eval v="001"] | eval copy=v | table code`,
		`index=alpha | fields - v | union [search index=beta | eval v="001"] | sort 0 +code | where isnull(v) | table code`,
		`index=alpha | fields - v | union [search index=beta | eval v="001"] [search index=gamma] | where isnull(v) | table code`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("unproved missing/string output became executable: %+v", r)
		}
		found := false
		for _, d := range r.Diagnostics {
			if d.Code == "unsupported-semantics" && strings.Contains(d.Message, "string/null schema profile") {
				found = true
			}
		}
		if !found {
			t.Fatalf("valid but unproved schema lacked precise capability diagnostic: %+v", r)
		}
	}
}

func TestSPLStringUnionHazardsCanBeKilledBeforeTheirFirstRead(t *testing.T) {
	for _, source := range []string{
		`index=alpha | eval v="001" | union [search index=beta | table code] | eval v=raw | where v=1 | table code`,
		`index=alpha | eval v="001" | union [search index=beta | table code] | eval v=7 | where v=7 | table code`,
		`index=alpha | eval v="001" | union [search index=beta | table code] | eval v=raw,x=v | table code`,
		`index=alpha | eval v="001" | union [search index=beta | table code] | fields - v | table code`,
		`index=alpha | eval v="001" | union [search index=beta | table code] | stats count AS n`,
	} {
		if r := convertProven(Request{Source: "spl", Target: "kql", Query: source}); r.Output == "" {
			t.Fatalf("an unread, overwritten/dropped string distinction blocked a valid plan: %+v", r)
		}
	}
	source := `index=alpha | eval v="001" | union [search index=beta | table code] | eval x=v,v=raw | table code`
	if r := convertProven(Request{Source: "spl", Target: "kql", Query: source}); r.Output != "" {
		t.Fatalf("an earlier sequential RHS read was hidden by a later overwrite: %+v", r)
	}
}

func TestSPLStringUnionRetainsStringWitnessThroughUnknownInputs(t *testing.T) {
	for _, source := range []string{
		`index=a | eval v="x" | union [search index=b | eval v=external] | union [search index=c | table code] | where isnull(v) | table code`,
		`index=a | eval v="x" | union [search index=b | eval v=external] | union [search index=c | table code] | table v code`,
		`index=a | eval v="x" | union [search index=b | eval v=external] | union [search index=c | table code] | where NOT(v="") | table code`,
		`index=a | eval v="x" | union [search index=b | eval v=external] | union [search index=c | table code] | where v="" OR NOT(v="") | table code`,
		`index=a | eval v="x" | rename v AS copy | union [search index=b | eval copy=external] | union [search index=c | table code] | where isnull(copy) | table code`,
		`index=a | eval v="x" | eval copy=v | table copy code | union [search index=b | eval copy=external] | union [search index=c | table code] | where isnull(copy) | table code`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("an unknown intermediate input erased the known string witness for %s: %+v", source, r)
		}
	}
	// This write kills the old string value before the later UNION. A matching
	// numeric external-field profile can preserve nulls; no old witness survives.
	source := `index=a | eval v="x" | union [search index=b | eval v=external] | eval v=external | union [search index=c | table code] | where isnull(v) | table code`
	if r := convertProven(Request{Source: "spl", Target: "kql", Query: source}); r.Output == "" {
		t.Fatalf("unknown overwrite retained the old string witness: %+v", r)
	}
}

func TestSPLStringUnionUnknownWitnessCopiesDoNotBecomeDefiniteTypes(t *testing.T) {
	w := splStringUnionWork{remaining: limits.SemanticProofNodes, text: MaxSourceBytes, active: map[*queryStage]bool{}, filters: map[*filter]bool{}, scalars: map[*scalarExpr]bool{}}
	for _, stage := range []queryStage{{kind: "assign", assignments: []fieldAssignment{{field: "copy", value: &scalarExpr{kind: "field", text: "v"}}}}, {kind: "rename", assignments: []fieldAssignment{{field: "renamed", value: &scalarExpr{kind: "field", text: "v"}}}}} {
		input := newSPLStringUnionState()
		input.scope.write("v")
		input.stringWitness["v"] = true
		got := w.advance(input, stage)
		name := stage.assignments[0].field
		if !got.stringWitness[name] || got.kinds[name] != "" || got.present[name] {
			t.Fatal("an alias discarded possible-string evidence or invented a definite type/non-null value")
		}
		projected := w.advance(got, queryStage{kind: "project", fields: []string{name}})
		if !projected.stringWitness[name] {
			t.Fatal("projection discarded the unknown possible-string evidence")
		}
		cleared := w.advance(projected, queryStage{kind: "assign", assignments: []fieldAssignment{{field: name, value: &scalarExpr{kind: "field", text: "external"}}}})
		if cleared.stringWitness[name] {
			t.Fatal("an unknown overwrite retained an unrelated old string witness")
		}
	}
}

func TestSPLStringUnionOldWitnessIsKilledByNumericWriteOrDrop(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []planRow
	}{
		{`index=a | eval v="x" | union [search index=b | eval v=external] | eval v=7 | union [search index=c | table code] | where isnull(v) | table code`, []planRow{{"code": float64(3)}}},
		{`index=a | eval v="x" | union [search index=b | eval v=external] | fields - v | union [search index=c | eval v=7 | table v code] | where isnull(v) | table code`, []planRow{{"code": float64(1)}, {"code": float64(2)}}},
	} {
		assertPlanRows(t, splStringNativeRows(t, "spl", tc.source, map[string][]planRow{"a": {{"code": float64(1), "external": "left"}}, "b": {{"code": float64(2), "external": "right"}}, "c": {{"code": float64(3)}}}), tc.want)
		r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
		if r.Output == "" {
			t.Fatalf("a new numeric value/removal retained an old string witness: %+v", r)
		}
		assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": {{"code": float64(1), "external": "left"}}, "Source_2": {{"code": float64(2), "external": "right"}}, "Source_3": {{"code": float64(3)}}}), tc.want)
	}
}

func TestSPLMetadataWalkersRejectNilChildrenWithinSharedBudget(t *testing.T) {
	resource := func(t *testing.T, run func()) {
		t.Helper()
		defer func() {
			if _, ok := recover().(*conversionResourceError); !ok {
				t.Fatal("an incomplete scalar/filter owner escaped the typed bounded-work failure")
			}
		}()
		run()
	}
	t.Run("nil filter child", func(t *testing.T) {
		p := parseWithTimeout("spl", `index=a | fields - v | union [search index=b | eval v="x"] | where isnull(v) | table code`)
		p.stages[2].expression = group("and", nil, &filter{op: "isnull", field: "v"})
		resource(t, func() { _ = lowerSPLStringUnionFilters(p, "kql") })
	})
	t.Run("not arity", func(t *testing.T) {
		p := parseWithTimeout("spl", `index=a | fields - v | union [search index=b | eval v="x"] | where isnull(v) | table code`)
		p.stages[2].expression = &filter{op: "not"}
		resource(t, func() { _ = lowerSPLStringUnionFilters(p, "kql") })
	})
	t.Run("metadata scalar child edges", func(t *testing.T) {
		w := splMetadataWork{remaining: 4, text: MaxSourceBytes, active: map[*queryStage]bool{}, scalarActive: map[*scalarExpr]bool{}, filterActive: map[*filter]bool{}}
		resource(t, func() { w.scalarReads(&scalarExpr{kind: "call", text: "concat", args: make([]*scalarExpr, 5)}, 0) })
	})
	t.Run("presence scalar child edges", func(t *testing.T) {
		w := splStringUnionWork{remaining: 4, text: MaxSourceBytes, active: map[*queryStage]bool{}, filters: map[*filter]bool{}, scalars: map[*scalarExpr]bool{}}
		resource(t, func() {
			w.scalar(&scalarExpr{kind: "call", text: "concat", args: make([]*scalarExpr, 5)}, newSPLStringUnionState(), 0)
		})
	})
}

func TestSPLStringUnionFiltersCannotSpecializeUnrepresentedAtoms(t *testing.T) {
	for _, source := range []string{
		`index=a | table code | union [search index=b | eval v="x" | table v code] | where isnull(v) OR true | table code`,
		`index=a | table code | union [search index=b | eval v="x" | table v code] | where isnull(v) OR len(v)>0 | table code`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("an unrepresented source atom was silently replaced using an empty field name: %+v", r)
		}
	}
}

func TestSPLStringUnionPresenceUsesSourceNamesWithoutKQLSuffixes(t *testing.T) {
	source := `index=a | eval v=1 | table v code | union [search index=b | eval v=2 | table v code] | union [search index=c | eval v_string="x" | table v_string code] | where isnull(v_string) | table code`
	want := []planRow{{"code": float64(1)}, {"code": float64(2)}}
	assertPlanRows(t, splStringNativeRows(t, "spl", source, map[string][]planRow{"a": {{"code": float64(1)}}, "b": {{"code": float64(2)}}, "c": {{"code": float64(3)}}}), want)
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output == "" {
		t.Fatalf("a literal field was confused with a potential KQL type suffix: %+v", r)
	}
	assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": {{"code": float64(1)}}, "Source_2": {{"code": float64(2)}}, "Source_3": {{"code": float64(3)}}}), want)
	exposed := `index=a | eval v=1 | table v code | union [search index=b | eval v=2 | table v code] | union [search index=c | eval v_string="x" | table v_string code] | table v_string code`
	if r := convertProven(Request{Source: "spl", Target: "kql", Query: exposed}); r.Output != "" || r.Status != "unsupported" {
		t.Fatalf("exposed missing source cells were confused with KQL-generated suffixes: %+v", r)
	}
}

func TestSPLStringAggregatesCannotInventNumericFacts(t *testing.T) {
	for _, source := range []string{
		`index=alpha | stats min(index) AS index | eval n=index+1 | table n`,
		`index=alpha | stats max(index) AS original | eval n=original+1 | table n`,
		`index=alpha | stats sum(index) AS n`,
		`index=alpha | stats avg(index) AS n`,
		`index=001 | stats min(index) AS n`,
		`index=alpha | eval v="001" | stats min(v) AS n`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("unverified string aggregation became executable numeric KQL: %+v", r)
		}
	}
	for _, source := range []string{`index=alpha | stats count AS index | eval n=index+1 | table n`, `index=alpha | eval index=5 | stats sum(index) AS n`, `index=alpha | stats sum(code) AS n by index`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output == "" {
			t.Fatalf("numeric/count profile was lost: %+v", r)
		}
	}
}

func TestSPLStringUnionFiltersPreserveOwnershipAndBudgets(t *testing.T) {
	p := lowerSPLSourceMetadata(parseWithTimeout("spl", `index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code`))
	before := lowerSPLSourceMetadata(parseWithTimeout("spl", `index=alpha | fields - index | union [search index=beta] | where isnull(index) | table code`))
	first, second := lowerSPLStringUnionFilters(p, "kql"), lowerSPLStringUnionFilters(p, "kql")
	if !reflect.DeepEqual(p, before) || !reflect.DeepEqual(first, second) {
		t.Fatal("branch/predicate lowering mutated caller-owned state")
	}
	for _, target := range []string{"spl", "eql", "fql", "sigma", "leql"} {
		if got := lowerSPLStringUnionFilters(p, target); !reflect.DeepEqual(got, p) {
			t.Fatal("KQL-specific string absence policy changed another target")
		}
	}
	for _, change := range []func(*parsedSource){func(p *parsedSource) { p.complete = false }, func(p *parsedSource) { p.resource = true }, func(p *parsedSource) { p.invalid = "invalid source" }, func(p *parsedSource) { p.unsupported = "unowned source" }, func(p *parsedSource) { p.selector.kind = "kql" }} {
		original := before
		change(&original)
		if got := lowerSPLStringUnionFilters(original, "kql"); !reflect.DeepEqual(got, original) {
			t.Fatal("invalid, partial or non-SPL source was recovered by the target lowering")
		}
	}
	t.Run("bounded expansion", func(t *testing.T) {
		original := limits.SemanticProofNodes
		limits.SemanticProofNodes = 8
		defer func() { limits.SemanticProofNodes = original }()
		defer func() {
			if _, ok := recover().(*conversionResourceError); !ok {
				t.Fatal("filter/branch expansion did not preserve the typed work boundary")
			}
		}()
		_ = lowerSPLStringUnionFilters(p, "kql")
	})
	t.Run("recursive predicate", func(t *testing.T) {
		q := parseWithTimeout("spl", `index=alpha | fields - v | union [search index=beta | eval v="001"] | where isnull(v) | table code`)
		f := &filter{op: "not"}
		f.children = []*filter{f}
		q.stages[2].expression = f
		defer func() {
			if _, ok := recover().(*conversionResourceError); !ok {
				t.Fatal("recursive predicate did not preserve the typed work boundary")
			}
		}()
		_ = lowerSPLStringUnionFilters(q, "kql")
	})
}
