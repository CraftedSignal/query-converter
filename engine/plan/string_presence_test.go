package plan

import (
	"encoding/json"
	"reflect"
	"testing"
)

func stringPresenceMatch(pattern string) *Match {
	return &Match{Span: Span{7, 91}, Kind: Regex, X: &Field{Span: Span{11, 19}, Name: "password"}, Pattern: &Lit{Span: Span{20, 89}, Kind: String, Text: pattern}, Flavor: SPL}
}

func stringPresenceSeed(value Expr, sequential bool) *Extend {
	return &Extend{Sets: []Assign{{Name: "password", Value: value}}, Sequential: sequential}
}

func TestStringPresenceFactsAndLegacyContract(t *testing.T) {
	empty := stringPresenceSeed(Str(""), true)
	p := &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{empty}}
	at := PresenceContext{Pipeline: p, Before: 1, Unfaithful: map[Stage]bool{}}
	before, _ := json.Marshal(p)
	mapBefore := map[Stage]bool{}
	for k, v := range at.Unfaithful {
		mapBefore[k] = v
	}
	if got := ValueFactsAt(at, F("password")); got != (ValueFacts{NonNull: true, String: true}) {
		t.Fatalf("empty string is present: %+v", got)
	}
	if Present(p.Stages, 1, "password") {
		t.Fatal("legacy sequential/literal-empty contract was broadened")
	}
	for _, bad := range []int{-1, 2} {
		badAt := at
		badAt.Before = bad
		if got := ValueFactsAt(badAt, Str("literal")); got != (ValueFacts{}) {
			t.Fatalf("invalid Before %d was clamped/admitted: %+v", bad, got)
		}
	}
	after, _ := json.Marshal(p)
	if string(before) != string(after) || !reflect.DeepEqual(mapBefore, at.Unfaithful) {
		t.Fatal("borrowed pipeline/map mutated")
	}
	for _, value := range []Expr{&Lit{Kind: Null}, &Lit{Kind: Int, Text: "7"}, &Index{X: F("payload"), Key: Str("password")}, &Call{Fn: FnRand}} {
		if got := ValueFactsAt(at, value); got != (ValueFacts{}) {
			t.Fatalf("excluded typed value admitted: %T %+v", value, got)
		}
	}
}

func TestStringPresenceVisibleAliasesOverwritesAndBarriers(t *testing.T) {
	current := &Extend{Sequential: true, Sets: []Assign{{Name: "password", Value: Str("")}, {Name: "alias", Value: F("password")}, {Name: "password", Value: F("unknown")}}}
	p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{current}}
	at := PresenceContext{Pipeline: p, Before: 0, Visible: current.Sets[:2], Unfaithful: map[Stage]bool{}}
	before, _ := json.Marshal(current.Sets)
	if got := ValueFactsAt(at, F("alias")); got != (ValueFacts{NonNull: true, String: true}) {
		t.Fatal("visible source-order alias not proved")
	}
	at.Visible = current.Sets
	if got := ValueFactsAt(at, F("password")); got != (ValueFacts{}) {
		t.Fatal("unknown overwrite retained old proof")
	}
	at.Visible = current.Sets[:2]
	after, _ := json.Marshal(current.Sets)
	if string(before) != string(after) {
		t.Fatal("borrowed visible assignments mutated")
	}
	barrier := &Opaque{Lang: SPL, Reason: NoEquivalent, What: "fillnull", Text: "fillnull value=x password"}
	p.Stages = []Stage{stringPresenceSeed(Str(""), true), barrier}
	at = PresenceContext{Pipeline: p, Before: 2, Unfaithful: map[Stage]bool{barrier: true}}
	if got := ValueFactsAt(at, F("password")); got != (ValueFacts{}) {
		t.Fatal("proof crossed an unfaithful source step")
	}
	p.Stages = append(p.Stages, stringPresenceSeed(Str(""), true))
	at.Before = 3
	if got := ValueFactsAt(at, F("password")); got != (ValueFacts{NonNull: true, String: true}) {
		t.Fatal("fresh assignment did not reestablish facts")
	}
	p.Stages = append(p.Stages, &Project{Mode: Drop, Cols: []Col{{Name: "password"}}})
	at.Before = 4
	if got := ValueFactsAt(at, F("password")); got != (ValueFacts{}) {
		t.Fatal("dropped field retained proof")
	}
}

func TestStringPresenceNineCollapseDispositions(t *testing.T) {
	p := &Pipeline{Source: &Source{Kind: SourceNamed}}
	at := PresenceContext{Pipeline: p, Before: 0}
	match := func() Expr { return stringPresenceMatch("^x.*[a-z]") }
	negative := func() Expr { return &Not{X: match(), Strict: true} }
	empty := func() Expr { return stringPresenceMatch("^$") }
	yes := &Lit{Kind: Bool, Text: "true"}
	cases := []struct {
		name string
		e    Expr
		want StringCollapse
	}{
		{"positive-requires-character", match(), StringCollapseInvariant},
		{"negative-requires-character", negative(), StringCollapseAmbiguous},
		{"positive-empty-accepting", empty(), StringCollapseAmbiguous},
		{"negative-empty-accepting", &Not{X: empty(), Strict: true}, StringCollapseInvariant},
		{"whole-contradiction", &And{Items: []Expr{match(), negative()}}, StringCollapseInvariant},
		{"whole-excluded-middle", &Or{Items: []Expr{match(), negative()}}, StringCollapseAmbiguous},
		{"whole-masked-true", &Or{Items: []Expr{negative(), yes}}, StringCollapseInvariant},
		{"if-equal-results", &Call{Fn: FnIf, Args: []Expr{negative(), Str("Same"), Str("Same")}}, StringCollapseInvariant},
		{"case-equal-results", &Call{Fn: FnCase, Args: []Expr{negative(), Str("Same"), match(), Str("Same"), Str("Same")}}, StringCollapseInvariant},
	}
	for _, tc := range cases {
		if got := StringCollapseAt(at, tc.e); got != tc.want {
			t.Errorf("%s: %v want %v", tc.name, got, tc.want)
		}
	}
	unsupported := stringPresenceMatch("^(?=x)")
	if got := StringCollapseAt(at, unsupported); got != StringCollapseUnknown {
		t.Fatal("lookahead entered ordinary profile")
	}
}

func TestStringPresenceOwnedLoweringAndPipelineIsolation(t *testing.T) {
	seed := stringPresenceSeed(Str(""), true)
	p := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{seed}}
	at := PresenceContext{Pipeline: p, Before: 1}
	m := stringPresenceMatch("^x.*[a-z]")
	m.Glob = []GlobTok{{Lit: "owned-unused-storage"}}
	n := &Not{Span: Span{1, 99}, X: m, Strict: true}
	before, _ := json.Marshal(n)
	out := LowerStringPresence(at, n).(*Not)
	if out.Strict || out == n || out.X == n.X || out.Span != n.Span {
		t.Fatal("proved strictness/metadata/ownership wrong")
	}
	got := out.X.(*Match)
	if got.Flavor != SPL || got.CI || got.Full || got.Span != m.Span || got.Pattern.Pos() != m.Pattern.Pos() {
		t.Fatal("regex metadata changed")
	}
	got.Glob[0].Lit = "changed"
	got.Pattern.(*Lit).Text = "changed"
	after, _ := json.Marshal(n)
	if string(before) != string(after) {
		t.Fatal("lowering aliases input storage")
	}
	childNot := &Not{X: stringPresenceMatch("^x.*[a-z]"), Strict: true}
	child := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{&Filter{Cond: childNot}}}
	root := &Query{Lang: SPL, Root: &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{seed, &Filter{Cond: &InQuery{X: F("password"), Sub: child}}}}}
	original, _ := json.Marshal(root)
	lowered := NormalizeStringPresence(root)
	nested := lowered.Root.Stages[1].(*Filter).Cond.(*InQuery).Sub.Stages[0].(*Filter).Cond.(*Not)
	if !nested.Strict {
		t.Fatal("parent proof leaked into child pipeline")
	}
	child.Stages = append([]Stage{stringPresenceSeed(Str(""), true)}, child.Stages...)
	lowered = NormalizeStringPresence(root)
	nested = lowered.Root.Stages[1].(*Filter).Cond.(*InQuery).Sub.Stages[1].(*Filter).Cond.(*Not)
	if nested.Strict {
		t.Fatal("child own assignment ignored")
	}
	// Restore only the test's deliberate mutation before checking the source.
	child.Stages = child.Stages[1:]
	final, _ := json.Marshal(root)
	if string(original) != string(final) {
		t.Fatal("normalization mutated source")
	}
}

func TestStringPresenceMapOwnsNestedGlobStorage(t *testing.T) {
	glob := &Match{Kind: Glob, X: F("inner"), Glob: []GlobTok{{Lit: "g"}}}
	child := &Pipeline{Source: &Source{Kind: SourceNamed}, Stages: []Stage{&Filter{Cond: glob}}}
	m := stringPresenceMatch("^x.*[a-z]")
	m.Glob = []GlobTok{{Lit: "outer"}}
	m.X = &Scalar{Sub: child}
	before, _ := json.Marshal(m)
	one := Map(m, func(e Expr) Expr { return e }).(*Match)
	two := Map(m, func(e Expr) Expr { return e }).(*Match)
	one.Glob[0].Lit = "changed"
	one.X.(*Scalar).Sub.Stages[0].(*Filter).Cond.(*Match).Glob[0].Lit = "changed-child"
	after, _ := json.Marshal(m)
	if string(before) != string(after) || !reflect.DeepEqual(two.Glob, m.Glob) || two.X.(*Scalar).Sub.Stages[0].(*Filter).Cond.(*Match).Glob[0].Lit != "g" {
		t.Fatal("owned Map input/sibling storage overlap")
	}
}
