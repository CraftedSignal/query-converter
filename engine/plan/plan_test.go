package plan

import "testing"

// Ways this package can fail, each pinned below with an expectation worked
// out by hand from the definitions in plan.go:
//
//  1. Truth: negating a test that is unknown on a missing field must not
//     become true on that missing field.
//  2. Simplify: a presence test may be folded only into a test that reads
//     that field and nothing else.
//  3. NNF: strictness survives De Morgan; not(not! X) is "missing or X".
//  4. InlineLets: scalar, literal list, tabular source and function call are
//     replaced; a shadowed name stays; an unused binding is reported.
//  5. Coverage: a byte no node owns is an error unless it is white space or a
//     step separator.
//  6. Commutes: a filter moves across a step only when the step is row by row
//     and defines nothing the filter reads.
//  7. Groups: stages that share a span are one source step.

func eq(field string, value string) Expr { return &Cmp{Op: Eq, L: F(field), R: Str(value)} }
func num(field, op, n string) Expr {
	return &Cmp{Op: CmpOp(op), L: F(field), R: &Lit{Kind: Int, Text: n}}
}

func TestTruth(t *testing.T) {
	cases := []struct {
		name string
		got  Expr
		want string
	}{
		{"kql x != a keeps missing", TNot(Known(eq("x", "a"))).T, `(not (eq $x "a"))`},
		{"eql x != a drops missing", TNot(Strict(eq("x", "a"))).T, `(not! (eq $x "a"))`},
		{"double negation of a strict test is the test", TNot(TNot(Strict(eq("x", "a")))).T, `(eq $x "a")`},
		{"not (a and b), strict", TNot(TAnd(Strict(eq("x", "a")), Strict(num("n", "lt", "5")))).T, `(or (not! (eq $x "a")) (not! (lt $n 5)))`},
		{"not (a or b), known", TNot(TOr(Known(eq("x", "a")), Known(eq("y", "b")))).T, `(and (not (eq $x "a")) (not (eq $y "b")))`},
		{"spl search x!=1 then NOT", NotOf(Known(&Not{X: num("x", "eq", "1"), Strict: true}).T), `(not (not! (eq $x 1)))`},
	}
	for _, c := range cases {
		if got := DumpExpr(c.got); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.name, got, c.want)
		}
	}
}

func TestSimplifyAndNNF(t *testing.T) {
	present := func(f string) Expr { return &Not{X: &IsNull{X: F(f)}} }
	cases := []struct {
		name string
		got  Expr
		want string
	}{
		{"presence folds into a positive test", Simplify(AndOf(present("x"), eq("x", "a"))), `(eq $x "a")`},
		{"presence folds into a negated test as strict", Simplify(AndOf(present("x"), NotOf(eq("x", "a")))), `(not! (eq $x "a"))`},
		{"presence of another field is kept", Simplify(AndOf(present("y"), NotOf(eq("x", "a")))), `(and (not (isnull $y)) (not (eq $x "a")))`},
		{"a test on two fields needs both present", Simplify(AndOf(present("x"), NotOf(&Cmp{Op: Eq, L: F("x"), R: F("y")}))), `(and (not (isnull $x)) (not (eq $x $y)))`},
		{"a call operand is not folded", Simplify(AndOf(present("x"), NotOf(&Cmp{Op: Eq, L: &Call{Fn: FnLower, Args: []Expr{F("x")}}, R: Str("a")}))), `(and (not (isnull $x)) (not (eq lower($x) "a")))`},
		{"repeated items are dropped", Simplify(AndOf(eq("x", "a"), eq("x", "a"), eq("y", "b"))), `(and (eq $x "a") (eq $y "b"))`},
		{"nnf: not over and", NNF(&Not{X: AndOf(eq("x", "a"), eq("y", "b"))}), `(or (not (eq $x "a")) (not (eq $y "b")))`},
		{"nnf: not over not! is missing or the test", NNF(&Not{X: &Not{X: eq("x", "a"), Strict: true}}), `(or (isnull $x) (eq $x "a"))`},
		{"nnf: strict not over or keeps presence", NNF(&Not{Strict: true, X: OrOf(eq("x", "a"), eq("y", "b"))}), `(and (not (isnull $x)) (not (isnull $y)) (not (eq $x "a")) (not (eq $y "b")))`},
		{"nnf then simplify gives strict tests", Simplify(NNF(&Not{Strict: true, X: OrOf(eq("x", "a"), eq("y", "b"))})), `(and (not! (eq $x "a")) (not! (eq $y "b")))`},

		{"missing or a strict negation is the plain negation", Simplify(OrOf(&IsNull{X: F("x")}, &Not{Strict: true, X: eq("x", "a")})), `(not (eq $x "a"))`},

		{"a plain negation already holds on a missing field", Simplify(OrOf(&IsNull{X: F("x")}, NotOf(eq("x", "a")))), `(not (eq $x "a"))`},

		{"missing of another field is kept", Simplify(OrOf(&IsNull{X: F("y")}, &Not{Strict: true, X: eq("x", "a")})), `(or (isnull $y) (not! (eq $x "a")))`},

		{"a strict test on two fields needs both missing tests", Simplify(OrOf(&IsNull{X: F("x")}, &Not{Strict: true, X: &Cmp{Op: Eq, L: F("x"), R: F("y")}})), `(or (isnull $x) (not! (eq $x $y)))`},

		{"both missing tests fold a test on two fields", Simplify(OrOf(&IsNull{X: F("x")}, &IsNull{X: F("y")}, &Not{Strict: true, X: &Cmp{Op: Eq, L: F("x"), R: F("y")}})), `(not (eq $x $y))`},

		{"the other alternatives stay", Simplify(OrOf(&IsNull{X: F("x")}, &Not{Strict: true, X: eq("x", "a")}, eq("y", "b"))), `(or (not (eq $x "a")) (eq $y "b"))`},

		{"missing or a positive test stays", Simplify(OrOf(&IsNull{X: F("x")}, eq("x", "a"))), `(or (isnull $x) (eq $x "a"))`},

		{"an optional field folds like any field", Simplify(OrOf(&IsNull{X: &Field{Name: "x", Optional: true}}, &Not{Strict: true, X: eq("x", "a")})), `(not (eq $x "a"))`},

		{"missing or empty text is isempty", Simplify(OrOf(&IsNull{X: F("x")}, eq("x", ""))), `(isempty $x)`},

		{"present and not empty text is not isempty", Simplify(&Not{Strict: true, X: eq("x", "")}), `(not (isempty $x))`},

		{"presence and not empty text is not isempty", Simplify(AndOf(present("x"), NotOf(eq("x", "")))), `(not (isempty $x))`},

		{"a null test is never unknown", Simplify(&Not{Strict: true, X: &IsNull{X: F("x")}}), `(not (isnull $x))`},
		{"has text already means has a value", Simplify(AndOf(present("x"), &Not{X: &IsEmpty{X: F("x")}})), `(not (isempty $x))`},
		{"presence and a strict not-empty test is has text", Simplify(AndOf(present("x"), &Not{Strict: true, X: eq("x", "")})), `(not (isempty $x))`},
		{"has text beside a test of another field keeps both", Simplify(AndOf(present("y"), &Not{X: &IsEmpty{X: F("x")}})), `(and (not (isnull $y)) (not (isempty $x)))`},
		{"missing or empty already covers missing", Simplify(OrOf(&IsNull{X: F("x")}, &IsEmpty{X: F("x")})), `(isempty $x)`},
		{"missing or the empty test of another field keeps both", Simplify(OrOf(&IsNull{X: F("y")}, &IsEmpty{X: F("x")})), `(or (isnull $y) (isempty $x))`},

		{"simplify pushes a negation down", Simplify(&Not{X: AndOf(eq("x", "a"), eq("y", "b"))}), `(or (not (eq $x "a")) (not (eq $y "b")))`},

		{"regroup gathers an or of negations", Regroup(OrOf(NotOf(eq("x", "a")), NotOf(eq("y", "b")))), `(not (and (eq $x "a") (eq $y "b")))`},

		{"regroup leaves a strict negation alone", Regroup(OrOf(NotOf(eq("x", "a")), &Not{Strict: true, X: eq("y", "b")})), `(or (not (eq $x "a")) (not! (eq $y "b")))`},

		{"regroup works inside an and", Regroup(AndOf(eq("z", "c"), OrOf(NotOf(eq("x", "a")), NotOf(eq("y", "b"))))), `(and (eq $z "c") (not (and (eq $x "a") (eq $y "b"))))`},
	}
	for _, c := range cases {
		if got := DumpExpr(c.got); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.name, got, c.want)
		}
	}
}

// Present: a field has a value in every row once a filter requires it, until
// a later step changes the field or the rows in a way a filter cannot see.
func TestPresent(t *testing.T) {
	filter := func(cond Expr) Stage { return &Filter{Cond: cond} }
	hasValue := func(f string) Expr { return &Not{X: &IsNull{X: F(f)}} }
	cases := []struct {
		name   string
		stages []Stage
		field  string
		want   bool
	}{
		{"no step before", nil, "x", false},
		{"an explicit has-a-value test", []Stage{filter(hasValue("x"))}, "x", true},
		{"has text", []Stage{filter(&Not{X: &IsEmpty{X: F("x")}})}, "x", true},
		{"a positive test needs its field", []Stage{filter(eq("x", "a"))}, "x", true},
		{"a positive test of another field", []Stage{filter(eq("y", "a"))}, "x", false},
		{"a plain negation holds on a missing field", []Stage{filter(NotOf(eq("x", "a")))}, "x", false},
		{"a strict negation needs its field", []Stage{filter(&Not{Strict: true, X: eq("x", "a")})}, "x", true},
		{"one item of an and is enough", []Stage{filter(AndOf(eq("y", "b"), hasValue("x")))}, "x", true},
		{"every alternative of an or must need it", []Stage{filter(OrOf(eq("x", "a"), eq("x", "b")))}, "x", true},
		{"one alternative without it", []Stage{filter(OrOf(eq("x", "a"), eq("y", "b")))}, "x", false},
		{"a missing test does not help", []Stage{filter(&IsNull{X: F("x")})}, "x", false},
		{"sort and limit keep it", []Stage{filter(eq("x", "a")), &Sort{}, &Limit{N: "5"}}, "x", true},
		{"another field assigned in between", []Stage{filter(eq("x", "a")), &Extend{Sets: []Assign{{Name: "y", Value: Str("1")}}}}, "x", true},
		{"the field assigned in between", []Stage{filter(eq("x", "a")), &Extend{Sets: []Assign{{Name: "x", Value: F("z")}}}}, "x", false},
		{"an aggregate in between", []Stage{filter(eq("x", "a")), &Aggregate{Keys: []Key{{Name: "x"}}}}, "x", false},
		{"an earlier filter after an aggregate does not count", []Stage{filter(eq("x", "a")), &Aggregate{}, filter(eq("y", "b"))}, "x", false},
		{"kept by a keep list", []Stage{filter(eq("x", "a")), &Project{Mode: Keep, Cols: []Col{{Name: "x"}}}}, "x", true},
		{"renamed in between", []Stage{filter(eq("x", "a")), &Project{Mode: Rename, Cols: []Col{{Name: "x", From: F("w")}}}}, "x", false},
	}
	for _, c := range cases {
		if got := Present(c.stages, len(c.stages), c.field); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestInlineLets(t *testing.T) {
	array := &Call{Fn: FnArray, Args: []Expr{Str("a"), Str("b")}}
	table := &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{&Filter{Cond: num("n", "gt", "1")}}}
	q := &Query{
		Lang: KQL,
		Lets: []*Let{
			{Name: "Limit", Value: &Lit{Kind: Int, Text: "5"}},
			{Name: "Names", Value: array},
			{Name: "Bad", Table: table},
			{Name: "Twice", Params: []Param{{Name: "v", Type: "long"}}, Value: &Arith{Op: "*", L: F("v"), R: &Lit{Kind: Int, Text: "2"}}},
			{Name: "Shadow", Value: &Lit{Kind: Int, Text: "1"}},
			{Name: "Spare", Value: &Lit{Kind: Int, Text: "9"}},
		},
		Root: &Pipeline{
			Source: &Source{Kind: SourceLet, Names: []string{"Bad"}},
			Stages: []Stage{
				&Filter{Cond: AndOf(
					num("count", "gt", "0"),
					&Cmp{Op: Gt, L: F("count"), R: F("Limit")},
					&In{X: F("user"), Items: []Expr{F("Names")}},
					&In{X: F("host"), Items: []Expr{F("Bad")}},
					&Cmp{Op: Eq, L: F("x"), R: &Call{Native: "Twice", Lang: KQL, Args: []Expr{F("y")}}},
				)},
				&Extend{Sets: []Assign{{Name: "Shadow", Value: F("z")}}},
				&Filter{Cond: num("Shadow", "eq", "1")},
			},
		},
	}
	got := InlineLets(q)
	want := `kql
let Shadow = 1
source named [T]
filter (gt $n 1)
filter (and (gt $count 0) (gt $count 5) (in $user ["a" "b"]) (inquery $host {source named [T] | filter (gt $n 1)}) (eq $x (* $y 2)))
extend Shadow=$z
filter (eq $Shadow 1)
`
	if dump := Dump(got.Query); dump != want {
		t.Errorf("inlined plan:\n got\n%s\n want\n%s", dump, want)
	}
	if len(got.Unused) != 1 || got.Unused[0].Name != "Spare" {
		t.Errorf("unused bindings: got %v, want [Spare]", got.Unused)
	}
	if !UsesLet(got.Query.Root.Stages[3], LetNames(got.Query)) {
		t.Errorf("the filter on the shadowed name must count as a use of the kept binding")
	}
	if UsesLet(got.Query.Root.Stages[0], LetNames(got.Query)) {
		t.Errorf("a step that uses no kept binding must not count as a use")
	}
}

func TestCoverage(t *testing.T) {
	text := "T | where a == 1 ; x"
	q := &Query{Lang: KQL, Text: text, Root: &Pipeline{
		Source: &Source{Span: Span{0, 1}, Kind: SourceNamed, Names: []string{"T"}},
		Stages: []Stage{&Filter{Span: Span{4, 16}, Cond: num("a", "eq", "1")}},
	}}
	if err := Coverage(q); err == nil {
		t.Errorf("the trailing x is owned by nothing: want an error")
	}
	q.Text = text[:len(text)-1]
	if err := Coverage(q); err != nil {
		t.Errorf("pipe, semicolon and spaces need no owner: %v", err)
	}
	q.Root.Stages = append(q.Root.Stages, &Limit{Span: Span{4, 99}, N: "1"})
	if err := Coverage(q); err == nil {
		t.Errorf("a span past the end of the text: want an error")
	}
}

func TestCommutesAndGroups(t *testing.T) {
	f := &Filter{Cond: eq("user", "a")}
	extendOther := &Extend{Sets: []Assign{{Name: "x", Value: F("y")}}}
	extendUser := &Extend{Sets: []Assign{{Name: "user", Value: F("y")}}}
	cases := []struct {
		name    string
		skipped []Stage
		want    bool
	}{
		{"extend of another field", []Stage{extendOther}, true},
		{"extend of the field it reads", []Stage{extendUser}, false},
		{"sort", []Stage{&Sort{Keys: []SortKey{{Value: F("t")}}}}, true},
		{"limit", []Stage{&Limit{N: "5"}}, false},
		{"aggregate", []Stage{&Aggregate{}}, false},
		{"opaque", []Stage{&Opaque{}}, false},
		{"keep list with the field", []Stage{&Project{Mode: Keep, Cols: []Col{{Name: "user"}, {Name: "host"}}}}, true},
		{"keep list without the field", []Stage{&Project{Mode: Keep, Cols: []Col{{Name: "host"}}}}, false},
		{"rename of the field", []Stage{&Project{Mode: Rename, Cols: []Col{{Name: "account", From: F("user")}}}}, false},
		{"drop of another field", []Stage{&Project{Mode: Drop, Cols: []Col{{Name: "host"}}}}, true},
		{"expand of another field", []Stage{&Expand{Field: "tags"}}, true},
		{"another filter", []Stage{&Filter{Cond: eq("host", "b")}}, true},
	}
	for _, c := range cases {
		if got := Commutes(f, c.skipped); got != c.want {
			t.Errorf("filter across %s: got %v, want %v", c.name, got, c.want)
		}
	}
	if Commutes(&Filter{Cond: &Match{Kind: Contains, X: &AnyField{}, Pattern: Str("x")}}, []Stage{extendOther}) {
		t.Errorf("a free-text test reads every field and must not move across an extend")
	}

	step := Span{10, 20}
	groups := Groups([]Stage{&Filter{Span: Span{0, 5}}, &Sort{Span: step}, &Limit{Span: step}, &Filter{}, &Filter{}})
	if len(groups) != 4 || len(groups[1]) != 2 {
		t.Errorf("groups: got %d groups (second has %d), want 4 with the sort and limit together", len(groups), len(groups[1]))
	}
}

func TestDump(t *testing.T) {
	q := &Query{
		Lang:   SPL,
		Draft:  true,
		Blocks: []*Opaque{{Lang: Sigma, Reason: Metadata, Text: "title: x", Carrier: true}},
		Root: &Pipeline{
			Source: &Source{Kind: SourceNamed, Names: []string{"main"}, Origin: &Opaque{Lang: SPL, Reason: DataSource, Text: "index=main"}},
			Stages: []Stage{
				&Filter{Cond: AndOf(
					&Match{Kind: Contains, X: F("cmd line"), Pattern: Str("mimi"), CI: true},
					&Match{Kind: Glob, X: F("user"), Glob: []GlobTok{{Lit: "adm"}, {Any: true}, {Lit: "?"}, {One: true}}, CI: true},
					&Match{Kind: Regex, X: F("p"), Pattern: Str("^a"), Full: true},
					&Match{Kind: Term, X: &AnyField{}, Pattern: Str("fail")},
					&Not{X: &IsEmpty{X: F("u")}},
				)},
				&Aggregate{Keys: []Key{{Name: "host"}, {Name: "t", Value: &Call{Fn: FnBin, Args: []Expr{F("_time"), &Lit{Kind: Duration, Text: "5m"}}}}},
					Aggs: []Agg{{Name: "count", Fn: AggCount}, {Name: "dc(user)", Fn: AggDCount, Args: []Expr{F("user")}}, {Name: "n", Fn: AggCount, Cond: num("a", "gt", "1")}}},
				&Top{N: "5", Keys: []SortKey{{Value: F("count"), Desc: true}}},
				&Opaque{Lang: SPL, Reason: NotMapped, What: "transaction", Text: "transaction host"},
			},
		},
	}
	want := `spl
draft
block metadata sigma carrier "title: x"
source named [main] origin source spl "index=main"
filter (and (contains~ $` + "`cmd line`" + ` "mimi") (glob~ $user "adm*\\??") (fullregex $p "^a") (term $* "fail") (not (isempty $u)))
aggregate by [host, t=bin($_time span(5m))] [count=count(), ` + "`dc(user)`" + `=dcount($user), n=count() if (gt $a 1)]
top 5 [$count desc]
opaque not-mapped spl transaction "transaction host"
`
	if got := Dump(q); got != want {
		t.Errorf("dump:\n got\n%s\n want\n%s", got, want)
	}
}
