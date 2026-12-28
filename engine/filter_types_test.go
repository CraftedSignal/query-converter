package converter

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSPLKnownFilterTypesRequireTargetCoercionProof(t *testing.T) {
	for _, q := range []string{
		`search index=a | eval v="001" | where v=1 | table code`,
		`search index=a | eval v="001" | where NOT v=1 | table code`,
		`search index=a | eval v="001" | where v=1 OR code=2 | table code`,
		`search index=a | eval v="001" | where in(v,1,2) | table code`,
		`search index=a | eval v="001", n=1 | where v=n | table code`,
		`search index=a | eval v=1 | where v="1" | table code`,
		`search index=a | eval v="001" | rename v AS w | where w=1 | table code`,
		`search index=a | eval v="001" | table v code | where v=1 | table code`,
		`search index=a | eval v="001" | union [search index=b | eval v="002"] | where v=1 | table code`,
		`search index=a | eval v=1 | where match(v,"1") | table code`,
		`search index=a | eval v="001" | union [search index=b | table code] | where v=1 | table code`,
		`search index=a | eval v="001" | union [search index=b | eval v=raw] | where v=1 | table code`,
		`search index=a | eval v="001" | union [search index=b | table code] | eval w=v | where w=1 | table code`,
		`search index=a | eval v="001" | union [search index=b | table code] | where in(v,1,2) | table code`,
		`search index=a | eval v="001" | union [search index=b | table code] | eval n=1 | where n=v | table code`,
		`search index=a | eval v=1 | union [search index=b | table code] | where match(v,"1") | table code`,
	} {
		t.Run(q, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: q})
			if r.Status != "unsupported" || r.Output != "" {
				t.Fatalf("unproved target scalar types emitted: %+v", r)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == "unsupported-semantics" && strings.Contains(d.Message, "coercion") {
					found = true
				}
				if d.Code == "invalid-source" || d.Code == "engine-failure" {
					t.Fatalf("valid source misclassified: %+v", r)
				}
			}
			if !found {
				t.Fatalf("missing typed coercion-profile reason: %+v", r)
			}
			same := convertProven(Request{Source: "spl", Target: "spl", Query: q})
			if same.Output != q {
				t.Fatalf("native source bytes lost: %+v", same)
			}
		})
	}
}

func TestSPLUnionRenameNativeCompletenessGate(t *testing.T) {
	// Retain the original review fixture. Whole original stage/branch ownership
	// now proves this complete source despite the native flat-lineage diagnostic.
	// Its target policy remains unsupported; source completeness is not target proof.
	q := `search index=a | eval v="001" | union [search index=b | table code] | rename v AS w | where w=1 | table code`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: q})
	if r.Status != "unsupported" || r.Output != "" || !r.Reportable {
		t.Fatalf("complete source/unsupported target classification changed: %+v", r)
	}
	if complete, _ := CheckCompleteness("spl", q); !complete {
		t.Fatal("whole-original ownership proof did not establish source completeness")
	}
}

func TestSPLKnownFilterTypeControls(t *testing.T) {
	for _, tc := range []struct{ q, want string }{
		{`search index=a | eval v="001" | where v="001" | table code`, `Source | extend v="001" | where v == "001" | project code`},
		{`search index=a | eval v=1 | where v=1 | table code`, `Source | extend v=1 | where v == 1 | project code`},
		{`search index=a | where v=1 | table code`, `Source | where v == 1 | project code`},
		{`search index=a | eval v="old", v=raw | where v=1 | table code`, `Source | extend v="old" | extend v=raw | where v == 1 | project code`},
		{`search index=a | eval v="old" | fields - v | eval v=raw | where v=1 | table code`, `Source | extend v="old" | project-away v | extend v=raw | where v == 1 | project code`},
		{`search index=a | eval v="001" | union [search index=b | table code] | where v="001" | table code`, `Source_1 | extend v="001" | where v == "001" | union (Source_2 | project code | take 0) | project code`},
		{`search index=a | eval v="001" | union [search index=b | eval v=raw] | where v="001" | table code`, `Source_1 | extend v="001" | union (Source_2 | extend v=raw) | where v == "001" | project code`},
		{`search index=a | eval v="001" | union [search index=b | table code] | eval v=raw | where v=1 | table code`, `Source_1 | extend v="001" | union (Source_2 | project code) | extend v=raw | where v == 1 | project code`},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.q})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("type control changed: %+v; want %q", r, tc.want)
			}
		})
	}
}

func TestSPLCompatibleStringUnionKeepsMatchingDuplicateRows(t *testing.T) {
	source := `search index=a | eval v="001" | union [search index=b | table code] | where v="001" | table code`
	want := []planRow{{"code": float64(1)}, {"code": float64(1)}}
	left := []planRow{{"code": float64(1)}, {"code": float64(1)}}
	right := []planRow{{"code": float64(2)}, {"code": float64(3)}}
	assertPlanRows(t, splStringNativeRows(t, "spl", source, map[string][]planRow{"a": left, "b": right}), want)
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Status != "warning" || r.Output == "" {
		t.Fatalf("compatible string comparison lost translation: %+v", r)
	}
	assertPlanRows(t, splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source_1": left, "Source_2": right}), want)
}

func TestSPLKnownAggregateInputsRequireTargetCoercionProof(t *testing.T) {
	for _, function := range []string{"sum", "avg", "min", "max"} {
		for _, source := range []string{
			`index=alpha | eval v="001" | stats ` + function + `(v) AS n`,
			`index=alpha | stats ` + function + `(index) AS n`,
			`index=alpha | eval v="001" | union [search index=beta | table code] | stats ` + function + `(v) AS n`,
		} {
			t.Run(source, func(t *testing.T) {
				r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
				if r.Status != "unsupported" || r.Output != "" {
					t.Fatalf("unproved target aggregate operand emitted: %+v", r)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "unsupported-semantics" && strings.Contains(d.Message, "coercion") {
						found = true
					}
					if d.Code == "invalid-source" || d.Code == "engine-failure" {
						t.Fatalf("valid SPL aggregate misclassified: %+v", r)
					}
				}
				if !found {
					t.Fatalf("missing aggregate coercion profile: %+v", r)
				}
				if same := convertProven(Request{Source: "spl", Target: "spl", Query: source}); same.Output != source {
					t.Fatalf("native source bytes lost: %+v", same)
				}
			})
		}
	}
}

func TestSPLKnownAggregateNumericAndUnknownControls(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`index=alpha | eval v=5 | stats sum(v) AS n`, `Source | extend v=5 | summarize n=iff(countif(isnotnull(v)) == 0, real(null), sum(v))`},
		{`index=alpha | eval v=5 | stats avg(v) AS n`, `Source | extend v=5 | summarize n=iff(countif(isnotnull(v)) == 0, real(null), avg(v))`},
		{`index=alpha | eval v=5 | stats min(v) AS n`, `Source | extend v=5 | summarize n=min(v)`},
		{`index=alpha | eval v=5 | stats max(v) AS n`, `Source | extend v=5 | summarize n=max(v)`},
		{`index=alpha | eval v="001" | stats count AS n`, `Source | extend v="001" | summarize n=count()`},
		{`index=alpha | stats min(v) AS n`, `Source | summarize n=min(v)`},
		{`index=alpha | eval v="001",v=external | stats min(v) AS n`, `Source | extend v="001" | extend v=external | summarize n=min(v)`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("aggregate type control changed: %+v; want %q", r, tc.want)
			}
		})
	}
}

func TestKnownFilterTypeProofOwnsBoundedWork(t *testing.T) {
	unionPlan := func(inputs int) parsedSource {
		source := func() parsedSource {
			p := parsedSource{complete: true, selector: selector{kind: "spl", name: "a"}}
			var assignments []fieldAssignment
			for i := range 100 {
				assignments = append(assignments, fieldAssignment{field: fmt.Sprintf("v%d", i), value: &scalarExpr{kind: "string", text: "001", valueType: scalarType{kind: "string"}}})
			}
			p.stages = []queryStage{{kind: "assign", assignments: assignments}}
			return p
		}
		p := source()
		branches := make([]parsedSource, inputs-1)
		for i := range branches {
			branches[i] = source()
		}
		p.stages = append(p.stages, queryStage{kind: "union", branches: branches})
		return p
	}
	base := func() parsedSource {
		return parsedSource{complete: true, selector: selector{kind: "spl", name: "a"}, stages: []queryStage{{kind: "assign", assignments: []fieldAssignment{{field: "v", value: &scalarExpr{kind: "string", text: "001", valueType: scalarType{kind: "string"}}}}}, {kind: "filter", expression: &filter{op: "eq", field: "v", kind: "string", value: "001"}}}}
	}
	for _, tc := range []struct {
		name string
		make func() parsedSource
	}{
		{"predicate cycle", func() parsedSource {
			p := base()
			f := &filter{op: "not"}
			f.children = []*filter{f}
			p.stages[1].expression = f
			return p
		}},
		{"nil predicate child", func() parsedSource {
			p := base()
			p.stages[1].expression = &filter{op: "and", children: []*filter{nil}}
			return p
		}},
		{"predicate depth", func() parsedSource {
			p := base()
			f := p.stages[1].expression
			for range 130 {
				f = &filter{op: "not", children: []*filter{f}}
			}
			p.stages[1].expression = f
			return p
		}},
		{"shared predicate budget", func() parsedSource {
			p := base()
			f := p.stages[1].expression
			children := make([]*filter, limits.SemanticProofNodes)
			for i := range children {
				children[i] = f
			}
			p.stages[1].expression = &filter{op: "and", children: children}
			return p
		}},
		{"scalar cycle", func() parsedSource {
			p := base()
			x := &scalarExpr{kind: "unary", text: "-"}
			x.args = []*scalarExpr{x}
			p.stages[0].assignments[0].value = x
			return p
		}},
		{"plan cycle", func() parsedSource {
			p := base()
			p.stages = append(p.stages, queryStage{kind: "union"})
			p.stages[2].branches = []parsedSource{p}
			return p
		}},
		{"shared union merge budget", func() parsedSource {
			// Preflight fits the shared limit, but the subsequent input/column
			// merge crosses it. Scale with the real shared budget (65536).
			return unionPlan(limits.SemanticProofNodes/400 + 2)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("bounded type proof panicked: %T", r)
				}
			}()
			err := validateKnownFilterTypes(tc.make(), "kql")
			var resource *conversionResourceError
			if !errors.As(err, &resource) {
				t.Fatalf("missing bounded resource error: %v", err)
			}
		})
	}
	if err := validateKnownFilterTypes(unionPlan(42), "kql"); err != nil {
		t.Fatalf("within-budget 42-input union rejected: %v", err)
	}
	p := base()
	shared := p.stages[0].assignments[0].value
	p.stages[0].assignments = append(p.stages[0].assignments, fieldAssignment{field: "w", value: shared})
	f := p.stages[1].expression
	p.stages[1].expression = &filter{op: "and", children: []*filter{f, f}}
	beforeScalar := *shared
	beforeFilter := *f
	if err := validateKnownFilterTypes(p, "kql"); err != nil {
		t.Fatalf("shared owned DAG rejected: %v", err)
	}
	if shared.kind != beforeScalar.kind || shared.text != beforeScalar.text || shared.valueType != beforeScalar.valueType || f.op != beforeFilter.op || f.kind != beforeFilter.kind || f.value != beforeFilter.value {
		t.Fatal("type proof mutated input")
	}
}
