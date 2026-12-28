package plan

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The failure inventory and these bytes precede production and all RED runs.
func namedFillnullStep(names ...string) *Extend {
	out := &Extend{Span: Span{20, 60}}
	for i, name := range names {
		at := Span{30 + i, 31 + i}
		out.Sets = append(out.Sets, Assign{Span: at, Name: name, Value: &Call{Span: at, Fn: FnCoalesce, Native: "fillnull", Lang: SPL, Args: []Expr{&Field{Span: at, Name: name}, &Lit{Span: at, Kind: String, Text: "x"}}}})
	}
	return out
}

func namedFillnullSeed(name string, value Expr) *Extend {
	return &Extend{Sequential: true, Sets: []Assign{{Name: name, Value: value}}}
}

func namedFillnullJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNamedFillnullContextAndApplicability(t *testing.T) {
	step := namedFillnullStep("password")
	seed := namedFillnullSeed("password", Str("seed"))
	p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{seed, step}}
	at := PresenceContext{Pipeline: p, Before: 1, Unfaithful: map[Stage]bool{}}
	before := namedFillnullJSON(t, p)
	if out, proof, applies := LowerNamedFillnull(at, step); !applies || proof != NamedFillnullIdentity || out == nil {
		t.Fatal("proved current named step was not admitted")
	}
	for _, bad := range []PresenceContext{{}, {Pipeline: p, Before: -1}, {Pipeline: p, Before: 3}, {Pipeline: p, Before: 0}, {Pipeline: p, Before: 1, Visible: step.Sets}} {
		if out, proof, applies := LowerNamedFillnull(bad, step); !applies || proof != NamedFillnullUnknown || out != nil {
			t.Fatal("invalid/current-prefix context admitted a named step")
		}
	}
	for _, bad := range []PresenceContext{{}, {Pipeline: p, Before: -1}, {Pipeline: p, Before: 3}} {
		if _, known := StringLiteralAt(bad, Str("seed")); known {
			t.Fatal("invalid context was clamped/admitted")
		}
	}
	current := &Extend{Sequential: true, Sets: []Assign{{Name: "a", Value: Str("seed")}, {Name: "b", Value: F("a")}}}
	forged := PresenceContext{Pipeline: &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{current}}, Before: 0, Visible: []Assign{{Name: "a", Value: Str("seed")}}}
	if _, known := StringLiteralAt(forged, F("a")); known {
		t.Fatal("forged equal-looking Visible prefix admitted")
	}
	other := namedFillnullStep("password")
	if out, proof, applies := LowerNamedFillnull(at, other); !applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("non-current stage pointer admitted")
	}
	ordinary := namedFillnullStep("password")
	ordinary.Sets[0].Value.(*Call).Native = "coalesce"
	p.Stages[1] = ordinary
	if out, proof, applies := LowerNamedFillnull(at, ordinary); applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("ordinary eval/coalesce became named fillnull")
	}
	numeric := namedFillnullStep("password")
	numeric.Sets[0].Value.(*Call).Args[1] = &Lit{Kind: Int, Text: "0"}
	p.Stages[1] = numeric
	if out, proof, applies := LowerNamedFillnull(at, numeric); applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("numeric fallback was intercepted/downgraded")
	}
	malformed := namedFillnullStep("password")
	malformed.Sets[0].Value.(*Call).Args = append(malformed.Sets[0].Value.(*Call).Args, Str("extra"))
	p.Stages[1] = malformed
	if out, proof, applies := LowerNamedFillnull(at, malformed); !applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("malformed candidate fell through or was admitted")
	}
	p.Stages[1] = step
	if before != namedFillnullJSON(t, p) || len(at.Unfaithful) != 0 {
		t.Fatal("borrowed pipeline or evidence map changed")
	}
}

func TestNamedFillnullLiteralOriginAndUnchangedFacts(t *testing.T) {
	current := &Extend{Sequential: true, Sets: []Assign{{Name: "original", Value: Str("seed")}, {Name: "pwdcopy", Value: F("original")}, {Name: "original", Value: F("unknown")}}}
	p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{current}}
	at := PresenceContext{Pipeline: p, Before: 0, Visible: current.Sets[:2]}
	before := namedFillnullJSON(t, p)
	if value, known := StringLiteralAt(at, F("pwdcopy")); !known || value != "seed" {
		t.Fatal("visible alias origin missing")
	}
	at.Visible = current.Sets
	if _, known := StringLiteralAt(at, F("original")); known {
		t.Fatal("unknown overwrite retained origin")
	}
	if value, known := StringLiteralAt(at, F("pwdcopy")); !known || value != "seed" {
		t.Fatal("later source overwrite changed earlier alias value")
	}
	lower := &Call{Fn: FnLower, Args: []Expr{F("pwdcopy")}}
	if got := ValueFactsAt(at, lower); got != (ValueFacts{NonNull: true, String: true}) {
		t.Fatalf("existing lower facts changed: %+v", got)
	}
	if _, known := StringLiteralAt(at, lower); known {
		t.Fatal("FnLower inherited literal-only origin")
	}
	if value, known := StringLiteralAt(at, Str("")); !known || value != "" {
		t.Fatal("literal origin reader confused empty with unknown")
	}
	for _, value := range []Expr{&Lit{Kind: Null}, &Lit{Kind: Int, Text: "7"}, &Call{Fn: FnRand}} {
		if _, known := StringLiteralAt(at, value); known {
			t.Fatal("excluded value acquired string literal origin")
		}
	}
	if before != namedFillnullJSON(t, p) {
		t.Fatal("Visible or assignment storage changed")
	}
	for _, stages := range [][]Stage{
		{namedFillnullSeed("password", Str("seed")), namedFillnullSeed("pwdcopy", F("password")), namedFillnullSeed("pwdcopy", F("unknown"))},
		{namedFillnullSeed("payload.password", Str("seed")), namedFillnullSeed("payload", F("unknown"))},
	} {
		name := "pwdcopy"
		if len(stages) == 2 {
			name = "payload.password"
		}
		q := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: stages}
		if _, known := StringLiteralAt(PresenceContext{Pipeline: q, Before: len(stages)}, F(name)); known {
			t.Fatal("overwrite/ancestor overlap retained stale alias origin")
		}
	}
	barrier := &Opaque{Lang: SPL, Reason: NotMapped, What: "anomalousvalue", Text: "anomalousvalue password"}
	p = &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{namedFillnullSeed("password", Str("seed")), barrier}}
	at = PresenceContext{Pipeline: p, Before: 2, Unfaithful: map[Stage]bool{barrier: true}}
	if _, known := StringLiteralAt(at, F("password")); known {
		t.Fatal("origin crossed unfaithful source step")
	}
	p.Stages = append(p.Stages, namedFillnullSeed("password", Str("fresh")))
	at.Before = 3
	if value, known := StringLiteralAt(at, F("password")); !known || value != "fresh" {
		t.Fatal("fresh post-barrier literal did not reestablish origin")
	}
	if !reflect.DeepEqual(at.Unfaithful, map[Stage]bool{barrier: true}) {
		t.Fatal("borrowed map changed")
	}
}

func TestNamedFillnullAtomicityAndOwnedResults(t *testing.T) {
	step := namedFillnullStep("a", "b")
	source := &Source{Kind: SourceRows, Names: []string{"a", "b"}, Rows: [][]Expr{{Str(""), Str("seed")}, {Str("seed"), Str("")}}}
	p := &Pipeline{Source: source, Stages: []Stage{step}}
	at := PresenceContext{Pipeline: p, Before: 0}
	before := namedFillnullJSON(t, p)
	if got := ValueFactsAt(at, F("a")); got != (ValueFacts{}) {
		t.Fatal("SourceRows broadened older value facts")
	}
	one, proof, applies := LowerNamedFillnull(at, step)
	if !applies || proof != NamedFillnullIdentity || one == nil || one == step || one.Sequential || one.Span != step.Span || len(one.Sets) != 2 {
		t.Fatal("whole native identity/metadata/ownership wrong")
	}
	two, _, _ := LowerNamedFillnull(at, step)
	for i, a := range one.Sets {
		if a.Name != step.Sets[i].Name || a.Span != step.Sets[i].Span || a.Value.(*Field).Name != a.Name {
			t.Fatal("identity assignment or source span changed")
		}
	}
	one.Sets[0].Name = "changed"
	one.Sets[1].Value.(*Field).Name = "changed"
	if before != namedFillnullJSON(t, p) || two.Sets[0].Name != "a" || two.Sets[1].Value.(*Field).Name != "b" {
		t.Fatal("returned stage aliases source or sibling storage")
	}
	unknown := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{namedFillnullSeed("a", Str("seed")), step}}
	if out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: unknown, Before: 1}, step); !applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("unknown sibling leaked a partial native stage")
	}
	p.Stages = []Stage{&Opaque{Reason: NoEffect}, step}
	if out, proof, applies := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: 1}, step); !applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("direct-row adjacency silently expanded")
	}
}

func TestNamedFillnullNormalizerOwnsRowsAndSiblingQueries(t *testing.T) {
	q := &Query{Lang: SPL, Root: &Pipeline{Source: &Source{Kind: SourceRows, Names: []string{"password"}, Rows: [][]Expr{{Str("")}, {Str("seed")}}}, Stages: []Stage{namedFillnullStep("password")}}}
	before := namedFillnullJSON(t, q)
	one, two := NormalizeNamedFillnull(q), NormalizeNamedFillnull(q)
	if one == q || one.Root == q.Root || one.Root.Source == q.Root.Source {
		t.Fatal("normalizer returned borrowed query/source")
	}
	if _, ok := one.Root.Stages[0].(*Extend).Sets[0].Value.(*Field); !ok {
		t.Fatal("normalizer did not use whole-step identity owner")
	}
	sibling := namedFillnullJSON(t, two)
	one.Root.Source.Names[0] = "changed"
	one.Root.Source.Rows[0][0].(*Lit).Text = "changed"
	one.Root.Stages[0].(*Extend).Sets[0].Name = "changed"
	if before != namedFillnullJSON(t, q) || sibling != namedFillnullJSON(t, two) {
		t.Fatal("source rows/names/stages share input or sibling mutable storage")
	}
}

func TestNamedFillnullNormalizationUsesOriginalStageContexts(t *testing.T) {
	first, second := namedFillnullStep("password"), namedFillnullStep("password")
	p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{namedFillnullSeed("password", Str("seed")), first, second}}
	at := PresenceContext{Pipeline: p, Before: 2}
	if out, proof, applies := LowerNamedFillnull(at, second); !applies || proof != NamedFillnullUnknown || out != nil {
		t.Fatal("actual original coalesce predecessor granted new literal origin")
	}
	q := &Query{Lang: SPL, Root: p}
	before := namedFillnullJSON(t, q)
	normalized := NormalizeNamedFillnull(q)
	if _, ok := normalized.Root.Stages[1].(*Extend).Sets[0].Value.(*Field); !ok {
		t.Fatal("first proved step was not lowered")
	}
	later, ok := normalized.Root.Stages[2].(*Extend).Sets[0].Value.(*Call)
	if !ok || later.Fn != FnCoalesce || later.Native != "fillnull" || later.Lang != SPL {
		t.Fatal("earlier rewritten identity leaked facts into later proof")
	}
	if before != namedFillnullJSON(t, q) {
		t.Fatal("normalization changed original stage contexts")
	}
}
