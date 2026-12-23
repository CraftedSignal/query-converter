package converter

import (
	"reflect"
	"strings"
	"testing"
)

func TestSPLIntrinsicIndexHasOriginalSourceIdentity(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`search index=ALPHA | table index`, `Source | extend index="alpha" | project index`},
		{`search index=001 | table index`, `Source | extend index="001" | project index`},
		{`index=alpha | eval original=index | table original`, `Source | extend index="alpha" | extend original=index | project original`},
		{`index=alpha | eval original=index,index="changed" | table original index`, `Source | extend index="alpha" | extend original=index | extend index="changed" | project original, index`},
		{`index=alpha | eval index="changed",original=index | table original index`, `Source | extend index="changed" | extend original=index | project original, index`},
		{`index=alpha | eval index=5 | where index=5 | table index`, `Source | extend index=5 | where index == 5 | project index`},
		{`index=alpha | rename index AS original | table original`, `Source | extend index="alpha" | project-away original | project-rename original=index | project original`},
		{`index=001 | where index="001" | table code`, `Source | extend index="001" | where index == "001" | project code`},
		{`index=alpha | union [search index=ALPHA] | table index`, `Source | extend index="alpha" | union (Source | extend index="alpha") | project index`},
		{`index=001 | union [search index=1] | table index`, `Source_1 | extend index="001" | union (Source_2 | extend index="1") | project index`},
		{`(index=001 OR index=1) | table index`, `Source_1 | extend index="001" | union (Source_2 | extend index="1") | project index`},
		{`(index=alpha OR index=ALPHA) | table index`, `Source | extend index="alpha" | project index`},
		{`index=alpha | eval original=lower(index),suffix=index+"x" | table original suffix`, `Source | extend index="alpha" | extend original=tolower(index) | extend suffix=strcat(index, "x") | project original, suffix`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("intrinsic source metadata lost: %+v; want %q", r, tc.want)
			}
			if ok, d := CheckCompleteness("spl", tc.source); !ok {
				t.Fatalf("valid source was relabeled incomplete: %+v", d)
			}
			native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
			if native.Status != "success" || native.Output != tc.source {
				t.Fatalf("native source bytes changed: %+v", native)
			}
		})
	}
}

// Expected bags are literal fixtures. Target events deliberately carry an
// unrelated index value, so target metadata cannot stand in for source metadata.
func TestSPLIntrinsicIndexMatchesIndependentRowBags(t *testing.T) {
	for _, tc := range []struct {
		source string
		data   map[string][]planRow
		want   []planRow
	}{
		{`index=ALPHA | table index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"index": "alpha"}}},
		{`index=001 | table index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"index": "001"}}},
		{`index=alpha | eval original=index,index="changed" | table original index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"original": "alpha", "index": "changed"}}},
		{`index=alpha | eval index="changed",original=index | table original index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"original": "changed", "index": "changed"}}},
		{`index=alpha | eval index=5 | where index=5 | table index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"index": float64(5)}}},
		{`index=alpha | eval index=unknown,original=index | table original`, map[string][]planRow{"Source": {{"index": "target-index", "unknown": "replacement"}}}, []planRow{{"original": "replacement"}}},
		{`index=alpha | fields - index | eval original=index | stats count AS n`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"n": float64(1)}}},
		{`index=alpha | fields - index | eval original=index | stats count AS n`, map[string][]planRow{"Source": {}}, []planRow{{"n": float64(0)}}},
		{`index=alpha | union [search index=ALPHA] | table index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"index": "alpha"}, {"index": "alpha"}}},
		{`(index=alpha OR index=ALPHA) | table index`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"index": "alpha"}}},
		{`(index=001 OR index=1) | table index`, map[string][]planRow{"Source_1": {{"index": "target-index"}}, "Source_2": {{"index": "target-index"}}}, []planRow{{"index": "001"}, {"index": "1"}}},
		{`index=001 | where index="001" | table code`, map[string][]planRow{"Source": {{"index": "target-index", "code": float64(7)}}}, []planRow{{"code": float64(7)}}},
		{`index=alpha | rename index AS original | table original`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"original": "alpha"}}},
		{`index=alpha | eval original=lower(index),suffix=index+"x" | table original suffix`, map[string][]planRow{"Source": {{"index": "target-index"}}}, []planRow{{"original": "alpha", "suffix": "alphax"}}},
		{`index=alpha | stats count AS n by index`, map[string][]planRow{"Source": {{"index": "target-index"}, {"index": nil}}}, []planRow{{"index": "alpha", "n": float64(2)}}},
		{`index=alpha | stats count AS n by index`, map[string][]planRow{"Source": {}}, []planRow{}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Output == "" {
				t.Fatalf("expected translated query: %+v", r)
			}
			assertPlanRows(t, splMetadataRows(t, parseWithTimeout("kql", r.Output), tc.data), tc.want)
		})
	}
}

func splMetadataRows(t *testing.T, p parsedSource, data map[string][]planRow) []planRow {
	t.Helper()
	rows := []planRow{}
	for _, name := range scopeSourceNames(p.selector) {
		for _, row := range data[name] {
			rows = append(rows, clonePlanRow(row))
		}
	}
	for _, stage := range p.stages {
		if stage.kind == "assign" {
			for _, row := range rows {
				snapshot := clonePlanRow(row)
				for _, a := range stage.assignments {
					row[a.field] = splMetadataScalarRow(t, a.value, snapshot)
				}
			}
			continue
		}
		if stage.kind == "filter" && stage.expression.kind == "string" && stage.expression.op == "eq" {
			kept := []planRow{}
			for _, row := range rows {
				if value, ok := row[stage.expression.field].(string); ok && value == stage.expression.value {
					kept = append(kept, row)
				}
			}
			rows = kept
			continue
		}
		if stage.kind == "union" || stage.kind == "append" {
			for _, branch := range stage.branches {
				rows = append(rows, splMetadataRows(t, branch, data)...)
			}
			continue
		}
		rows = runPlanOracle(t, parsedSource{selector: selector{name: "rows"}, stages: []queryStage{stage}}, map[string][]planRow{"rows": rows})
	}
	return rows
}

func splMetadataScalarRow(t *testing.T, x *scalarExpr, row planRow) any {
	t.Helper()
	if x.kind == "call" {
		switch x.text {
		case "lower":
			return strings.ToLower(splMetadataScalarRow(t, x.args[0], row).(string))
		case "concat":
			result := ""
			for _, arg := range x.args {
				result += splMetadataScalarRow(t, arg, row).(string)
			}
			return result
		}
	}
	return oracleScalar(t, x, row)
}

func TestSPLIntrinsicMetadataRequiresOwnedPhysicalProfile(t *testing.T) {
	for _, source := range []string{`search code=1 | table index`, `index=alpha | table sourcetype`, `index=alpha | eval original=sourcetype | table original`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("unknown intrinsic metadata guessed: %+v", r)
		}
		for _, d := range r.Diagnostics {
			if d.Code == "invalid-source" {
				t.Fatalf("legal source mislabeled invalid: %+v", r)
			}
		}
	}
	// An overwrite can establish an ordinary field value without any source
	// metadata profile. It must not be mistaken for an original intrinsic read.
	for _, source := range []string{`search code=1 | eval index="known" | table index`, `index=alpha | eval sourcetype="known" | table sourcetype`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output == "" || strings.Contains(r.Output, `index="alpha"`) {
			t.Fatalf("source metadata required after its value was overwritten: %+v", r)
		}
	}
}

func TestSPLIntrinsicMetadataNeverRevivesMissingOrUnknownWrites(t *testing.T) {
	for _, source := range []string{`index=alpha | fields - index | eval b=lower(index) | table b`, `index=alpha | eval index=unknown,b=lower(index) | table b`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("stale intrinsic string proof survived an overwrite/drop: %+v", r)
		}
	}
}

func TestSPLIntrinsicMetadataPreservesParsedCaller(t *testing.T) {
	source := `index=alpha | union [search index=ALPHA] | eval b=index+"x" | table b`
	p := parseWithTimeout("spl", source)
	before := parseWithTimeout("spl", source)
	first := lowerSPLSourceMetadata(p)
	second := lowerSPLSourceMetadata(p)
	if !reflect.DeepEqual(p, before) || !reflect.DeepEqual(first, second) {
		t.Fatal("conversion mutated a previously parsed source")
	}
	for _, change := range []func(*parsedSource){func(p *parsedSource) { p.complete = false }, func(p *parsedSource) { p.resource = true }, func(p *parsedSource) { p.invalid = "invalid source" }, func(p *parsedSource) { p.unsupported = "unowned source" }, func(p *parsedSource) { p.selector.kind = "kql" }} {
		original := before
		change(&original)
		if got := lowerSPLSourceMetadata(original); !reflect.DeepEqual(got, original) {
			t.Fatal("source metadata recovered an incomplete, invalid, unowned or non-SPL source")
		}
	}
}

func TestSPLIntrinsicMetadataFlowsThroughOwnedStages(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`index=alpha | where x=index | table x`, `Source | extend index="alpha" | where x == index | project x`},
		{`index=alpha | where isnotnull(index) | table code`, `Source | extend index="alpha" | where not (isnull(index)) | project code`},
		{`index=alpha | sort 0 +index | table code`, `Source | extend index="alpha" | sort by index asc | project code`},
		{`index=alpha | stats count AS n by index`, `Source | extend index="alpha" | where isnotnull(index) | summarize n=count() by index`},
		{`index=alpha | eval copy=index | table copy | eval original=lower(copy) | table original`, `Source | extend index="alpha" | extend copy=index | project copy | extend original=tolower(copy) | project original`},
		{`index=alpha | union [search index=beta | eval index="changed"] | eval original=lower(index) | table original`, `Source_1 | extend index="alpha" | union (Source_2 | extend index="changed") | extend original=tolower(index) | project original`},
		// A KQL string column cannot expose a distinct missing SPL cell.
		{`index=alpha | fields - index | union [search index=beta] | table index`, ""},
		{`index=alpha | union [search index=beta | fields - index] | eval b=lower(index) | table b`, ""},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Output != tc.want {
				t.Fatalf("stage-local metadata dependency/fact lost: %+v; want %q", r, tc.want)
			}
		})
	}
}

func TestSPLIntrinsicMetadataDoesNotGuessJoinOwnership(t *testing.T) {
	source := `index=alpha | table key index | join type=inner max=0 key [search index=beta | sort 0 +key | head 1 | table key b] | table index`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output != "" || r.Status != "unsupported" {
		t.Fatalf("joined intrinsic metadata was flattened: %+v", r)
	}
}

func TestSPLIntrinsicMetadataProofBudgetsAndCycles(t *testing.T) {
	resource := func(t *testing.T, p parsedSource) {
		t.Helper()
		defer func() {
			if _, ok := recover().(*conversionResourceError); !ok {
				t.Fatal("malformed/excessive metadata proof did not fail with the typed resource boundary")
			}
		}()
		_ = lowerSPLSourceMetadata(p)
	}
	t.Run("recursive scalar", func(t *testing.T) {
		x := &scalarExpr{kind: "call", text: "concat"}
		x.args = []*scalarExpr{{kind: "field", text: "index"}, x}
		resource(t, parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{{kind: "assign", assignments: []fieldAssignment{{field: "b", value: x}}}}})
	})
	t.Run("recursive predicate", func(t *testing.T) {
		f := &filter{op: "and"}
		f.children = []*filter{equality("index", "string", "alpha"), f}
		resource(t, parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{{kind: "filter", expression: f}}})
	})
	t.Run("recursive branch", func(t *testing.T) {
		p := parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{{kind: "union"}, {kind: "project", fields: []string{"index"}}}}
		p.stages[0].branches = []parsedSource{p}
		resource(t, p)
	})
	t.Run("text budget", func(t *testing.T) {
		resource(t, parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{{kind: "assign", assignments: []fieldAssignment{{field: "b", value: &scalarExpr{kind: "string", text: strings.Repeat("x", MaxSourceBytes+1)}}}}, {kind: "project", fields: []string{"index"}}}})
	})
	t.Run("node budget", func(t *testing.T) {
		p := parseWithTimeout("spl", `index=alpha | eval b=index | table b`)
		original := limits.SemanticProofNodes
		limits.SemanticProofNodes = 2
		defer func() { limits.SemanticProofNodes = original }()
		resource(t, p)
	})
}
