package extremal_semantics_spec_test

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/spl"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Authored before production from the grouped source partition/ownership rules.
// Full public envelopes include metadata; the shared helper also checks original
// and inlined plan ownership. Finite raw-target row checks are retained separately.
func TestGroupedExtremalPublicContract(t *testing.T) {
	var cases []publicCase
	readJSON(t, "grouped_future.json", &cases)
	if len(cases) != 19 {
		t.Fatalf("got %d cases, want 19 frozen grouped cases", len(cases))
	}
	checkPublicContract(t, cases, "GROUPED_EXTREMAL_CAPTURE_PATH")
}

func TestGroupedExtremalReadbackControls(t *testing.T) {
	var cases []publicCase
	readJSON(t, "grouped_future.json", &cases)
	if len(cases) != 19 {
		t.Fatalf("got %d cases, want 19 complete grouped idioms", len(cases))
	}
	var captures []readbackCapture
	for _, tc := range cases {
		t.Run("complete/"+tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Response.Output)
			captures = append(captures, readbackCapture{"complete/" + tc.ID, tc.Query, tc.Response.Output, agreement, difference})
			if agreement != translate.Same || difference != "" {
				t.Errorf("complete grouped idiom: agreement=%q difference=%q; want same", agreement, difference)
			}
		})
	}
	var negatives []negativeCase
	readJSON(t, "grouped_negative.json", &negatives)
	if len(negatives) != 24 {
		t.Fatalf("got %d controls, want 24 frozen boundaries", len(negatives))
	}
	seen := map[string]bool{}
	for _, tc := range negatives {
		if seen[tc.ID] || tc.Agreement != translate.Differs || !tc.RequireDifference {
			t.Fatalf("invalid negative %q", tc.ID)
		}
		seen[tc.ID] = true
		t.Run("corrupt/"+tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Target)
			captures = append(captures, readbackCapture{"corrupt/" + tc.ID, tc.Query, tc.Target, agreement, difference})
			if agreement != tc.Agreement || difference == "" {
				t.Errorf("grouped boundary control: agreement=%q difference=%q; want differs and a named difference", agreement, difference)
			}
		})
	}
	writeCapture(t, "GROUPED_EXTREMAL_READBACK_CAPTURE_PATH", captures)
}

// These five full envelopes retain conservative behavior at an independently
// declared boundary. Their target text is integrity evidence, not a row oracle.
func TestGroupedExtremalAdmissionPublicControls(t *testing.T) {
	var cases []publicCase
	readJSON(t, "grouped_admission_future.json", &cases)
	if len(cases) != 5 {
		t.Fatalf("got %d admission envelopes, want 5", len(cases))
	}
	for _, tc := range cases {
		if tc.Response.Fidelity == "exact" || tc.Outcome == nil {
			t.Fatalf("invalid conservative boundary %q", tc.ID)
		}
	}
	checkPublicContract(t, cases, "GROUPED_EXTREMAL_ADMISSION_CAPTURE_PATH")
}

type groupedAdmissionCase struct{ ID, Shape, Target string }
type groupedAdmissionCapture struct {
	ID, Target, Plan        string
	PerGroup, PerRow, Dedup int
}

// A difference string alone could pass for incidental reasons. Assert actual
// typed admission: complete-looking known-container/unstable idioms must remain
// per-row eventstats plus dedup, with no reconstructed per-group aggregate.
func TestGroupedExtremalTypedAdmissionControls(t *testing.T) {
	var cases []groupedAdmissionCase
	readJSON(t, "grouped_admission_negative.json", &cases)
	if len(cases) != 6 {
		t.Fatalf("got %d typed controls, want 6", len(cases))
	}
	var captures []groupedAdmissionCapture
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			q := spl.Read(tc.Target)
			got := groupedAdmissionCapture{ID: tc.ID, Target: tc.Target, Plan: plan.Dump(q)}
			var prefix, original plan.Expr
			for _, st := range q.Root.Stages {
				switch x := st.(type) {
				case *plan.Aggregate:
					if x.Scope == plan.PerGroup {
						got.PerGroup++
					}
					if x.Scope == plan.PerRow {
						got.PerRow++
					}
				case *plan.Dedup:
					got.Dedup++
				case *plan.Opaque:
					t.Errorf("unexpected opaque input: %s", plan.Dump(q))
				case *plan.Extend:
					for _, set := range x.Sets {
						if set.Name == "G" && prefix == nil {
							prefix = set.Value
						}
						if set.Name == "group_key_1" {
							if c, ok := set.Value.(*plan.Call); ok && c.Fn == plan.FnCoalesce && len(c.Args) == 2 {
								original = c.Args[0]
							}
						}
					}
				}
			}
			captures = append(captures, got)
			if got.PerGroup != 0 || got.PerRow != 1 || got.Dedup != 1 {
				t.Errorf("admission: per-group=%d per-row=%d dedup=%d; want 0/1/1; %s", got.PerGroup, got.PerRow, got.Dedup, got.Plan)
			}
			if tc.Shape == "FnRand" || tc.Shape == "unknown-call" {
				fn := plan.FnRand
				if tc.Shape == "unknown-call" {
					fn = ""
				}
				c, ok := original.(*plan.Call)
				if !ok || c.Fn != fn {
					t.Errorf("original key must retain typed %s: %s", tc.Shape, got.Plan)
				}
				return
			}
			field, ok := original.(*plan.Field)
			if !ok || field.Name != "G" {
				t.Errorf("original key must read prefix G: %s", got.Plan)
			}
			arrayOf := func(e plan.Expr, kind plan.LitKind) bool {
				c, ok := e.(*plan.Call)
				if !ok || c.Fn != plan.FnArray || len(c.Args) == 0 {
					return false
				}
				for _, a := range c.Args {
					l, ok := a.(*plan.Lit)
					if !ok || l.Kind != kind {
						return false
					}
				}
				return true
			}
			valid := false
			switch tc.Shape {
			case "listKind":
				valid = arrayOf(prefix, plan.Int)
			case "truthListKind":
				valid = arrayOf(prefix, plan.Bool)
			case "maybeListKind":
				if c, ok := prefix.(*plan.Call); ok && c.Fn == plan.FnIf && len(c.Args) == 3 {
					valid = arrayOf(c.Args[1], plan.Bool) && arrayOf(c.Args[2], plan.Int)
				}
			case "jsonKind":
				if x, ok := prefix.(*plan.Index); ok {
					if c, ok := x.X.(*plan.Call); ok {
						valid = c.Fn == plan.FnParseJSON
					}
				}
			}
			if !valid {
				t.Errorf("prefix must retain typed %s: %s", tc.Shape, got.Plan)
			}
		})
	}
	writeCapture(t, "GROUPED_EXTREMAL_TYPED_ADMISSION_CAPTURE_PATH", captures)
}
