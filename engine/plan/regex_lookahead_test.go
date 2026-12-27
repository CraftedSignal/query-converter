package plan

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func lookaheadFixture(pattern string) *Match {
	return &Match{Span: Span{7, 91}, Kind: Regex, X: &Field{Span: Span{11, 19}, Name: "password"}, Pattern: &Lit{Span: Span{20, 89}, Kind: String, Text: pattern}, Flavor: SPL}
}

func TestRegexLookaheadLowerPatterns(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{`^(?=x.*[a-z])`, []string{`^x.*[a-z]`}},
		{`\A(?=x.*[a-z])`, []string{`\Ax.*[a-z]`}},
		{`^(?=.*[a-z])(?=.*[A-Z])`, []string{`^.*[a-z]`, `^.*[A-Z]`}},
		{`^(?=xab)`, []string{`^xab`}},
		{`^(?=[a-z])`, []string{`^[a-z]`}},
		{`^(?=x[()])`, []string{`^x[()]`}},
		{`^(?=.*[()|])`, []string{`^.*[()|]`}},
		{`^(?=.*[&~|()])`, []string{`^.*[&~|()]`}},
		{`^(?=.*[0-9])`, []string{`^.*[0-9]`}},
		{`^(?=[!-~])`, []string{`^[!-~]`}},
		{`^(?=[a^])`, []string{`^[a^]`}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			m := lookaheadFixture(tc.source)
			before, _ := json.Marshal(m)
			got, ok := LowerRegexLookaheads(m)
			if !ok {
				t.Fatal("proved body refused")
			}
			items := []Expr{got}
			if a, yes := got.(*And); yes {
				items = a.Items
				if a.Span != m.Span {
					t.Fatal("AND span lost")
				}
			}
			var patterns []string
			for _, item := range items {
				child, yes := item.(*Match)
				if !yes {
					t.Fatalf("non-match child %T", item)
				}
				lit := child.Pattern.(*Lit)
				patterns = append(patterns, lit.Text)
				if child == m || child.X == m.X || child.Pattern == m.Pattern || child.Span != m.Span || lit.Span != m.Pattern.Pos() || child.Flavor != SPL || child.CI || child.Full {
					t.Fatalf("metadata/ownership changed: %+v", child)
				}
			}
			if !reflect.DeepEqual(patterns, tc.want) {
				t.Fatalf("body bytes changed: got %q want %q", patterns, tc.want)
			}
			after, _ := json.Marshal(m)
			if string(before) != string(after) {
				t.Fatal("input changed")
			}
			wanted := make([]Expr, len(tc.want))
			for i, p := range tc.want {
				wanted[i] = &Match{Kind: Regex, X: F("password"), Pattern: Str(p), Flavor: KQL}
			}
			if Canon(one(keep(m)), Loose{}) != Canon(one(keep(AndOf(wanted...))), Loose{}) {
				t.Fatal("shared canonical lowering disagrees with authored conjunction")
			}
		})
	}
}

func TestRegexLookaheadLowerRefusals(t *testing.T) {
	for _, p := range []string{`^`, `(?=a)(?=b)`, `^(?=)`, `^(?!a)`, `^(?<=x)a`, `^(?=(a))\1`, `(?m)^(?=.*[a-z])`, `(?s)^(?=.*[a-z])`, `^(?=.*[a-z])tail`, `^(?=.*[a-z])|foo`, `^(?=.*[a-z])(`, `^(?=.*[a-z])(?=a{2,})`, `^(?=.{10,})`, `^(?=.*[\W])`, `^(?=.*[é])`, `^(?=.*[^a])`, `^(?=.*[a&&b])`, `^(?=.*[a--b])`, `^(?=.*[a~~b])`, `^(?=.*[a[b]])`, `^(?=.*[[:alpha:]])`, `^(?=.*[])])`, `^(?=.*[\]])`, `^(?=.*[])`, `^(?=.*[z-a])`, `^(?=.*[-a])`, `^(?=.*[a-])`, `^(?=..*[a-z])`, `^(?=x.*[a-z]suffix)`} {
		m := lookaheadFixture(p)
		before, _ := json.Marshal(m)
		got, ok := LowerRegexLookaheads(m)
		if ok || got != nil {
			t.Errorf("unsupported %q lowered to %s", p, DumpExpr(got))
		}
		after, _ := json.Marshal(m)
		if string(before) != string(after) {
			t.Fatal("refusal mutated input")
		}
	}
	for _, mutate := range []func(*Match){func(m *Match) { m.Kind = Contains }, func(m *Match) { m.Flavor = KQL }, func(m *Match) { m.CI = true }, func(m *Match) { m.Full = true }, func(m *Match) { m.Pattern = F("pattern") }, func(m *Match) { m.Pattern = &Lit{Kind: Int, Text: "1"} }, func(m *Match) { m.X = nil }, func(m *Match) { m.X = &Call{Fn: FnRand} }, func(m *Match) { m.X = &Call{Native: "external"} }, func(m *Match) { m.X = &OpaqueExpr{} }, func(m *Match) { m.X = &AnyField{} }, func(m *Match) { m.X = &Star{} }, func(m *Match) { m.X = &Scalar{Sub: &Pipeline{}} }} {
		m := lookaheadFixture(`^(?=xab)`)
		mutate(m)
		if got, ok := LowerRegexLookaheads(m); ok || got != nil {
			t.Errorf("invalid subject/profile admitted: %+v", m)
		}
	}
	if got, ok := LowerRegexLookaheads(nil); ok || got != nil {
		t.Fatal("nil admitted")
	}
}

func TestRegexLookaheadExpansionAndOwnership(t *testing.T) {
	for _, n := range []int{32, 33} {
		m := lookaheadFixture("^" + strings.Repeat(`(?=.*[a-z])`, n))
		got, ok := LowerRegexLookaheads(m)
		if ok != (n == 32) {
			t.Fatalf("%d assertion boundary changed", n)
		}
		if n == 32 && len(got.(*And).Items) != 32 {
			t.Fatal("counted after deduplication")
		}
	}
	m := lookaheadFixture(`^(?=.*[a-z])(?=.*[A-Z])`)
	m.X = &Call{Fn: FnToString, Args: []Expr{&Match{Kind: Glob, X: F("password"), Glob: []GlobTok{{Lit: "x"}}}}}
	before, _ := json.Marshal(m)
	got, ok := LowerRegexLookaheads(m)
	if !ok {
		t.Fatal("derived subject refused")
	}
	a := got.(*And)
	first, second := a.Items[0].(*Match), a.Items[1].(*Match)
	first.Pattern.(*Lit).Text = "changed"
	first.Span.Start++
	inner := first.X.(*Call).Args[0].(*Match)
	inner.Glob[0].Lit = "changed"
	inner.X.(*Field).Name = "changed"
	if second.Pattern.(*Lit).Text != `^.*[A-Z]` || second.X.(*Call).Args[0].(*Match).Glob[0].Lit != "x" || second.X.(*Call).Args[0].(*Match).X.(*Field).Name != "password" {
		t.Fatal("siblings alias")
	}
	after, _ := json.Marshal(m)
	if string(before) != string(after) {
		t.Fatal("lowering output aliases input")
	}
	// An owned predicate map preserves surrounding source truth metadata.
	outer := &Not{Span: Span{1, 99}, Strict: true, X: lookaheadFixture(`^(?=.*[a-z])(?=.*[A-Z])`)}
	mapped := Map(outer, func(e Expr) Expr {
		if match, yes := e.(*Match); yes {
			if out, ok := LowerRegexLookaheads(match); ok {
				return out
			}
		}
		return e
	}).(*Not)
	if !mapped.Strict || mapped.Span != outer.Span || mapped.X == outer.X {
		t.Fatal("outer truth tree changed")
	}
}

func TestRegexLookaheadIndependentUnicodeRows(t *testing.T) {
	m := lookaheadFixture(`^(?=x.*[a-z])`)
	out, ok := LowerRegexLookaheads(m)
	if !ok {
		t.Fatal("counterexample refused")
	}
	pattern := out.(*Match).Pattern.(*Lit).Text
	re := regexp.MustCompile(pattern)
	for _, tc := range []struct {
		s    string
		want bool
	}{{"ab", false}, {"xab", true}, {"xab\ntrailing", true}, {"xAB", false}, {"\nxab", false}, {"x\nab", false}, {"", false}, {"xéa", true}, {"x😀a", true}, {"x\u0301a", true}, {"x\u200ca", true}, {"x١", false}, {"x\ra", true}, {"x\r\na", false}, {"x\u0085a", true}, {"x\u2028a", true}, {"x\u2029a", true}} {
		if got := re.MatchString(tc.s); got != tc.want {
			t.Errorf("input %q: %t want %t", tc.s, got, tc.want)
		}
	}
}
