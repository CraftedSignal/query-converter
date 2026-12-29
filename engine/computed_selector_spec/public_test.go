package computed_selector_spec_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	c "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

type fixture struct {
	ID, Query string
	Response  c.Response
	Outcome   *translate.Outcome
}

// The complete envelopes and these cases were frozen before production edits.
// Targets follow Microsoft extremal-row rules and Splunk sort/dedup/eval rules;
// the external baseline supplies only unchanged controls and envelope metadata.
// Independent illustrative rows (including ties/nulls) are retained with the
// pre-code evidence. This test checks public translation, not vendor execution.
func TestComputedExtremalSelectorPublicContract(t *testing.T) {
	frozen := map[string]string{
		"arg_max-grouped-tuple":            "T | where P == true | summarize (Selected, LabelOut)=arg_max(Y-X, Label) by G",
		"arg_max-grouped-overlap":          "T | where P == true | summarize (Y, Difference)=arg_max(Y-X, Y-X) by G",
		"arg_max-global-tuple":             "T | where P == true | summarize (Selected, LabelOut)=arg_max(Y-X, Label)",
		"arg_max-global-overlap":           "T | where P == true | summarize (Y, Difference)=arg_max(Y-X, Y-X)",
		"arg_max-computed-group":           "T | where P == true | summarize (Selected, LabelOut)=arg_max(Y-X, Label) by Key=tolower(G)",
		"arg_max-helper-collision":         "T | where sort_key == 42 and P == true | summarize (Selected, LabelOut)=arg_max(Y-X, Label) by G",
		"arg_max-field-control":            "T | where P == true | summarize (Selected, LabelOut)=arg_max(Y, Label) by G",
		"arg_max-unnamed-control":          "T | where P == true | summarize arg_max(Y-X, Label) by G",
		"arg_max-wildcard-control":         "T | where P == true | summarize arg_max(Y-X, *) by G",
		"arg_max-nondeterministic-control": "T | where P == true | summarize (Selected, LabelOut)=arg_max(rand(), Label) by G",
		"arg_min-grouped-tuple":            "T | where P == true | summarize (Selected, LabelOut)=arg_min(Y-X, Label) by G",
		"arg_min-grouped-overlap":          "T | where P == true | summarize (Y, Difference)=arg_min(Y-X, Y-X) by G",
		"arg_min-global-tuple":             "T | where P == true | summarize (Selected, LabelOut)=arg_min(Y-X, Label)",
		"arg_min-global-overlap":           "T | where P == true | summarize (Y, Difference)=arg_min(Y-X, Y-X)",
		"arg_min-computed-group":           "T | where P == true | summarize (Selected, LabelOut)=arg_min(Y-X, Label) by Key=tolower(G)",
		"arg_min-helper-collision":         "T | where sort_key == 42 and P == true | summarize (Selected, LabelOut)=arg_min(Y-X, Label) by G",
		"arg_min-field-control":            "T | where P == true | summarize (Selected, LabelOut)=arg_min(Y, Label) by G",
		"arg_min-unnamed-control":          "T | where P == true | summarize arg_min(Y-X, Label) by G",
		"arg_min-wildcard-control":         "T | where P == true | summarize arg_min(Y-X, *) by G",
		"arg_min-nondeterministic-control": "T | where P == true | summarize (Selected, LabelOut)=arg_min(rand(), Label) by G",
	}
	b, err := os.ReadFile("future.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != len(frozen) {
		t.Fatalf("got %d fixtures, want all %d frozen cases", len(cases), len(frozen))
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		query, exists := frozen[tc.ID]
		if !exists || seen[tc.ID] || query != tc.Query {
			t.Fatalf("fixture differs from the frozen case set: %q %q", tc.ID, tc.Query)
		}
		seen[tc.ID] = true
	}
	var captures []fixture
	for _, want := range cases {
		t.Run(want.ID, func(t *testing.T) {
			r, o := c.ConvertWith(c.Request{Source: plan.KQL, Target: plan.SPL, Query: want.Query}, c.Total)
			got := fixture{want.ID, want.Query, r, o}
			captures = append(captures, got)
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.MarshalIndent(got, "", "  ")
				wb, _ := json.MarshalIndent(want, "", "  ")
				t.Errorf("full public envelope:\n%s\nwant:\n%s", gb, wb)
			}

			q := kql.Read(want.Query)
			original := captureOwner(q, kql.Read(want.Query))
			prepared := plan.InlineLets(q).Query
			inlined := captureOwner(prepared, plan.InlineLets(kql.Read(want.Query)).Query)
			original.check(t, "after inlining")
			if err := plan.Coverage(q); err != nil {
				t.Errorf("source coverage: %v", err)
			}
			if !strings.HasSuffix(want.ID, "-control") {
				checkTupleInputs(t, q, want.ID)
				checkTupleInputs(t, prepared, want.ID)
			}
			_ = spl.Write(q)
			original.check(t, "after writing original")
			inlined.check(t, "after writing original")
			_ = spl.Write(prepared)
			original.check(t, "after writing prepared")
			inlined.check(t, "after writing prepared")
		})
	}
	if path := os.Getenv("COMPUTED_SELECTOR_CAPTURE_PATH"); path != "" {
		data, err := json.MarshalIndent(captures, "", "  ")
		if err == nil {
			err = os.WriteFile(path, append(data, '\n'), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A fresh read owns the expected graph; no shallow snapshot can alias a mutated
// node. DeepEqual preserves all typed fields (including spans and alias lists),
// while the saved identities catch replacing caller-owned nodes with equal ones.
type owner struct {
	query, before *plan.Query
	root          *plan.Pipeline
	source        *plan.Source
	stages        []plan.Stage
	arguments     []plan.Expr
	keys          []plan.Expr
}

func captureOwner(q, before *plan.Query) owner {
	out := owner{query: q, before: before, root: q.Root, source: q.Root.Source, stages: slices.Clone(q.Root.Stages)}
	for _, st := range q.Root.Stages {
		if a, ok := st.(*plan.Aggregate); ok {
			for _, agg := range a.Aggs {
				out.arguments = append(out.arguments, agg.Args...)
			}
			for _, key := range a.Keys {
				out.keys = append(out.keys, key.Value)
			}
		}
	}
	return out
}

func (o owner) check(t *testing.T, when string) {
	t.Helper()
	if !reflect.DeepEqual(o.query, o.before) {
		t.Errorf("%s: writer changed the complete typed caller plan", when)
	}
	if o.query.Root != o.root || o.query.Root.Source != o.source || len(o.query.Root.Stages) != len(o.stages) {
		t.Errorf("%s: writer replaced caller-owned pipeline/source/stages", when)
		return
	}
	for i, st := range o.stages {
		if o.query.Root.Stages[i] != st {
			t.Errorf("%s: writer replaced caller-owned stage %d", when, i)
		}
	}
	after := captureOwner(o.query, o.before)
	if len(after.arguments) != len(o.arguments) || len(after.keys) != len(o.keys) {
		t.Errorf("%s: writer changed caller-owned tuple/key membership", when)
		return
	}
	for i, expr := range o.arguments {
		if after.arguments[i] != expr {
			t.Errorf("%s: writer replaced caller-owned tuple input %d", when, i)
		}
	}
	for i, expr := range o.keys {
		if after.keys[i] != expr {
			t.Errorf("%s: writer replaced caller-owned grouping input %d", when, i)
		}
	}
}

// Tuple member expressions must continue to refer to the selected input row.
// In particular output alias Y cannot replace the Y read by Difference. This
// checks typed input identity, not a second implementation of backend execution.
func checkTupleInputs(t *testing.T, q *plan.Query, id string) {
	t.Helper()
	var aggregate *plan.Aggregate
	for _, st := range q.Root.Stages {
		if a, ok := st.(*plan.Aggregate); ok {
			aggregate = a
		}
	}
	if aggregate == nil || len(aggregate.Aggs) != 1 || len(aggregate.Aggs[0].Args) != 2 {
		t.Fatal("expected one complete extremal tuple with two original inputs")
	}
	agg := aggregate.Aggs[0]
	wantFn := plan.AggArgMax
	if strings.HasPrefix(id, "arg_min-") {
		wantFn = plan.AggArgMin
	}
	names := []string{"Selected", "LabelOut"}
	if strings.HasSuffix(id, "-overlap") {
		names = []string{"Y", "Difference"}
	}
	if agg.Fn != wantFn || agg.Name != names[0] || !reflect.DeepEqual(agg.Names, names) {
		t.Fatalf("tuple function/names changed: %#v", agg)
	}
	checkOriginalDifference(t, agg.Args[0])
	if strings.HasSuffix(id, "-overlap") {
		checkOriginalDifference(t, agg.Args[1])
	} else if field, ok := agg.Args[1].(*plan.Field); !ok || field.Name != "Label" {
		t.Fatalf("returned value does not read original Label: %#v", agg.Args[1])
	}
	projection, ok := plan.RowProjection(agg, aggregate.Keys)
	if !ok || projection.Mode != plan.Keep || len(projection.Cols) != len(aggregate.Keys)+2 {
		t.Fatal("complete named tuple lost its positional projection")
	}
	for i, name := range names {
		col := projection.Cols[len(aggregate.Keys)+i]
		if col.Name != name || col.From != agg.Args[i] {
			t.Errorf("tuple member %q no longer reads its original selected-row input", name)
		}
	}
}

func checkOriginalDifference(t *testing.T, expr plan.Expr) {
	t.Helper()
	x, ok := expr.(*plan.Arith)
	if !ok || x.Op != "-" {
		t.Fatalf("expected original Y-X arithmetic, got %#v", expr)
	}
	y, yl := x.L.(*plan.Field)
	xfield, xr := x.R.(*plan.Field)
	if !yl || !xr || y.Name != "Y" || xfield.Name != "X" {
		t.Fatalf("arithmetic reads a reassigned alias rather than original Y and X: %#v", x)
	}
}
