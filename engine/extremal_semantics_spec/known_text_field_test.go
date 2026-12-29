package extremal_semantics_spec_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	c "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Score independently has text kind before the selector reads it. Like a
// computed lower(Label) key, numeric-looking Score values require str sorting.
// Targets and complete metadata were frozen before the field-branch repair.
func TestKnownTextFieldExtremalPublicContract(t *testing.T) {
	var captures []publicCase
	for _, want := range knownTextFieldCases(t) {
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
				_ = spl.Write(input)
				original.check(t)
				inlined.check(t)
			}
		})
	}
	writeCapture(t, "KNOWN_TEXT_FIELD_CAPTURE_PATH", captures)
}

func TestKnownTextFieldExtremalReadback(t *testing.T) {
	var captures []readbackCapture
	for _, tc := range knownTextFieldCases(t) {
		t.Run("lexical/"+tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Response.Output)
			captures = append(captures, readbackCapture{"lexical/" + tc.ID, tc.Query, tc.Response.Output, agreement, difference})
			if agreement != translate.Same || difference != "" {
				t.Errorf("lexical known-text field: agreement=%q difference=%q; want same", agreement, difference)
			}
		})
		t.Run("automatic/"+tc.ID, func(t *testing.T) {
			if strings.Count(tc.Response.Output, "str(Score)") != 1 {
				t.Fatal("expected exactly one independently authored lexical Score key")
			}
			target := strings.Replace(tc.Response.Output, "str(Score)", "Score", 1)
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, target)
			captures = append(captures, readbackCapture{"automatic/" + tc.ID, tc.Query, target, agreement, difference})
			if agreement != translate.Differs || difference == "" {
				t.Errorf("automatic known-text field: agreement=%q difference=%q; want differs with a named difference", agreement, difference)
			}
		})
	}
	writeCapture(t, "KNOWN_TEXT_FIELD_READBACK_CAPTURE_PATH", captures)
}

func knownTextFieldCases(t *testing.T) []publicCase {
	t.Helper()
	var cases []publicCase
	readJSON(t, "known_text_field_future.json", &cases)
	frozen := map[string]string{
		"arg_max-known-text-field": "T | where P == true | extend Score=tolower(Label) | summarize (Selected, Value)=arg_max(Score, X) by G",
		"arg_min-known-text-field": "T | where P == true | extend Score=tolower(Label) | summarize (Selected, Value)=arg_min(Score, X) by G",
	}
	if len(cases) != len(frozen) {
		t.Fatalf("got %d fixtures, want both frozen known-text cases", len(cases))
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		if seen[tc.ID] || frozen[tc.ID] != tc.Query || tc.Outcome == nil {
			t.Fatalf("fixture differs from the frozen known-text cases: %q", tc.ID)
		}
		seen[tc.ID] = true
	}
	return cases
}
