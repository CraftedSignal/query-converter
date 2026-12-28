package extremal_semantics_spec_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	c "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

type publicCase struct {
	ID, Query string
	Response  c.Response
	Outcome   *translate.Outcome
}

type negativeCase struct {
	ID, Query, Target, Agreement string
	RequireDifference            bool
}

type readbackCapture struct {
	ID, Query, Target, Agreement, Difference string
}

// Frozen before semantic repair code. The independent source counterexamples
// require one all-null global row for empty input, zero grouped rows, and lexical
// "2" > "10". The final pure table preserves names without evaluating expressions
// on the default row. Zero-field-event survival is a documented row-algebra
// inference; neither these public checks nor syntax acceptance executes a SIEM.
func TestExtremalSemanticPublicContract(t *testing.T) {
	checkPublicContract(t, readPublicCases(t), "EXTREMAL_SEMANTICS_CAPTURE_PATH")
}

func checkPublicContract(t *testing.T, cases []publicCase, captureVariable string) {
	t.Helper()
	var captures []publicCase
	for _, want := range cases {
		t.Run(want.ID, func(t *testing.T) {
			r, o := c.ConvertWith(c.Request{Source: plan.KQL, Target: plan.SPL, Query: want.Query}, c.Total)
			got := publicCase{want.ID, want.Query, r, o}
			captures = append(captures, got)
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.MarshalIndent(got, "", "  ")
				wb, _ := json.MarshalIndent(want, "", "  ")
				t.Errorf("full public envelope:\n%s\nwant:\n%s", gb, wb)
			}
			q := kql.Read(want.Query)
			original := snapshot(q, kql.Read(want.Query))
			prepared := plan.InlineLets(q).Query
			inlined := snapshot(prepared, plan.InlineLets(kql.Read(want.Query)).Query)
			original.check(t)
			for _, input := range []*plan.Query{q, prepared} {
				if err := plan.Coverage(input); err != nil {
					t.Errorf("source coverage: %v", err)
				}
				_ = spl.Write(input)
				original.check(t)
				inlined.check(t)
			}
		})
	}
	writeCapture(t, captureVariable, captures)
}

func TestExtremalSemanticReadbackContract(t *testing.T) {
	var captures []readbackCapture
	for _, tc := range readPublicCases(t) {
		t.Run("complete/"+tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Response.Output)
			captures = append(captures, readbackCapture{"complete/" + tc.ID, tc.Query, tc.Response.Output, agreement, difference})
			if agreement != translate.Same || difference != "" {
				t.Errorf("complete documented idiom: agreement=%q difference=%q; want same", agreement, difference)
			}
		})
	}
	var negatives []negativeCase
	readJSON(t, "negative.json", &negatives)
	if len(negatives) != 26 {
		t.Fatalf("got %d corruptions, want all 26 frozen semantic boundaries", len(negatives))
	}
	seen := map[string]bool{}
	for _, tc := range negatives {
		if seen[tc.ID] || tc.Agreement != translate.Differs || !tc.RequireDifference {
			t.Fatalf("invalid negative fixture %q", tc.ID)
		}
		seen[tc.ID] = true
		t.Run("corrupt/"+tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Target)
			captures = append(captures, readbackCapture{"corrupt/" + tc.ID, tc.Query, tc.Target, agreement, difference})
			if agreement != tc.Agreement || difference == "" {
				t.Errorf("semantic corruption: agreement=%q difference=%q; want differs with a named difference", agreement, difference)
			}
		})
	}
	writeCapture(t, "EXTREMAL_SEMANTICS_READBACK_CAPTURE_PATH", captures)
}

func readPublicCases(t *testing.T) []publicCase {
	t.Helper()
	var cases []publicCase
	readJSON(t, "future.json", &cases)
	if len(cases) != 16 {
		t.Fatalf("got %d public fixtures, want all 16 frozen cases", len(cases))
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		if seen[tc.ID] || tc.Query == "" || tc.Outcome == nil {
			t.Fatalf("invalid public fixture %q", tc.ID)
		}
		seen[tc.ID] = true
	}
	return cases
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(err)
	}
}

func writeCapture(t *testing.T, variable string, value any) {
	t.Helper()
	if path := os.Getenv(variable); path != "" {
		data, err := json.MarshalIndent(value, "", "  ")
		if err == nil {
			err = os.WriteFile(path, append(data, '\n'), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

type ownership struct {
	query, before *plan.Query
	root          *plan.Pipeline
	source        *plan.Source
	stages        []plan.Stage
	args          []plan.Expr
}

func snapshot(q, before *plan.Query) ownership {
	o := ownership{query: q, before: before, root: q.Root, source: q.Root.Source, stages: slices.Clone(q.Root.Stages)}
	for _, st := range q.Root.Stages {
		if a, ok := st.(*plan.Aggregate); ok {
			for _, agg := range a.Aggs {
				o.args = append(o.args, agg.Args...)
			}
		}
	}
	return o
}

func (o ownership) check(t *testing.T) {
	t.Helper()
	if !reflect.DeepEqual(o.query, o.before) {
		t.Error("writer mutated complete typed original/prepared plan")
	}
	if o.query.Root != o.root || o.query.Root.Source != o.source || len(o.query.Root.Stages) != len(o.stages) {
		t.Error("writer replaced caller-owned pipeline/source/stages")
		return
	}
	for i, st := range o.stages {
		if o.query.Root.Stages[i] != st {
			t.Errorf("writer replaced caller-owned stage %d", i)
		}
	}
	after := snapshot(o.query, o.before)
	if len(after.args) != len(o.args) {
		t.Error("writer changed tuple input membership")
		return
	}
	for i, arg := range o.args {
		if after.args[i] != arg {
			t.Errorf("writer replaced original selected-row input %d", i)
		}
	}
}
