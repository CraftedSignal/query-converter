package converter

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSPLRenameAllPairsOverwriteAndIdentity(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"bound_existing_destination", `search index=alpha | eval a=1,b=7 | rename a AS b | table id b`, `Source | extend a=1 | extend b=7 | project-away b | project-rename b=a | project id, b`},
		{"mixed_existing_destinations", `search index=alpha | fields - x | eval a=1,b=7,z=9 | rename a AS b,x AS z | table id b`, `Source | project-away x | extend a=1 | extend b=7 | extend z=9 | project-away b | project-rename b=a | project-away z | project id, b`},
		{"closed_input_then_explicit_output_order", `search index=alpha | eval a=1,b=7 | table id a b | rename a AS b | table id b`, `Source | extend a=1 | extend b=7 | project id, a, b | project-away b | project-rename b=a | project id, b`},
		{"unknown_identity_needs_no_value_profile", `search x=1 | rename unseen AS unseen`, `Source | where x == 1`},
		{"intrinsic_identity_does_not_read_metadata", `search index=alpha | rename index AS index | table id`, `Source | project id`},
		{"intrinsic_identity_retains_later_real_read", `search index=alpha | rename index AS index | table index`, `Source | extend index="alpha" | project index`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := spl.AnalyzeQuery(tc.source)
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			evidence, _ := json.Marshal(map[string]any{"source": tc.source, "native": native, "response": r, "expected_output": tc.want})
			t.Logf("RENAME_PAIR_EXPANDED_EVIDENCE %s", evidence)
			if native.ExpressionIncomplete || len(native.Errors) != 0 || native.Dataflow == nil || !native.Dataflow.Complete {
				t.Fatal("original fixture must be native-complete")
			}
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("rename overwrite/identity was not preserved: %+v; want %q", r, tc.want)
			}
			if strings.Contains(tc.source, "rename a AS b") {
				input := []planRow{{"id": float64(7), "b": float64(17)}, {"id": float64(7), "b": nil}, {"id": float64(0)}}
				want := []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}}
				for _, side := range []struct{ language, text string }{{"spl", tc.source}, {"kql", r.Output}} {
					rows, err := absentRenameSyntaxRows(side.language, side.text, input)
					if err != nil || !reflect.DeepEqual(rows, want) {
						t.Fatalf("%s actual-syntax rows=%v error=%v want=%v", side.language, rows, err, want)
					}
				}
			}
		})
	}
}

func TestSPLRenameAllPairsOriginalOwnerMutations(t *testing.T) {
	const source = `search index=alpha | fields - x | eval a=1,z=9 | rename x AS z,a AS b | table id b`
	original := spl.AnalyzeQuery(source)
	if original.ExpressionIncomplete || len(original.Errors) > 0 || original.Dataflow == nil || !original.Dataflow.Complete {
		t.Fatal("original model must be complete")
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		alter func(*spl.SemanticQuery)
	}{
		{"removed_destination_omitted", func(q *spl.SemanticQuery) { q.Dataflow.Scopes[5].RemovedFields = []string{"x", "a"} }},
		{"removed_source_order_changed", func(q *spl.SemanticQuery) { q.Dataflow.Scopes[5].RemovedFields = []string{"a", "x", "z"} }},
		{"coherent_rewire_to_earlier_scope", func(q *spl.SemanticQuery) {
			q.Dataflow.Stages[3].Inputs[0].ScopeID = "s1"
			q.Dataflow.Bindings[2].InputScopeID = "s1"
			q.Dataflow.Scopes[5].ParentID = "s1"
		}},
		{"binding_input_foreign", func(q *spl.SemanticQuery) { q.Dataflow.Bindings[2].InputScopeID = "s0" }},
		{"compacted_ordinal_changed_to_source_pair_index", func(q *spl.SemanticQuery) { q.Dataflow.Bindings[2].Ordinal = 1 }},
		{"stage_duplicate_binding_id", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].BindingIDs = []string{"b2", "b2"} }},
		{"unlisted_original_binding", func(q *spl.SemanticQuery) {
			b := q.Dataflow.Bindings[2]
			b.ID, b.Field = "foreign_binding", "foreign_output"
			q.Dataflow.Bindings = append(q.Dataflow.Bindings, b)
		}},
		{"source_omits_authored_missing_pair", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Source = " rename a AS b " }},
		{"source_has_extra_opaque_payload", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Source += " | eval z=opaque(a)" }},
		{"output_parent_foreign", func(q *spl.SemanticQuery) { q.Dataflow.Scopes[5].ParentID = "s0" }},
		{"output_scope_cycle", func(q *spl.SemanticQuery) { q.Dataflow.Scopes[5].ParentID = q.Dataflow.Scopes[5].ID }},
		{"pipe_stage_ordinal_foreign", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].PipeStage = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q spl.SemanticQuery
			if err := json.Unmarshal(raw, &q); err != nil {
				t.Fatal(err)
			}
			tc.alter(&q)
			before, _ := json.Marshal(&q)
			p := sourceFromSPLContext(context.Background(), &q)
			after, _ := json.Marshal(&q)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("consumer mutated original native ownership")
			}
			if p.complete && p.unsupported == "" && p.invalid == "" && !p.resource {
				t.Fatalf("malformed original rename model accepted: %+v", p)
			}
		})
	}
}

func TestSPLRenameAllPairsCompositeOriginalStages(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{
			"branch_local_absence",
			`search index=alpha | fields - x | rename x AS z | union [search index=beta | fields - x | rename x AS z] | table id`,
			`Source_1 | project-away x | project-away z | union (Source_2 | project-away x | project-away z) | project id`,
		},
		{
			"common_absence_after_union",
			`search index=alpha | fields - x | union [search index=beta | fields - x] | rename x AS z | table id`,
			`Source_1 | project-away x | union (Source_2 | project-away x) | project-away z | project id`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := spl.AnalyzeQuery(tc.source)
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			evidence, _ := json.Marshal(map[string]any{"source": tc.source, "native": native, "response": r, "expected_output": tc.want})
			t.Logf("RENAME_PAIR_COMPOSITE_EVIDENCE %s", evidence)
			if len(native.Errors) > 0 {
				t.Fatal("original composite contains native syntax errors")
			}
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("original composite rename was lost/reparsed without its prefix: %+v; want %q", r, tc.want)
			}
		})
	}
}
