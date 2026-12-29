package plan

import "testing"

const closedAbsentCreated2 NamedFillnullProof = 2

func closedAbsentStep(names []string, fallback string) *Extend {
	step := namedFillnullStep(names...)
	for i := range step.Sets {
		previous := step.Sets[i].Value.(*Call).Args[1].(*Lit)
		step.Sets[i].Value.(*Call).Args[1] = &Lit{Span: previous.Span, Kind: String, Text: fallback}
	}
	return step
}

func closedAbsentSource(names []string, values ...[]Expr) *Source {
	return &Source{Kind: SourceRows, Names: append([]string(nil), names...), Rows: values}
}

func TestNamedFillnullClosedAbsentAdmittedSteps(t *testing.T) {
	cases := []struct {
		name   string
		source *Source
		fields []string
		want   []string
	}{
		{
			name:   "two-absent-fields",
			source: closedAbsentSource([]string{"marker"}, []Expr{Str("first")}, []Expr{Str("second")}),
			fields: []string{"password", "account"},
			want:   []string{"password", "account"},
		},
		{
			name:   "existing-and-absent-fields",
			source: closedAbsentSource([]string{"existing"}, []Expr{Str("")}, []Expr{Str("seed")}),
			fields: []string{"existing", "password"},
			want:   []string{"existing", "password"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := closedAbsentStep(tc.fields, "x")
			pipeline := &Pipeline{Source: tc.source, Stages: []Stage{step}}
			before := namedFillnullJSON(t, pipeline)
			lowered, proof, applicable := LowerNamedFillnull(PresenceContext{Pipeline: pipeline, Before: 0}, step)
			if !applicable || proof != closedAbsentCreated2 || lowered == nil || lowered == step {
				t.Fatalf("applicable=%v proof=%v lowered=%p", applicable, proof, lowered)
			}
			if lowered.Span != step.Span || lowered.Sequential || len(lowered.Sets) != len(tc.want) {
				t.Fatal("step metadata or complete assignment list changed")
			}
			for i, assignment := range lowered.Sets {
				if assignment.Name != tc.want[i] || assignment.Span != step.Sets[i].Span {
					t.Fatalf("assignment %d name/span changed: %+v", i, assignment)
				}
				if tc.name == "existing-and-absent-fields" && i == 0 {
					field, ok := assignment.Value.(*Field)
					if !ok || field.Name != "existing" {
						t.Fatal("existing qualified field did not retain identity")
					}
					continue
				}
				literal, ok := assignment.Value.(*Lit)
				if !ok || literal.Kind != String || literal.Text != "x" {
					t.Fatalf("absent field %q was not assigned the authored string literal", assignment.Name)
				}
			}
			if before != namedFillnullJSON(t, pipeline) {
				t.Fatal("lowering changed source-owned pipeline storage")
			}
		})
	}
}

func TestNamedFillnullClosedAbsentRefusalControls(t *testing.T) {
	type setup struct {
		name string
		make func() (PresenceContext, *Extend)
	}
	controls := []setup{
		{name: "unknown-source-schema", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "non-adjacent-source-rows", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{Str("seed")}), Stages: []Stage{&Opaque{Reason: NoEffect, Text: "noop"}, step}}
			return PresenceContext{Pipeline: p, Before: 1}, step
		}},
		{name: "nullable-source-cell", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{&Lit{Kind: Null}}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "non-string-source-cell", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{&Lit{Kind: Int, Text: "7"}}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "ragged-source-rows", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker", "other"}, []Expr{Str("first"), Str("x")}, []Expr{Str("second")}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "duplicate-source-column", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker", "marker"}, []Expr{Str("first"), Str("copy")}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "empty-source-column", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"", "marker"}, []Expr{Str("empty-name"), Str("first")}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "empty-event-set", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "x")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "empty-fallback-for-creation", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"password"}, "")
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{Str("first")}), Stages: []Stage{step}}
			return PresenceContext{Pipeline: p, Before: 0}, step
		}},
		{name: "atomic-unknown-sibling", make: func() (PresenceContext, *Extend) {
			step := closedAbsentStep([]string{"known", "missing"}, "x")
			seed := namedFillnullSeed("known", Str("seed"))
			p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{seed, step}}
			return PresenceContext{Pipeline: p, Before: 1}, step
		}},
	}
	for _, tc := range controls {
		t.Run(tc.name, func(t *testing.T) {
			at, step := tc.make()
			before := namedFillnullJSON(t, at.Pipeline)
			lowered, proof, applicable := LowerNamedFillnull(at, step)
			if !applicable || proof != NamedFillnullUnknown || lowered != nil {
				t.Fatalf("invalid creation admitted: applicable=%v proof=%v lowered=%p", applicable, proof, lowered)
			}
			if before != namedFillnullJSON(t, at.Pipeline) {
				t.Fatal("refusal changed source-owned pipeline storage")
			}
		})
	}
}

func TestNamedFillnullClosedAbsentLegacyApplicability(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Call)
	}{
		{name: "ordinary-coalesce", change: func(c *Call) { c.Native = "coalesce" }},
		{name: "numeric-default", change: func(c *Call) { c.Args[1] = &Lit{Kind: Int, Text: "0"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := closedAbsentStep([]string{"password"}, "x")
			tc.change(step.Sets[0].Value.(*Call))
			p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{Str("seed")}), Stages: []Stage{step}}
			if out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 0}, step); applies || proof != NamedFillnullUnknown || out != nil {
				t.Fatal("legacy profile entered the new closed-absent owner")
			}
		})
	}
}

func TestNamedFillnullClosedAbsentOwnsNewLiteralAndNormalizedRows(t *testing.T) {
	step := closedAbsentStep([]string{"password"}, "x")
	p := &Pipeline{Source: closedAbsentSource([]string{"marker"}, []Expr{Str("first")}, []Expr{Str("second")}), Stages: []Stage{step}}
	before := namedFillnullJSON(t, p)
	one, proof, applicable := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 0}, step)
	two, secondProof, secondApplicable := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 0}, step)
	if !applicable || !secondApplicable || proof != closedAbsentCreated2 || secondProof != closedAbsentCreated2 {
		t.Fatal("closed absent creation was not proved for owned-result check")
	}
	firstLiteral, firstOK := one.Sets[0].Value.(*Lit)
	secondLiteral, secondOK := two.Sets[0].Value.(*Lit)
	if !firstOK || !secondOK || firstLiteral.Text != "x" || secondLiteral.Text != "x" || firstLiteral == secondLiteral {
		t.Fatal("new string literal is missing or aliases a sibling result")
	}
	firstLiteral.Text = "changed"
	if before != namedFillnullJSON(t, p) || secondLiteral.Text != "x" {
		t.Fatal("returned literal aliases borrowed source or sibling result storage")
	}

	query := &Query{Lang: SPL, Root: p}
	queryBefore := namedFillnullJSON(t, query)
	normalized := NormalizeNamedFillnull(query)
	sibling := NormalizeNamedFillnull(query)
	siblingBefore := namedFillnullJSON(t, sibling)
	if normalized == query || normalized.Root == query.Root || normalized.Root.Source == query.Root.Source {
		t.Fatal("normalizer returned borrowed query or source storage")
	}
	value, ok := normalized.Root.Stages[0].(*Extend).Sets[0].Value.(*Lit)
	if !ok || value.Text != "x" {
		t.Fatal("normalized absent field did not retain its created literal")
	}
	value.Text = "changed-normalized"
	normalized.Root.Source.Names[0] = "changed-column"
	normalized.Root.Source.Rows[0][0].(*Lit).Text = "changed-row"
	if queryBefore != namedFillnullJSON(t, query) || siblingBefore != namedFillnullJSON(t, sibling) {
		t.Fatal("normalizer's created literal or row source aliases input/sibling storage")
	}
}
