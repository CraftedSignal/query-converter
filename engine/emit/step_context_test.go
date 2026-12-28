package emit

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func contextSource() *plan.Source { return &plan.Source{Kind: plan.SourceNamed, Names: []string{"T"}} }
func contextFilter() *plan.Filter {
	return &plan.Filter{Cond: &plan.Lit{Kind: plan.Bool, Text: "true"}}
}

func TestStepContextFreshRootSubInlineAndRestoration(t *testing.T) {
	refused := contextFilter()
	parent := contextFilter()
	after := contextFilter()
	subStage := contextFilter()
	inlineStage := contextFilter()
	sub := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{subStage}}
	inline := &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{inlineStage}}
	root := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{refused, parent, after}}
	var seenSub, seenInline, seenAfter bool
	d := Dialect{Lang: plan.KQL, Rows: true, Source: func(_ *plan.Source, _ *plan.Filter, _ *Writer) (string, bool, *Cannot) { return "Source", false, nil }}
	d.Step = func(group []plan.Stage, w *Writer) (string, *Cannot) {
		at := w.StepContext()
		switch group[0] {
		case refused:
			if at.Pipeline != root || at.Before != 0 || at.Lost || len(at.Unfaithful) != 0 {
				t.Fatal("root frame not fresh")
			}
			return "", NoAtomic(plan.NotMapped, "first")
		case parent:
			if at.Pipeline != root || at.Before != 1 || !at.Lost || !at.Unfaithful[refused] {
				t.Fatal("root refusal evidence lost")
			}
			// StepContext owns its snapshot; mutations cannot edit the frame.
			delete(at.Unfaithful, refused)
			if !w.StepContext().Unfaithful[refused] {
				t.Fatal("context map aliases frame")
			}
			if _, no := w.Sub(sub); no != nil {
				t.Fatal(no)
			}
			restored := w.StepContext()
			if restored.Pipeline != root || restored.Before != 1 || !restored.Unfaithful[refused] {
				t.Fatal("Sub did not restore parent")
			}
			if _, no := w.Inline(inline); no != nil {
				t.Fatal(no)
			}
			restored = w.StepContext()
			if restored.Pipeline != root || restored.Before != 1 || !restored.Unfaithful[refused] {
				t.Fatal("Inline did not restore parent")
			}
			return "where true", nil
		case subStage:
			seenSub = true
			if at.Pipeline != sub || at.Before != 0 || at.Lost || len(at.Unfaithful) != 0 {
				t.Fatal("parent failure leaked into Sub")
			}
			return "where true", nil
		case inlineStage:
			seenInline = true
			if at.Pipeline != inline || at.Before != 0 || at.Lost || len(at.Unfaithful) != 0 {
				t.Fatal("parent failure leaked into Inline")
			}
			return "where true", nil
		case after:
			seenAfter = true
			if at.Pipeline != root || at.Before != 2 || !at.Unfaithful[refused] || at.Unfaithful[subStage] || at.Unfaithful[inlineStage] {
				t.Fatal("cross-pipeline refusal/proof leak")
			}
			return "where true", nil
		}
		t.Fatal("unexpected callback")
		return "", nil
	}
	WritePipe(d, &plan.Query{Lang: plan.SPL, Root: root})
	if !seenSub || !seenInline || !seenAfter {
		t.Fatal("context fixture path not reached")
	}
}

func TestStepContextBypassedGroupAndChildFailure(t *testing.T) {
	bypass := &plan.Opaque{Lang: plan.SPL, Reason: plan.NoEquivalent, What: "fillnull", Text: "fillnull value=x password"}
	nested := contextFilter()
	parent := contextFilter()
	after := contextFilter()
	child := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{nested}}
	root := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{bypass, parent, after}}
	seen := false
	d := Dialect{Lang: plan.KQL, Rows: true, Source: func(_ *plan.Source, _ *plan.Filter, _ *Writer) (string, bool, *Cannot) { return "Source", false, nil }}
	d.Step = func(group []plan.Stage, w *Writer) (string, *Cannot) {
		at := w.StepContext()
		switch group[0] {
		case parent:
			if !at.Unfaithful[bypass] || !at.Lost {
				t.Fatal("bypassed foreign group not recorded")
			}
			_, no := w.Sub(child)
			if no == nil || !no.Atomic {
				t.Fatal("child failure lost atomic protocol")
			}
			restored := w.StepContext()
			if restored.Pipeline != root || restored.Before != 1 || restored.Unfaithful[nested] {
				t.Fatal("child failure leaked before parent disposition")
			}
			return "", no
		case nested:
			if at.Pipeline != child || at.Lost || len(at.Unfaithful) != 0 {
				t.Fatal("child frame not fresh")
			}
			return "", NoAtomic(plan.NoEquivalent, plan.WhatStringPresence)
		case after:
			seen = true
			if at.Pipeline != root || at.Before != 2 || !at.Unfaithful[bypass] || !at.Unfaithful[parent] || at.Unfaithful[nested] {
				t.Fatal("failed parent group evidence incorrect")
			}
			return "where true", nil
		}
		t.Fatal("bypassed/unknown group reached callback")
		return "", nil
	}
	WritePipe(d, &plan.Query{Lang: plan.SPL, Root: root})
	if !seen {
		t.Fatal("post-failure callback missing")
	}
}

func TestStepContextSyntheticPartialGroupsDoNotCommit(t *testing.T) {
	good := &plan.Lit{Kind: plan.Bool, Text: "true"}
	bad := &plan.Lit{Kind: plan.Bool, Text: "false"}
	original := &plan.Filter{Cond: &plan.And{Items: []plan.Expr{good, bad}}}
	after := contextFilter()
	root := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{original, after}}
	probes := 0
	seenAfter := false
	d := Dialect{Lang: plan.KQL, Rows: true, Source: func(_ *plan.Source, _ *plan.Filter, _ *Writer) (string, bool, *Cannot) { return "Source", false, nil }}
	d.Step = func(group []plan.Stage, w *Writer) (string, *Cannot) {
		at := w.StepContext()
		if group[0] == after {
			seenAfter = true
			if at.Pipeline != root || at.Before != 1 || !at.Unfaithful[original] || len(at.Unfaithful) != 1 {
				t.Fatal("synthetic probe committed failure/state")
			}
			return "where true", nil
		}
		if at.Pipeline != root || at.Before != 0 {
			t.Fatal("synthetic probe lost original location")
		}
		if group[0] == original {
			return "", No(plan.NotMapped, "condition")
		}
		probes++
		f := group[0].(*plan.Filter)
		if f.Cond == good {
			return "where true", nil
		}
		return "", No(plan.NotMapped, "condition")
	}
	WritePipe(d, &plan.Query{Lang: plan.SPL, Root: root})
	if probes == 0 || !seenAfter {
		t.Fatal("partial context path missing")
	}
}

func TestStepContextAtomicRefusalSkipsPartialExtraction(t *testing.T) {
	original := &plan.Filter{Cond: &plan.And{Items: []plan.Expr{&plan.Lit{Kind: plan.Bool, Text: "true"}, &plan.Lit{Kind: plan.Bool, Text: "false"}}}}
	root := &plan.Pipeline{Source: contextSource(), Stages: []plan.Stage{original}}
	calls := 0
	d := Dialect{Lang: plan.KQL, Rows: true, Source: func(_ *plan.Source, _ *plan.Filter, _ *Writer) (string, bool, *Cannot) { return "Source", false, nil }}
	d.Step = func(_ []plan.Stage, _ *Writer) (string, *Cannot) {
		calls++
		return "", NoAtomic(plan.NoEquivalent, plan.WhatStringPresence)
	}
	result := WritePipe(d, &plan.Query{Lang: plan.SPL, Root: root})
	if calls != 1 || len(result.Carried) != 1 || result.Carried[0].What != plan.WhatStringPresence {
		t.Fatal("atomic source step was split or lost")
	}
}
