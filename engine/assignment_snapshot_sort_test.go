package converter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSnapshotBranchSortReverseOwnsWholeAdjacentPair(t *testing.T) {
	text := `index=alpha | sort 0 -key,-id | reverse | append [search index=beta | head 0]`
	base := spl.AnalyzeQuery(text)
	before, _ := json.Marshal(base)
	stage, applies, err := splOwnedSortReverse(context.Background(), base, 1)
	if err != nil || !applies || len(stage.sorting) != 2 || stage.sorting[0].nullOrder != "first" || stage.sorting[0].descending {
		t.Fatalf("owned pair %v %v %+v", applies, err, stage)
	}
	for _, tc := range []struct {
		name   string
		change func(*spl.SemanticQuery)
	}{
		{"source payload", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Source += " ignored" }},
		{"bounded sort", func(q *spl.SemanticQuery) { q.Dataflow.Stages[1].Source = "sort 1 -key,-id" }},
		{"sort unsupported option", func(q *spl.SemanticQuery) { q.Dataflow.Stages[1].Source = "sort 0 -key,-id invalid=true" }},
		{"input owner", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Inputs[0].ScopeID = "another" }},
		{"ordinal", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].PipeStage += 1 }},
		{"binding payload", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].BindingIDs = []string{"extra"} }},
		{"scope edge", func(q *spl.SemanticQuery) {
			id := q.Dataflow.Stages[2].OutputScopeID
			for i := range q.Dataflow.Scopes {
				if q.Dataflow.Scopes[i].ID == id {
					q.Dataflow.Scopes[i].ParentID = "another"
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q spl.SemanticQuery
			if err := json.Unmarshal(before, &q); err != nil {
				t.Fatal(err)
			}
			tc.change(&q)
			_, applies, err := splOwnedSortReverse(context.Background(), &q, 1)
			if !applies || err == nil {
				t.Fatal("unowned pair accepted")
			}
		})
	}
	after, _ := json.Marshal(base)
	if string(before) != string(after) {
		t.Fatal("owned sort model mutated")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = splOwnedSortReverse(ctx, base, 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pair cancellation ignored %v", err)
	}
	for _, query := range []string{
		`index=alpha | sort 0 -key,-id | table id | reverse | append [search index=beta | head 0]`,
		`index=alpha | sort 1 -key,-id | reverse | append [search index=beta | head 0]`,
		`index=alpha | reverse | append [search index=beta | head 0]`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Output != "" {
			t.Fatalf("nonadjacent/bounded reverse lost source policy: %+v", r)
		}
	}
}
func TestAssignmentSnapshotBranchCutNullPlacementAndTotalOrder(t *testing.T) {
	query := `union (Alpha | extend a=1,b=2 | extend a=b,b=a | sort by n asc,id asc | take 2 | project id,a,b),(Beta | extend a=3,b=4 | extend a=b,b=a | sort by n asc,id asc | take 1 | project id,a,b)`
	data := map[string][]planRow{"Alpha": {{"id": float64(2), "n": nil}, {"id": float64(3), "n": float64(1)}, {"id": float64(1), "n": nil}}, "Beta": {{"id": float64(4), "n": float64(0)}, {"id": float64(5), "n": nil}}}
	want := []planRow{{"id": float64(1), "a": float64(2), "b": float64(1)}, {"id": float64(2), "a": float64(2), "b": float64(1)}, {"id": float64(5), "a": float64(4), "b": float64(3)}}
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Status != "warning" {
		t.Fatalf("bounded owned reverse refused %+v", r)
	}
	assertPlanRows(t, snapshotSyntaxBag(t, "kql", query, data), want)
	assertPlanRows(t, snapshotSyntaxBag(t, "spl", r.Output, map[string][]planRow{"YOUR_INDEX_1": data["Alpha"], "YOUR_INDEX_2": data["Beta"]}), want)
}
