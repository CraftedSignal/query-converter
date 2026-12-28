package converter

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSPLRenameCompositeAbsenceNeedsEveryOriginalInput(t *testing.T) {
	for _, source := range []string{
		`search index=alpha | fields - x | union [search index=beta | eval x=1] | rename x AS z | table id`,
		`search index=alpha | union [search index=beta | fields - x] | rename x AS z | table id`,
		`search index=alpha | fields - x | union [search index=beta | fields - x] | rename x AS z | table id z`,
		`search index=alpha | fields - x | union [search index=beta | fields - x] | rename x AS z,unknown AS hidden | table id`,
		`search index=alpha | fields - x | union [search index=beta | fields - x] | opaque x | rename x AS z | table id`,
	} {
		t.Run(source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
			if r.Output != "" {
				t.Fatalf("unproved original input/deletion became executable: %+v", r)
			}
		})
	}
}

func TestSPLRenameCompositeOriginalOwnerMutations(t *testing.T) {
	const source = `search index=alpha | fields - x | union [search index=beta | fields - x] | rename x AS z | table id`
	original := spl.AnalyzeQuery(source)
	raw, _ := json.Marshal(original)
	for _, tc := range []struct {
		name  string
		alter func(*spl.SemanticQuery)
	}{
		{"wrong_root_occurrence", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].PipeStage = 3 }},
		{"wrong_common_input", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Inputs[0].ScopeID = "s2" }},
		{"foreign_common_input_path", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Inputs[0].QueryPath = "subsearches/0" }},
		{"foreign_output_parent", func(q *spl.SemanticQuery) { q.Dataflow.Scopes[4].ParentID = "s2" }},
		{"foreign_union_child_scope", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Inputs[1].ScopeID = "s0" }},
		{"unowned_branch", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Inputs[1].QueryPath = "subsearches/1" }},
		{"different_authored_branch", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Source = `union [search index=beta | fields - y]` }},
		{"extra_opaque_root_payload", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Source += ` | opaque z` }},
		{"extra_pair_not_absent", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Source += `,unknown AS hidden` }},
		{"extra_diagnostic", func(q *spl.SemanticQuery) {
			d := q.Dataflow.Diagnostics[1]
			d.Code = "unknown_semantics"
			q.Dataflow.Diagnostics = append(q.Dataflow.Diagnostics, d)
		}},
		{"different_diagnostic", func(q *spl.SemanticQuery) { q.Dataflow.Diagnostics[1].Message = "unsupported extra rename semantics" }},
		{"missing_diagnostic", func(q *spl.SemanticQuery) { q.Dataflow.Diagnostics = q.Dataflow.Diagnostics[:1] }},
		{"unowned_common_binding", func(q *spl.SemanticQuery) {
			b := q.Dataflow.Bindings[0]
			b.ID = "extra"
			b.StageID = q.Dataflow.Stages[3].ID
			q.Dataflow.Bindings = append(q.Dataflow.Bindings, b)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q spl.SemanticQuery
			if err := json.Unmarshal(raw, &q); err != nil {
				t.Fatal(err)
			}
			tc.alter(&q)
			before, _ := json.Marshal(&q)
			p := sourceFromSPLContext(context.Background(), &q)
			p = lowerSPLMissingCopies(p)
			after, _ := json.Marshal(&q)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("mutated original native graph")
			}
			if p.complete && p.unsupported == "" && !p.resource {
				t.Fatal("accepted foreign/partial composite ownership")
			}
		})
	}
}
