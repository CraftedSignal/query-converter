package plan

import "testing"

// These failure/ownership contracts and their literal marker oracles precede code.
// Existing named-fillnull helpers supply owned construction and JSON snapshots.
func namedFillnullFusionAggregate() *Aggregate {
	return &Aggregate{Span: Span{70, 95}, Keys: []Key{{Name: "password"}}, Aggs: []Agg{{Name: "count", Fn: AggCount, Native: "count"}}}
}

func TestNamedFillnullFusionApplicabilityAndLegacyProfiles(t *testing.T) {
	cases := []struct {
		name          string
		change        func(*Call)
		fuse, applies bool
	}{
		{"ordinary-string", func(*Call) {}, false, true},
		{"ordinary-empty-string", func(c *Call) { c.Args[1] = Str("") }, false, true},
		{"malformed-function", func(c *Call) { c.Fn = "unknown" }, false, true},
		{"malformed-extra-arg", func(c *Call) { c.Args = append(c.Args, Str("extra")) }, false, true},
		{"numeric-default-zero", func(c *Call) { c.Args[1] = &Lit{Kind: Int, Text: "0"} }, true, false},
		{"synthetic-tstats", func(c *Call) { c.Native = "fillnull_value" }, true, false},
		{"general-coalesce", func(c *Call) { c.Native = "coalesce" }, true, false},
		{"unmarked-coalesce", func(c *Call) { c.Native = ""; c.Lang = "" }, true, false},
		{"foreign-marker", func(c *Call) { c.Lang = KQL }, true, false},
		{"missing-fallback", func(c *Call) { c.Args = c.Args[:1] }, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := namedFillnullStep("password")
			tc.change(step.Sets[0].Value.(*Call))
			agg := namedFillnullFusionAggregate()
			p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{step, agg}}
			before := namedFillnullJSON(t, p)
			if got := fusable(step.Sets[0], agg); got != tc.fuse {
				t.Errorf("fusable=%v want %v", got, tc.fuse)
			}
			if out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 0}, step); applies != tc.applies || proof != NamedFillnullUnknown || out != nil {
				t.Fatal("existing applicability or atomic Unknown changed")
			}
			if before != namedFillnullJSON(t, p) {
				t.Fatal("gate changed borrowed stage, args, or spans")
			}
			q := Finish(Copy(&Query{Lang: SPL, Root: p}))
			want := 2
			if tc.fuse {
				want = 1
			}
			if len(q.Root.Stages) != want {
				t.Fatalf("Finish stages=%d want %d", len(q.Root.Stages), want)
			}
			if tc.fuse {
				a, ok := q.Root.Stages[0].(*Aggregate)
				if !ok || a.Keys[0].Value == nil || a.Span != (Span{20, 95}) {
					t.Fatal("legacy fused key/span changed")
				}
			}
			first := namedFillnullJSON(t, q)
			Finish(q)
			if first != namedFillnullJSON(t, q) {
				t.Fatal("Finish not idempotent")
			}
		})
	}
}

func TestNamedFillnullFusionFinishBoundaryAndOwnedCopies(t *testing.T) {
	step := namedFillnullStep("password")
	agg := namedFillnullFusionAggregate()
	original := &Query{Lang: SPL, Root: &Pipeline{Source: &Source{Kind: SourceRows, Names: []string{"password"}, Rows: [][]Expr{{Str("")}, {Str("seed")}}}, Stages: []Stage{step, agg}}}
	before := namedFillnullJSON(t, original)
	sibling := Copy(original)
	siblingBefore := namedFillnullJSON(t, sibling)
	finished := Finish(Copy(original))
	if len(finished.Root.Stages) != 2 {
		t.Fatal("ordinary source-step boundary was fused")
	}
	kept, ok := finished.Root.Stages[0].(*Extend)
	if !ok || kept.Span != step.Span {
		t.Fatal("ordinary step/span not retained")
	}
	group, ok := finished.Root.Stages[1].(*Aggregate)
	if !ok || group.Span != agg.Span || group.Keys[0].Value != nil {
		t.Fatal("stats key/span changed")
	}
	if out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: finished.Root, Before: 0}, kept); !applies || proof != NamedFillnullIdentity || out == nil {
		t.Fatal("retained closed command failed existing identity proof")
	}
	first := namedFillnullJSON(t, finished)
	Finish(finished)
	if first != namedFillnullJSON(t, finished) {
		t.Fatal("retained Finish not idempotent")
	}
	kept.Sets[0].Value.(*Call).Args[1].(*Lit).Text = "changed"
	finished.Root.Source.Rows[0][0].(*Lit).Text = "changed"
	if before != namedFillnullJSON(t, original) || siblingBefore != namedFillnullJSON(t, sibling) {
		t.Fatal("owned Finish copy shares source, call args, or sibling storage")
	}
}

func TestNamedFillnullFusionCanonUsesSameBoundary(t *testing.T) {
	step := namedFillnullStep("password")
	q := &Query{Lang: SPL, Root: &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{step, namedFillnullFusionAggregate()}}}
	before := namedFillnullJSON(t, q)
	fused := Copy(q)
	set := fused.Root.Stages[0].(*Extend)
	agg := fused.Root.Stages[1].(*Aggregate)
	agg.Keys[0].Value = set.Sets[0].Value
	fused.Root.Stages = fused.Root.Stages[1:]
	if Canon(q, Loose{}) == Canon(fused, Loose{}) {
		t.Fatal("Canon refolded unknown ordinary command past whole-step owner")
	}
	if before != namedFillnullJSON(t, q) {
		t.Fatal("Canon changed borrowed source")
	}
}

func TestNamedFillnullFusionChildFrames(t *testing.T) {
	unknown := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{namedFillnullStep("password"), namedFillnullFusionAggregate()}}
	closed := &Pipeline{Source: &Source{Kind: SourceRows, Names: []string{"password"}, Rows: [][]Expr{{Str("")}, {Str("seed")}}}, Stages: []Stage{namedFillnullStep("password"), namedFillnullFusionAggregate()}}
	original := &Query{Lang: SPL, Root: &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{namedFillnullSeed("password", Str("seed")), &Union{Branches: []*Pipeline{unknown, closed}}}}}
	before := namedFillnullJSON(t, original)
	finished := Finish(Copy(original))
	branches := finished.Root.Stages[1].(*Union).Branches
	for i, p := range branches {
		if len(p.Stages) != 2 {
			t.Fatalf("child %d lost boundary", i)
		}
		step := p.Stages[0].(*Extend)
		out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 0}, step)
		if !applies {
			t.Fatal("child ordinary command not applicable")
		}
		if i == 0 && (proof != NamedFillnullUnknown || out != nil) {
			t.Fatal("parent literal leaked into child")
		}
		if i == 1 && (proof != NamedFillnullIdentity || out == nil) {
			t.Fatal("child's own closed evidence lost")
		}
	}
	branches[1].Source.Rows[0][0].(*Lit).Text = "changed"
	if before != namedFillnullJSON(t, original) {
		t.Fatal("finished child shares original rows/stages")
	}
}
