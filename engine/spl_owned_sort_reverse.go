package converter

import (
	"context"
	"fmt"
	"strings"

	spl "github.com/craftedsignal/spl-parser"
)

// A whole original sort0/reverse pair must be recognized before the branch
// builder reparses stages individually. No cut or unknown payload is moved.
func splOwnedSortReverse(ctx context.Context, q *spl.SemanticQuery, start int) (queryStage, bool, error) {
	if q == nil || q.Dataflow == nil || start < 0 || start+1 >= len(q.Dataflow.Stages) {
		return queryStage{}, false, nil
	}
	a, b := q.Dataflow.Stages[start], q.Dataflow.Stages[start+1]
	if a.Command != "sort" || b.Command != "reverse" {
		return queryStage{}, false, nil
	}
	w := splSnapshotRegionsWork{coverage: newSPLSearchCoverage(ctx)}
	fail := func() (queryStage, bool, error) {
		return queryStage{}, true, fmt.Errorf("SPL sort/reverse requires two fully owned adjacent unbounded ordering stages with complete field/options coverage.")
	}
	for _, s := range []spl.DataflowStage{a, b} {
		if err := w.spend(1+len(s.BindingIDs), s.ID, s.Source); err != nil {
			return queryStage{}, true, err
		}
		if s.ID == "" || s.Pipeline != 0 || s.Effect != "retain" || len(s.BindingIDs) != 0 || len(s.Inputs) != 1 || s.Inputs[0].ScopeID == "" || s.Inputs[0].QueryPath != "" || s.OutputScopeID == "" || s.OutputScopeID == s.Inputs[0].ScopeID {
			return fail()
		}
		stageCount, inputCount, outputCount := 0, 0, 0
		for _, owned := range q.Dataflow.Stages {
			if err := w.spend(1); err != nil {
				return queryStage{}, true, err
			}
			if owned.ID == s.ID {
				stageCount++
			}
		}
		for _, binding := range q.Dataflow.Bindings {
			if err := w.spend(1); err != nil {
				return queryStage{}, true, err
			}
			if binding.StageID == s.ID {
				return fail()
			}
		}
		for _, scope := range q.Dataflow.Scopes {
			if err := w.spend(1 + len(scope.BindingIDs) + len(scope.RemovedFields)); err != nil {
				return queryStage{}, true, err
			}
			if scope.ID == s.Inputs[0].ScopeID && scope.Pipeline == 0 {
				inputCount++
			}
			if scope.ID == s.OutputScopeID {
				outputCount++
				if scope.Pipeline != 0 || scope.Mode != "inherit" || scope.ParentID != s.Inputs[0].ScopeID || len(scope.BindingIDs) != 0 || len(scope.RemovedFields) != 0 {
					return fail()
				}
			}
		}
		if stageCount != 1 || inputCount != 1 || outputCount != 1 {
			return fail()
		}
	}
	if a.ID == b.ID || b.PipeStage != a.PipeStage+1 || b.Inputs[0].ScopeID != a.OutputScopeID {
		return fail()
	}
	ts, err := w.coverage.lexExact(a.Source)
	if err != nil {
		return queryStage{}, true, err
	}
	if len(ts) < 3 || !strings.EqualFold(ts[0].text, "sort") || ts[1].text != "0" || ts[1].kind == "QUOTED_STRING" {
		return fail()
	}
	text, err := w.source(ts[2:])
	if err != nil {
		return queryStage{}, true, err
	}
	keys, ok := parseSPLSort(text)
	if !ok {
		return fail()
	}
	reverse, err := w.coverage.lexExact(b.Source)
	if err != nil {
		return queryStage{}, true, err
	}
	if len(reverse) != 1 || !strings.EqualFold(reverse[0].text, "reverse") {
		return fail()
	}
	if err := w.spend(len(keys)); err != nil {
		return queryStage{}, true, err
	}
	for i := range keys {
		keys[i].descending = !keys[i].descending
		keys[i].nullOrder = "first"
	}
	return queryStage{kind: "sort", sorting: keys}, true, w.coverage.contextErr()
}
