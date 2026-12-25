package plan

import (
	"slices"
	"testing"
)

// Ways this package can fail, each pinned below with an expectation worked
// out by hand from the definitions in plan.go:
//
//  1. Truth: negating a test that is unknown on a missing field must not
//     become true on that missing field.
//  2. Simplify: a presence test may be folded only into a test that reads
//     that field and nothing else.
//  3. NNF: strictness survives De Morgan; not(not! X) is "missing or X".
//  4. InlineLets: scalar, literal list, tabular source and function call are
//     replaced; a shadowed name stays; an unused binding is reported. A
//     table named as a column is the table where only a table can stand (a
//     source), is referred to where either can (the list of in and has_any,
//     an argument of an unknown function or of a source) and is the column
//     where only a column can (a comparison, what stands before has_any).
//     A sub-query in the value of a binding reads the bindings before it.
//     The one list of all values of a column is in and has_any over the
//     rows of that column; a list per key, of a size, with a condition,
//     beside every row or of a computed value is not, nor is has_all. A
//     binding whose value went only into an unused binding is unused too: its
//     text is in no output, so a writer has to carry it. A chain the query
//     does use is replaced through, and none of it is reported.
//  5. Coverage: a byte no node owns is an error unless it is white space or a
//     step separator.
//  6. Commutes: a filter moves across a step only when the step is row by row
//     and defines nothing the filter reads. Reading a member of a column
//     (user.name) reads the column (user): a test of the member moves before
//     the step that makes, renames, drops or expands the column, and tests a
//     field that is not there yet. Or a name that only starts like the column
//     (username, user_name) is taken for a member of it.
//  7. Groups: stages that share a span are one source step.
//  8. Finish, event time: the language's name for the time of the event must
//     become EventTime where it is read and TimeName where it is named, at
//     every depth (join side, union branch, union source, sub-query in a
//     test, binding). Another name is left alone.
//     A language without a field for the time of the event has to spell it
//     with the source's own name (Query.TimeField): it must be the name the
//     query uses, also when the name occurs only as a column, and it must
//     stay empty when the query never names the event time.
//     Two names for the time of the event (KQL TimeGenerated and Timestamp)
//     are one field only as long as they hold one value. A name that is
//     given a value of the other, a name that is given a value while the
//     other is still used afterwards, and the second of two names that one
//     step keeps side by side must be a field of its own from there on:
//     named the time, it would overwrite the time the query still reads, or
//     give two results of one step one name. The same holds for the steps
//     after a binding, a union or a join that brings such a field, and a
//     sub-query decides for itself. A name that is given the other name
//     itself, a bucket of itself, or any value while nothing else is used
//     afterwards stays the time, as does the one name of a language that has
//     only one.
//  9. Finish, grouping key: a step that computes one field and the
//     aggregation that groups by it become one aggregation, also for several
//     such steps in a row and inside a sub-query of a binding's value, and
//     finishing a finished plan changes nothing. Not when an
//     aggregate reads the field (it would see the old value), when another
//     key reads it, when the step sets more fields or depends on order, when
//     a step stands between them, or when the key already has a value.
// 10. Finish, missing keys: the keep-missing mark is cleared only when every
//     key is known to have a value.
// 11. Present: the time of the event has a value from the start and through
//     a time bucket, but not after a step that replaces it by something else.
//     Through an aggregation: a key has a value in every row of the result
//     when the aggregation leaves out the rows without it or when it had one
//     in every row before, a count always, the least, greatest, first, last or
//     any value of a value that every row had (with no condition on the rows:
//     every group has a row), and no other field is there any
//     more; an aggregation that keeps the rows (per row, running) changes no
//     other field. Through a join: the rows of an inner, left outer, left semi
//     or left anti join are rows of the left side with their own fields, the
//     other kinds bring rows of the right side that have none of them.
//     Through a union: the rows it adds count as much as the rows before it,
//     so a test on one side only says nothing, and the time of the event is
//     there only when every branch gives events: not rows written in the
//     query, groups, or a binding nobody followed.
// 12. TimeBound: only a test that limits the time of the event by a value
//     that is the same for every row is a time range. A comparison with a
//     field, an equality, a negation, an "or" with another test, a test of
//     another field, and a value from a sub-query or from text nobody read
//     are not: taking one of them out of a filter would change the rows.
// 13. Canon (canon_test.go): one query in two spellings gives two texts: the
//     order of the items of an and, two filters in a row, a list test as an
//     or of equals, a comparison written the other way round, a wildcard
//     pattern that says contains, top for sort and limit, assignments in one
//     step or two, a binding for its value, 60 minutes for one hour, and
//     each of them inside a join side, a union branch or a sub-query. Or a
//     data source, a comment or a display-only step counts as a difference.
//     Between languages: a bound relative to now with or without the bound
//     itself, a regular expression for the whole value or fixed at both ends
//     or one that is plain text, a test that another test already says, a
//     test on the lower-case value, a count by a condition or by a value that
//     is missing otherwise, a key filled or computed before the grouping or
//     in it, a column computed in the list or before it, a join that takes
//     one left row per key, a lookup table or the query that reads it, a
//     text that holds JSON parsed or not, capture groups by name or number,
//     the row with the greatest value (for a computed key, of all rows, or
//     some of its fields) as sorted rows and the first of them, rows looked
//     up in a query as a join that keeps the rows without a match, the first
//     group around a whole expression as the whole match, a whole number to
//     the base sixteen.
// 14. Canon: two queries give one text: another operator, another kind of
//     text test, letter case, rows without the field kept or dropped, a test
//     before or after counting, assignments that read each other, another
//     row limit, a step nobody translated that is gone. Between languages: a
//     fixed bound with or without the bound itself, the whole value or a
//     part of it, a dot that stops at a line break or not, a test of another
//     field beside it, a key filled with another text or one key of two, a
//     computed key that an aggregate reads, the group after an unnamed one,
//     a key computed another way or read by the value it is sorted by, a
//     group around a part or the first of two, the first row where any row
//     was not asked for, a join that drops rows a lookup keeps.
// 15. Canon, loose: leaving out a declared difference hides another one.
// 16. Canon gives two answers for one plan.
// 17. Canon changes the plan it is asked about.
// 18. Rows written in the query (SourceRows): another cell, a row more or
//     less, another column name or another order of the rows' cells is the
//     same query to Canon; a copy made by MapPipeline shares its rows with
//     the plan it was made from, so a change to one changes the other.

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

		// One alternative that holds without the field makes the strictness of
		// another moot: there is one form for it, the plain one. Without the
		// field: (not! lt) is false and (not eq) true, as (not lt) or (not eq).
		{"a strict negation beside a plain negation of the same field is plain", Simplify(OrOf(&Not{Strict: true, X: &Cmp{Op: Lt, L: F("x"), R: &Lit{Kind: Int, Text: "5"}}}, NotOf(eq("x", "a")))), `(or (not (lt $x 5)) (not (eq $x "a")))`},
		// The pair is Kusto's spelling of a negation that holds for empty text
		// (isempty(x) or not(test)): it reads back as it was written.
		{"a strict negation beside the emptiness test of its field stays strict", Simplify(OrOf(&Not{Strict: true, X: eq("x", "a")}, &IsEmpty{X: F("x")})), `(or (not! (eq $x "a")) (isempty $x))`},
		// y missing and x = "a": the strict test is false and so is the other.
		{"a strict negation of two fields beside a plain negation of one stays strict", Simplify(OrOf(&Not{Strict: true, X: &Cmp{Op: Eq, L: F("x"), R: F("y")}}, NotOf(eq("x", "a")))), `(or (not! (eq $x $y)) (not (eq $x "a")))`},
		{"a strict negation of two fields beside plain negations of both is plain", Simplify(OrOf(&Not{Strict: true, X: &Cmp{Op: Eq, L: F("x"), R: F("y")}}, NotOf(eq("x", "a")), NotOf(eq("y", "b")))), `(or (not (eq $x $y)) (not (eq $x "a")) (not (eq $y "b")))`},
		{"a strict negation beside a plain negation of another field stays strict", Simplify(OrOf(&Not{Strict: true, X: eq("x", "a")}, NotOf(eq("y", "b")))), `(or (not! (eq $x "a")) (not (eq $y "b")))`},
		// x missing: both are false.
		{"a strict negation beside a positive test of its field stays strict", Simplify(OrOf(&Not{Strict: true, X: eq("x", "a")}, eq("x", "b"))), `(or (not! (eq $x "a")) (eq $x "b"))`},
		{"two strict negations of one field stay strict", Simplify(OrOf(&Not{Strict: true, X: eq("x", "a")}, &Not{Strict: true, X: eq("x", "b")})), `(or (not! (eq $x "a")) (not! (eq $x "b")))`},
		{"a strict negation with a call operand is not made plain", Simplify(OrOf(&Not{Strict: true, X: &Cmp{Op: Eq, L: &Call{Fn: FnLower, Args: []Expr{F("x")}}, R: Str("a")}}, NotOf(eq("x", "b")))), `(or (not! (eq lower($x) "a")) (not (eq $x "b")))`},

		// The strict negation of a test holds only where the plain one holds.
		{"the strict and the plain negation of one test, both: the strict one", Simplify(AndOf(&Not{Strict: true, X: eq("x", "a")}, NotOf(eq("x", "a")))), `(not! (eq $x "a"))`},
		{"the strict or the plain negation of one test: the plain one", Simplify(OrOf(&Not{Strict: true, X: eq("x", "a")}, NotOf(eq("x", "a")))), `(not (eq $x "a"))`},
		{"the strict and the plain negation of two tests stay", Simplify(AndOf(&Not{Strict: true, X: eq("x", "a")}, NotOf(eq("x", "b")))), `(and (not! (eq $x "a")) (not (eq $x "b")))`},
		// No text spells the presence out here, so nothing has to read back.
		{"a plain negation beside a positive test of its field stays plain", Simplify(AndOf(&Cmp{Op: Lt, L: F("x"), R: &Lit{Kind: Int, Text: "5"}}, NotOf(eq("x", "b")))), `(and (lt $x 5) (not (eq $x "b")))`},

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
		// A step that changes nothing by its definition (NoEffect: Kusto's
		// serialize, an empty tuning macro) changes no column and adds no
		// row. A step kept as text for another reason may do either.
		{"a step that changes nothing in between",
			[]Stage{filter(eq("x", "a")), &Opaque{Lang: KQL, Text: "serialize", Reason: NoEffect, What: "serialize"}}, "x", true},
		{"a step that changes nothing, and no test before it",
			[]Stage{&Opaque{Lang: KQL, Text: "serialize", Reason: NoEffect, What: "serialize"}}, "x", false},
		{"a step kept as text in between",
			[]Stage{filter(eq("x", "a")), &Opaque{Lang: KQL, Text: "evaluate f()", Reason: NotMapped, What: "evaluate"}}, "x", false},
		{"another field assigned in between", []Stage{filter(eq("x", "a")), &Extend{Sets: []Assign{{Name: "y", Value: Str("1")}}}}, "x", true},
		{"the field assigned in between", []Stage{filter(eq("x", "a")), &Extend{Sets: []Assign{{Name: "x", Value: F("z")}}}}, "x", false},
		{"a key of an aggregate that leaves out the rows without it", []Stage{&Aggregate{Keys: []Key{{Name: "x"}}}}, "x", true},
		{"a key of an aggregate that keeps the rows without it", []Stage{&Aggregate{Keys: []Key{{Name: "x"}}, KeepMissing: true}}, "x", false},
		{"a key that had a value before an aggregate that keeps the rows without it",
			[]Stage{filter(eq("x", "a")), &Aggregate{Keys: []Key{{Name: "x"}}, KeepMissing: true}}, "x", true},
		{"a field that is no key of the aggregate in between", []Stage{filter(eq("x", "a")), &Aggregate{Keys: []Key{{Name: "y"}}}}, "x", false},
		{"a key computed from the event time, the rows without it kept",
			[]Stage{&Aggregate{Keys: []Key{{Name: "h", Value: hour(&EventTime{})}}, KeepMissing: true}}, "h", true},
		{"a key computed from a field without a value, the rows without it kept",
			[]Stage{&Aggregate{Keys: []Key{{Name: "h", Value: hour(F("z"))}}, KeepMissing: true}}, "h", false},
		{"a count", []Stage{&Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}}, "n", true},
		{"a sum", []Stage{&Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggSum, Args: []Expr{F("b")}}}}}, "n", false},
		{"the greatest of the event time", []Stage{&Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggMax, Args: []Expr{&EventTime{}}}}}}, "n", true},
		{"the least of a field that every row has",
			[]Stage{filter(hasValue("b")), &Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggMin, Args: []Expr{F("b")}}}}}, "n", true},
		{"any value of a field that every row has, the rows without a key kept",
			[]Stage{filter(hasValue("b")), &Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggAny, Args: []Expr{F("b")}}}, KeepMissing: true}}, "n", true},
		{"the greatest of a field that may be missing", []Stage{&Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggMax, Args: []Expr{F("b")}}}}}, "n", false},
		{"the greatest of the event time over the rows that pass a test",
			[]Stage{&Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggMax, Args: []Expr{&EventTime{}}, Cond: eq("x", "a")}}}}, "n", false},
		{"an aggregate that keeps the rows changes no other field",
			[]Stage{filter(eq("x", "a")), &Aggregate{Scope: PerRow, Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}}, "x", true},
		{"the event time as a key of an aggregate that keeps the rows without it",
			[]Stage{&Aggregate{Keys: []Key{{Name: TimeName}}, KeepMissing: true}}, TimeName, true},
		{"after an inner join", []Stage{filter(eq("x", "a")), &Join{Kind: JoinInner}}, "x", true},
		{"after a left outer join", []Stage{filter(eq("x", "a")), &Join{Kind: JoinLeftOuter}}, "x", true},
		{"after a left anti join", []Stage{filter(eq("x", "a")), &Join{Kind: JoinLeftAnti}}, "x", true},
		{"after a right outer join", []Stage{filter(eq("x", "a")), &Join{Kind: JoinRightOuter}}, "x", false},
		{"after a full outer join", []Stage{filter(eq("x", "a")), &Join{Kind: JoinFullOuter}}, "x", false},
		{"the event time after a left outer join", []Stage{&Join{Kind: JoinLeftOuter}}, TimeName, true},
		{"the event time after a right semi join", []Stage{&Join{Kind: JoinRightSemi}}, TimeName, false},
		{"after a union with rows that passed no such test",
			[]Stage{filter(eq("x", "a")), &Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceNone}}}}}, "x", false},
		{"after a union with rows that passed such a test too",
			[]Stage{filter(eq("x", "a")), &Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceNone}, Stages: []Stage{filter(eq("x", "b"))}}}}}, "x", true},
		{"after a union, the test only on the rows it adds",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceNone}, Stages: []Stage{filter(eq("x", "b"))}}}}}, "x", false},
		{"the event time after a union with other events",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{filter(eq("x", "b"))}}}}}, TimeName, true},
		{"the event time after a union with rows written in the query",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceRows, Names: []string{"x"}}}}}}, TimeName, false},
		{"the event time after a union with groups of events",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceNone}, Stages: []Stage{&Aggregate{Keys: []Key{{Name: "x"}}}}}}}}, TimeName, false},
		{"the event time after a union with a union of events as its source",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceUnion, Sub: []*Pipeline{{Source: &Source{Kind: SourceNone}}, {Source: &Source{Kind: SourceNone}}}}}}}}, TimeName, true},
		{"the event time after a union with a binding as its source",
			[]Stage{&Union{Branches: []*Pipeline{{Source: &Source{Kind: SourceLet, Names: []string{"b"}}}}}}, TimeName, false},
		{"an earlier filter after an aggregate does not count", []Stage{filter(eq("x", "a")), &Aggregate{}, filter(eq("y", "b"))}, "x", false},
		{"kept by a keep list", []Stage{filter(eq("x", "a")), &Project{Mode: Keep, Cols: []Col{{Name: "x"}}}}, "x", true},
		{"renamed in between", []Stage{filter(eq("x", "a")), &Project{Mode: Rename, Cols: []Col{{Name: "x", From: F("w")}}}}, "x", false},
		{"the event time has a value from the start", nil, TimeName, true},
		{"the event time after filters and a sort", []Stage{filter(eq("y", "b")), &Sort{}}, TimeName, true},
		{"the event time put into buckets", []Stage{&Extend{Sets: []Assign{{Name: TimeName, Value: hour(&EventTime{})}}}}, TimeName, true},
		{"the event time replaced by a field", []Stage{&Extend{Sets: []Assign{{Name: TimeName, Value: F("z")}}}}, TimeName, false},
		{"the event time after an aggregate", []Stage{&Aggregate{Keys: []Key{{Name: "x"}}}}, TimeName, false},
		{"another field set to a time bucket", []Stage{&Extend{Sets: []Assign{{Name: "h", Value: hour(&EventTime{})}}}}, "h", true},
		{"a field set to a bucket of a field without a value", []Stage{&Extend{Sets: []Assign{{Name: "h", Value: hour(F("z"))}}}}, "h", false},
		{"a field set to a bucket of a field with a value", []Stage{filter(eq("z", "a")), &Extend{Sets: []Assign{{Name: "h", Value: hour(F("z"))}}}}, "h", true},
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
	members := []struct {
		name, reads string
		skipped     Stage
		want        bool
	}{
		{"a member across an extend of its column", "user.name", extendUser, false},
		{"a member of a member across an extend of its column", "user.id.domain", extendUser, false},
		{"a member across an expand of its column", "user.name", &Expand{Field: "user"}, false},
		{"a member across a rename of its column", "user.name", &Project{Mode: Rename, Cols: []Col{{Name: "account", From: F("user")}}}, false},
		{"a member across a drop of its column", "user.name", &Project{Mode: Drop, Cols: []Col{{Name: "user"}}}, false},
		{"a member across an extend of another column", "user.name", extendOther, true},
		{"a name that starts like the column, without the dot", "username", extendUser, true},
		{"a name that starts like the column, with another sign", "user_name", extendUser, true},
		{"a member of a column whose name starts like the one set", "users.name", extendUser, true},
	}
	for _, c := range members {
		if got := Commutes(&Filter{Cond: eq(c.reads, "a")}, []Stage{c.skipped}); got != c.want {
			t.Errorf("filter of %s: %s: got %v, want %v", c.reads, c.name, got, c.want)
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

func hour(of Expr) Expr {
	return &Call{Fn: FnBin, Args: []Expr{of, &Lit{Kind: Duration, Text: "1h"}}}
}

func TestFinish(t *testing.T) {
	at := func(start, end int) Span { return Span{Start: start, End: end} }
	plain := func() *Pipeline { return &Pipeline{Source: &Source{}} }
	with := func(stages ...Stage) *Pipeline { return &Pipeline{Source: &Source{}, Stages: stages} }
	count := []Agg{{Name: "n", Fn: AggCount}}
	cases := []struct {
		name string
		q    *Query
		want string
	}{
		{"read, assigned, kept, renamed and sorted", &Query{Root: with(
			&Filter{Cond: num("_time", "gt", "5")},
			&Extend{Sets: []Assign{{Name: "_time", Value: hour(F("_time"))}, {Name: "x", Value: F("_time")}}},
			&Project{Mode: Keep, Cols: []Col{{Name: "_time"}, {Name: "user"}, {Name: "day", From: hour(F("_time"))}}},
			&Project{Mode: Rename, Cols: []Col{{Name: "when", From: F("_time")}}},
			&Sort{Keys: []SortKey{{Value: F("_time")}}},
		)}, "source none\nfilter (gt $@time 5)\nextend @time=bin($@time span(1h)), x=$@time\nproject keep [@time, user, day=bin($@time span(1h))]\nproject rename [when=$@time]\nsort [$@time asc]\n"},
		{"keys, outputs, join keys, extraction and expansion", &Query{Root: with(
			&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "_time", Right: "_time"}}, Right: with(&Filter{Cond: num("_time", "gt", "5")})},
			&Extract{From: F("_time"), Regex: "(.*)", Names: []string{"_time"}},
			&Expand{Field: "_time"},
			&Aggregate{KeepMissing: true, Keys: []Key{{Name: "_time"}, {Name: "user"}}, Aggs: []Agg{{Name: "_time", Fn: AggMax, Args: []Expr{F("_time")}}}},
		)}, "source none\njoin inner on [@time=@time] {source none | filter (gt $@time 5)}\nextract $@time \"(.*)\" [@time]\nexpand @time\naggregate keep-missing by [@time, user] [@time=max($@time)]\n"},
		{"at every depth", &Query{
			Lets: []*Let{{Name: "T", Table: with(&Sort{Keys: []SortKey{{Value: F("_time")}}})}, {Name: "Since", Value: F("_time")}},
			Root: &Pipeline{
				Source: &Source{Kind: SourceUnion, Sub: []*Pipeline{with(&Expand{Field: "_time"}), plain()}},
				Stages: []Stage{
					&Union{Branches: []*Pipeline{with(&Expand{Field: "_time"})}},
					&Filter{Cond: &InQuery{X: F("_time"), Sub: with(&Project{Mode: Keep, Cols: []Col{{Name: "_time"}}})}},
				},
			},
		}, "let T = {source none | sort [$@time asc]}\nlet Since = $@time\nsource union {source none | expand @time} {source none}\nunion {source none | expand @time}\nfilter (inquery $@time {source none | project keep [@time]})\n"},
		{"another name is left alone", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "time", Value: F("_time2")}}},
			&Sort{Keys: []SortKey{{Value: F("Timestamp")}}},
		)}, "source none\nextend time=$_time2\nsort [$Timestamp asc]\n"},
		{"a time bucket and the count per bucket are one aggregation", &Query{Root: with(
			&Extend{Span: at(10, 30), Sets: []Assign{{Name: "_time", Value: hour(F("_time"))}}},
			&Aggregate{Span: at(33, 50), Keys: []Key{{Name: "_time"}}, Aggs: count},
		)}, "source none\naggregate by [@time=bin($@time span(1h))] [n=count()]\n"},
		{"a computed field as the key, among other keys", &Query{Root: with(
			&Filter{Cond: eq("user", "a")},
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{KeepMissing: true, Keys: []Key{{Name: "user"}, {Name: "day"}}, Aggs: count},
		)}, "source none\nfilter (eq $user \"a\")\naggregate by [user, day=bin($@time span(1h))] [n=count()]\n"},
		{"not when an aggregate reads the field", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "day"}}, Aggs: []Agg{{Name: "last", Fn: AggMax, Args: []Expr{F("day")}}}},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [day] [last=max($day)]\n"},
		{"not when an aggregate reads the replaced event time", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "_time", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "_time"}}, Aggs: []Agg{{Name: "last", Fn: AggMax, Args: []Expr{F("_time")}}}},
		)}, "source none\nextend @time=bin($@time span(1h))\naggregate by [@time] [last=max($@time)]\n"},
		{"not when a counting condition reads the field", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "day"}}, Aggs: []Agg{{Name: "n", Fn: AggCount, Cond: eq("day", "a")}}},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [day] [n=count() if (eq $day \"a\")]\n"},
		{"not when another key reads the field", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "day"}, {Name: "low", Value: &Call{Fn: FnLower, Args: []Expr{F("day")}}}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [day, low=lower($day)] [n=count()]\n"},
		{"not when the step sets two fields", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}, {Name: "x", Value: Str("1")}}},
			&Aggregate{Keys: []Key{{Name: "day"}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h)), x=\"1\"\naggregate by [day] [n=count()]\n"},
		{"not when a step stands between them", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Limit{N: "5"},
			&Aggregate{Keys: []Key{{Name: "day"}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\nlimit 5\naggregate by [day] [n=count()]\n"},
		{"not when the aggregation does not group by it", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "user"}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [user] [n=count()]\n"},
		{"not when the key already has a value", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Keys: []Key{{Name: "day", Value: F("other")}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [day=$other] [n=count()]\n"},
		{"not for rows that keep their own values", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Aggregate{Scope: PerRow, Keys: []Key{{Name: "day"}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate per-row by [day] [n=count()]\n"},
		{"two computed keys in a row", &Query{Root: with(
			&Extend{Span: at(10, 20), Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Extend{Span: at(23, 33), Sets: []Assign{{Name: "low", Value: &Call{Fn: FnLower, Args: []Expr{F("user")}}}}},
			&Aggregate{Span: at(36, 50), Keys: []Key{{Name: "day"}, {Name: "low"}}, Aggs: count},
		)}, "source none\naggregate by [day=bin($@time span(1h)), low=lower($user)] [n=count()]\n"},
		{"the second computed key reads the first", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
			&Extend{Sets: []Assign{{Name: "low", Value: &Call{Fn: FnLower, Args: []Expr{F("day")}}}}},
			&Aggregate{Keys: []Key{{Name: "day"}, {Name: "low"}}, Aggs: count},
		)}, "source none\nextend day=bin($@time span(1h))\naggregate by [day, low=lower($day)] [n=count()]\n"},
		{"inside a sub-query of a binding's value", &Query{
			Lets: []*Let{{Name: "N", Value: &Scalar{Sub: with(
				&Extend{Sets: []Assign{{Name: "day", Value: hour(F("_time"))}}},
				&Aggregate{KeepMissing: true, Keys: []Key{{Name: "day"}}, Aggs: count},
			)}}},
			Root: with(),
		}, "let N = (scalar {source none | aggregate by [day=bin($@time span(1h))] [n=count()]})\nsource none\n"},
		{"keep-missing stays when a key may be missing", &Query{Root: with(
			&Aggregate{KeepMissing: true, Keys: []Key{{Name: "user"}, {Name: TimeName, Value: hour(&EventTime{})}}, Aggs: count},
		)}, "source none\naggregate keep-missing by [user, @time=bin($@time span(1h))] [n=count()]\n"},
		{"keep-missing goes when every key has a value", &Query{Root: with(
			&Filter{Cond: eq("user", "a")},
			&Aggregate{KeepMissing: true, Keys: []Key{{Name: "user"}, {Name: TimeName, Value: hour(&EventTime{})}}, Aggs: count},
		)}, "source none\nfilter (eq $user \"a\")\naggregate by [user, @time=bin($@time span(1h))] [n=count()]\n"},
		{"keep-missing goes without keys", &Query{Root: with(
			&Aggregate{KeepMissing: true, Aggs: count},
		)}, "source none\naggregate by [] [n=count()]\n"},
		{"one assignment has no order", &Query{Root: with(
			&Extend{Sequential: true, Sets: []Assign{{Name: "x", Value: Str("1")}}},
			&Extend{Sequential: true, Sets: []Assign{{Name: "x", Value: Str("1")}, {Name: "y", Value: F("x")}}},
		)}, "source none\nextend x=\"1\"\nextend sequential x=\"1\", y=$x\n"},
	}
	for _, c := range cases {
		c.q.Lang = SPL
		got := Dump(Finish(c.q, "_time"))
		if got != "spl\n"+c.want {
			t.Errorf("%s:\n got\n%s want\n%s", c.name, got, "spl\n"+c.want)
		}
		// A plan that is written and read again is finished again: the second
		// time must change nothing.
		if again := Dump(Finish(c.q, "_time")); again != got {
			t.Errorf("%s: finishing twice changes the plan:\n first\n%s second\n%s", c.name, got, again)
		}
	}
	// The step that became a key gives its text to the aggregation.
	q := Finish(&Query{Lang: SPL, Root: with(
		&Extend{Span: at(10, 30), Sets: []Assign{{Name: "_time", Value: hour(F("_time"))}}},
		&Aggregate{Span: at(33, 50), Keys: []Key{{Name: "_time"}}, Aggs: count},
	)}, "_time")
	if got := q.Root.Stages[0].Pos(); got != at(10, 50) {
		t.Errorf("the joined aggregation covers %v, want [10, 50)", got)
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
	// A sub-query test says how the value is matched when it is not equality.
	sub := &Pipeline{Source: &Source{}}
	for expr, want := range map[Expr]string{
		&InQuery{X: F("x"), Sub: sub}:                       "(inquery $x {source none})",
		&InQuery{X: F("x"), Sub: sub, CI: true}:             "(inquery~ $x {source none})",
		&InQuery{X: F("x"), Sub: sub, CI: true, Kind: Term}: "(inquery-term~ $x {source none})",
		&InQuery{X: F("x"), Sub: sub, Kind: Contains}:       "(inquery-contains $x {source none})",
	} {
		if got := DumpExpr(expr); got != want {
			t.Errorf("dump: got %s, want %s", got, want)
		}
	}
}

func TestFinishTwoTimeNames(t *testing.T) {
	with := func(stages ...Stage) *Pipeline { return &Pipeline{Source: &Source{}, Stages: stages} }
	set := func(name string, value Expr) *Extend { return &Extend{Sets: []Assign{{Name: name, Value: value}}} }
	keep := func(names ...string) *Project {
		cols := make([]Col, len(names))
		for i, name := range names {
			cols[i] = Col{Name: name}
		}
		return &Project{Mode: Keep, Cols: cols}
	}
	by := func(field string) *Sort { return &Sort{Keys: []SortKey{{Value: F(field)}}} }
	after := func(field string) *Filter { return &Filter{Cond: num(field, "gt", "5")} }
	count := []Agg{{Name: "n", Fn: AggCount}}
	latest := with(&Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "Timestamp", Fn: AggMax, Args: []Expr{F("TimeGenerated")}}}})
	const bucket = "bin($@time span(1h))"
	cases := []struct {
		name string
		q    *Query
		want string
	}{
		{"both read: one field", &Query{Root: with(after("Timestamp"), by("TimeGenerated"))},
			"source none\nfilter (gt $@time 5)\nsort [$@time asc]\n"},
		{"given a value of the other: a field of its own", &Query{Root: with(
			set("Timestamp", hour(F("TimeGenerated"))), keep("Timestamp", "user"), by("Timestamp"),
		)}, "source none\nextend Timestamp=" + bucket + "\nproject keep [Timestamp, user]\nsort [$Timestamp asc]\n"},
		{"given the other name itself: still one field", &Query{Root: with(
			set("Timestamp", F("TimeGenerated")), keep("Timestamp", "user"),
		)}, "source none\nextend @time=$@time\nproject keep [@time, user]\n"},
		{"both kept side by side: the second is a field of its own", &Query{Root: with(
			keep("Timestamp", "TimeGenerated", "user"), by("Timestamp"),
		)}, "source none\nproject keep [Timestamp=$@time, @time, user]\nsort [$Timestamp asc]\n"},
		{"given another value while the other is used afterwards", &Query{Root: with(
			set("Timestamp", F("FirstSeen")), after("TimeGenerated"), keep("Timestamp"),
		)}, "source none\nextend Timestamp=$FirstSeen\nfilter (gt $@time 5)\nproject keep [Timestamp]\n"},
		{"given another value with nothing else afterwards: the time", &Query{Root: with(
			after("TimeGenerated"), set("Timestamp", F("FirstSeen")), keep("Timestamp"),
		)}, "source none\nfilter (gt $@time 5)\nextend @time=$FirstSeen\nproject keep [@time]\n"},
		{"its own bucket: the time", &Query{Root: with(
			after("Timestamp"), &Aggregate{Keys: []Key{{Name: "TimeGenerated", Value: hour(F("TimeGenerated"))}}, Aggs: count},
		)}, "source none\nfilter (gt $@time 5)\naggregate by [@time=" + bucket + "] [n=count()]\n"},
		{"its own bucket while the other is used afterwards", &Query{Root: with(
			set("TimeGenerated", hour(F("TimeGenerated"))), keep("Timestamp", "TimeGenerated"),
		)}, "source none\nextend TimeGenerated=" + bucket + "\nproject keep [@time, TimeGenerated]\n"},
		{"two results of one aggregation", &Query{Root: with(
			&Aggregate{Keys: []Key{{Name: "user"}}, Aggs: []Agg{
				{Name: "Timestamp", Fn: AggMax, Args: []Expr{F("Timestamp")}},
				{Name: "TimeGenerated", Fn: AggAny, Args: []Expr{F("TimeGenerated")}},
			}},
			by("Timestamp"),
		)}, "source none\naggregate by [user] [Timestamp=max($@time), @time=any($@time)]\nsort [$Timestamp asc]\n"},
		{"two keys of one aggregation", &Query{Root: with(
			&Aggregate{Keys: []Key{{Name: "Timestamp"}, {Name: "TimeGenerated"}}, Aggs: count},
		)}, "source none\naggregate by [Timestamp=$@time, @time] [n=count()]\n"},
		{"what a binding gives", &Query{
			Lets: []*Let{{Name: "T", Table: with(set("Timestamp", hour(F("TimeGenerated"))))}},
			Root: &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"T"}}, Stages: []Stage{by("Timestamp"), after("TimeGenerated")}},
		}, "let T = {source none | extend Timestamp=" + bucket + "}\nsource let T\nsort [$Timestamp asc]\nfilter (gt $@time 5)\n"},
		{"what a branch of the source gives", &Query{Root: &Pipeline{
			Source: &Source{Kind: SourceUnion, Sub: []*Pipeline{with(set("Timestamp", hour(F("TimeGenerated")))), with()}},
			Stages: []Stage{by("Timestamp")},
		}}, "source union {source none | extend Timestamp=" + bucket + "} {source none}\nsort [$Timestamp asc]\n"},
		{"what a branch of a union gives", &Query{Root: with(
			&Union{Branches: []*Pipeline{with(set("Timestamp", hour(F("TimeGenerated"))))}}, by("Timestamp"),
		)}, "source none\nunion {source none | extend Timestamp=" + bucket + "}\nsort [$Timestamp asc]\n"},
		{"what the other side of a join brings", &Query{Root: with(
			&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: latest}, by("Timestamp"),
		)}, "source none\njoin inner on [k=k] {source none | aggregate by [k] [Timestamp=max($@time)]}\nsort [$Timestamp asc]\n"},
		{"not what the other side brings when this side used the name", &Query{Root: with(
			after("Timestamp"), &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: latest}, by("Timestamp"),
		)}, "source none\nfilter (gt $@time 5)\njoin inner on [k=k] {source none | aggregate by [k] [Timestamp=max($@time)]}\nsort [$@time asc]\n"},
		{"the keys of a join, each on its side", &Query{Root: with(
			&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "Timestamp", Right: "Timestamp"}}, Right: with(set("Timestamp", hour(F("TimeGenerated"))))},
		)}, "source none\njoin inner on [@time=Timestamp] {source none | extend Timestamp=" + bucket + "}\n"},
		{"a sub-query decides for itself", &Query{Root: with(
			&Filter{Cond: &InQuery{X: F("user"), Sub: with(set("Timestamp", hour(F("TimeGenerated"))), keep("Timestamp"))}}, by("Timestamp"),
		)}, "source none\nfilter (inquery $user {source none | extend Timestamp=" + bucket + " | project keep [Timestamp]})\nsort [$@time asc]\n"},
		{"a sub-query of a step that has a field of its own", &Query{Root: with(
			set("Timestamp", hour(F("TimeGenerated"))), &Filter{Cond: &InQuery{X: F("Timestamp"), Sub: with(keep("Timestamp"))}},
		)}, "source none\nextend Timestamp=" + bucket + "\nfilter (inquery $Timestamp {source none | project keep [@time]})\n"},
		{"one assignment after the other in one step", &Query{Root: with(
			&Extend{Sequential: true, Sets: []Assign{{Name: "Timestamp", Value: hour(F("TimeGenerated"))}, {Name: "later", Value: F("Timestamp")}}},
		)}, "source none\nextend sequential Timestamp=" + bucket + ", later=$Timestamp\n"},
		{"all assignments of one step at once", &Query{Root: with(
			&Extend{Sets: []Assign{{Name: "Timestamp", Value: hour(F("TimeGenerated"))}, {Name: "later", Value: F("Timestamp")}}},
		)}, "source none\nextend Timestamp=" + bucket + ", later=$@time\n"},
	}
	for _, c := range cases {
		c.q.Lang = KQL
		got := Dump(Finish(c.q, "TimeGenerated", "Timestamp"))
		if got != "kql\n"+c.want {
			t.Errorf("%s:\n got\n%s want\n%s", c.name, got, "kql\n"+c.want)
		}
		// Finishing a finished plan must change nothing here either.
		if again := Dump(Finish(c.q, "TimeGenerated", "Timestamp")); again != got {
			t.Errorf("%s: finishing twice changes the plan:\n first\n%s second\n%s", c.name, got, again)
		}
	}
}

func TestFinishTimeField(t *testing.T) {
	with := func(stages ...Stage) *Pipeline { return &Pipeline{Source: &Source{}, Stages: stages} }
	cases := []struct {
		name  string
		q     *Query
		names []string
		want  string
	}{
		{"read in a filter", &Query{Root: with(&Filter{Cond: num("Timestamp", "gt", "5")})}, []string{"TimeGenerated", "Timestamp"}, "Timestamp"},
		{"only named as a column", &Query{Root: with(&Project{Mode: Keep, Cols: []Col{{Name: "user"}, {Name: "TimeGenerated"}}})}, []string{"TimeGenerated", "Timestamp"}, "TimeGenerated"},
		{"only named as a key", &Query{Root: with(&Aggregate{Keys: []Key{{Name: "_time"}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}})}, []string{"_time"}, "_time"},
		{"only inside a binding", &Query{Lets: []*Let{{Name: "T", Table: with(&Sort{Keys: []SortKey{{Value: F("_time")}}})}}, Root: with()}, []string{"_time"}, "_time"},
		{"only inside a sub-query", &Query{Root: with(&Filter{Cond: &InQuery{X: F("user"), Sub: with(&Filter{Cond: num("_time", "gt", "5")})}})}, []string{"_time"}, "_time"},
		{"the first of two names", &Query{Root: with(&Filter{Cond: num("Timestamp", "gt", "5")}, &Sort{Keys: []SortKey{{Value: F("TimeGenerated")}}})}, []string{"TimeGenerated", "Timestamp"}, "Timestamp"},
		{"not a name that holds a value of its own", &Query{Root: with(&Extend{Sets: []Assign{{Name: "Timestamp", Value: hour(F("TimeGenerated"))}}}, &Sort{Keys: []SortKey{{Value: F("Timestamp")}}})}, []string{"TimeGenerated", "Timestamp"}, "TimeGenerated"},
		{"never named", &Query{Root: with(&Filter{Cond: eq("user", "a")})}, []string{"_time"}, ""},
		{"a construct that reads the time without a name", &Query{Root: with(&Filter{Cond: &Cmp{Op: Gt, L: &EventTime{}, R: &Lit{Kind: Int, Text: "5"}}})}, []string{"_time"}, ""},
		{"a language without a name", &Query{Root: with(&Filter{Cond: num("timestamp", "gt", "5")})}, nil, ""},
	}
	for _, c := range cases {
		if got := Finish(c.q, c.names...).TimeField; got != c.want {
			t.Errorf("%s: TimeField = %q, want %q", c.name, got, c.want)
		}
	}
}

// A list of terms bound by let is a test for each term; one text bound as a
// dynamic value is a list of one. A value that is no text stays the call.
func TestInlineLetsListOfTerms(t *testing.T) {
	has := func(fn, list string) Expr { return &Call{Fn: fn, Args: []Expr{F("x"), F(list)}} }
	q := &Query{
		Lang: KQL,
		Lets: []*Let{
			{Name: "Names", Value: &Call{Fn: FnArray, Args: []Expr{Str("a"), Str("b")}}},
			{Name: "One", Value: Str("a")},
			{Name: "Count", Value: &Lit{Kind: Int, Text: "5"}},
		},
		Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{
			&Filter{Cond: has(FnHasAny, "Names")},
			&Filter{Cond: has(FnHasAll, "Names")},
			&Filter{Cond: has(FnHasAny, "One")},
			&Filter{Cond: has(FnHasAll, "One")},
			&Filter{Cond: has(FnHasAny, "Count")},
			&Filter{Cond: has(FnHasAny, "column")},
		}},
	}
	want := `kql
source named [T]
filter (or (term~ $x "a") (term~ $x "b"))
filter (and (term~ $x "a") (term~ $x "b"))
filter (term~ $x "a")
filter (term~ $x "a")
filter has_any($x 5)
filter has_any($x $column)
`
	if dump := Dump(InlineLets(q).Query); dump != want {
		t.Errorf("inlined plan:\n got\n%s\n want\n%s", dump, want)
	}
}

// A name bound twice: what comes after reads the second binding. The first
// one is unused unless something between the two read it.
// A binding that is a table. The expectations are worked out by hand from
// what Kusto says of the names:
//
//   - A source is a table: where a source names a binding, it is that
//     binding, also where a step makes a column of the same name (a column
//     is no source).
//   - A table is no value of a row: a field of that name in a comparison is
//     the column. In the list of an in, of has_any and of has_all and as the
//     argument of a function the plan does not know, a table can stand as
//     well as a column ("Each expression can be a scalar value or a tabular
//     expression that produces a set of values", in operator and has_any
//     operator; what stands before has_any is "The column by which to
//     filter"): the binding
//     stays, with the step that reads it.
//   - toscalar "Returns a scalar constant value of the evaluated
//     expression", and make_set and make_list give the values of a column
//     as one list. in over that list ("Nested arrays are flattened into a
//     single list of values") is in over the rows of that column ("a
//     tabular expression that produces a set of values. If a tabular
//     expression has multiple columns, the first column is used"). Both
//     functions leave out the rows without a value ("Null values are
//     ignored and don't factor into the calculation"), and such a row
//     counts in the list of a table ("The !in operator behaves like a
//     logical AND of inequality comparisons", "Applying the inequality
//     operator to two null values yields bool(null)", and where drops the
//     "Records for which the predicate returns the null value"): the rows
//     are those that have a value in the column.
//   - The query makes a column where a step creates, replaces, renames or
//     removes one, or where the rows of a source are declared with one. A
//     step that only names a column makes none. A call is the function: no
//     column is called.
//   - A parameter of a function "can appear in the FunctionBody and is
//     bound to a particular value when the user defined function is
//     invoked", and of a name bound twice "the innermost let statement
//     applies": inside the body the name is what the call gives it,
//     whatever is bound outside under that name.
func TestInlineLetsTables(t *testing.T) {
	from := func(table string, stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{table}}, Stages: stages}
	}
	bound := func(name string) *Pipeline { return &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{name}}} }
	joined := func(name string) Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bound(name)}
	}
	// ips: every k of U with the list of its addresses, in a column L.
	ips := func() *Pipeline {
		return from("U", &Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "L", Fn: AggValues, Native: "make_set", Args: []Expr{F("ip")}}}})
	}
	const ipsText = `{source named [U] | aggregate by [k] [L=values($ip)]}`
	// all: one row with one value made of the k of every row of U that has
	// n above 1; change makes it another aggregation.
	all := func(fn string, change ...func(*Agg)) *Pipeline {
		agg := Agg{Name: "s", Fn: fn, Native: fn, Args: []Expr{F("k")}}
		for _, c := range change {
			c(&agg)
		}
		p := from("U", &Filter{Cond: num("n", "gt", "1")})
		p.Stages = append(p.Stages, &Aggregate{Aggs: []Agg{agg}})
		return p
	}
	unknown := func(args ...Expr) Expr { return &Call{Native: "f", Lang: KQL, Args: args} }
	// takes: a function that returns the table it is given.
	takes := func() *Let {
		return &Let{Name: "f", Params: []Param{{Name: "t", Type: "(k:string)"}}, Table: bound("t")}
	}
	called := func(arg string, stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"f"}, Args: []Expr{F(arg)}}, Stages: stages}
	}
	hasAny := func(fn string, list Expr) Stage {
		return &Filter{Cond: &Call{Fn: fn, Native: fn, Args: []Expr{F("x"), list}}}
	}
	// one: the k of every row of U. listed: a test of x against a list that
	// is that name alone, where a table and a column can both stand.
	one := func() *Pipeline { return from("U", &Project{Mode: Keep, Cols: []Col{{Name: "k"}}}) }
	const oneText = `{source named [U] | project keep [k]}`
	listed := func(name string) Stage { return &Filter{Cond: &In{X: F("x"), Items: []Expr{F(name)}}} }
	ten := &Lit{Kind: Int, Text: "10"}
	cases := []struct {
		name string
		lets []*Let
		root *Pipeline
		want string
	}{
		{"a binding named as a column it makes, read as a source and as that column",
			[]*Let{{Name: "L", Table: ips()}},
			from("T", joined("L"), &Filter{Cond: num("L", "gt", "2")}),
			"source named [T]\njoin inner on [k=k] " + ipsText + "\nfilter (gt $L 2)\n"},
		{"the same binding as the source of the query",
			[]*Let{{Name: "L", Table: ips()}},
			&Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"L"}}, Stages: []Stage{&Filter{Cond: num("L", "gt", "2")}}},
			"source named [U]\naggregate by [k] [L=values($ip)]\nfilter (gt $L 2)\n"},
		{"the same name in the list of an in: a table or a column",
			[]*Let{{Name: "L", Table: ips()}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("L")}}}),
			"let L = " + ipsText + "\nsource named [T]\nfilter (in $x [$L])\n"},
		{"the same name in the list of has_any",
			[]*Let{{Name: "L", Table: ips()}},
			from("T", &Filter{Cond: &Call{Fn: FnHasAny, Native: "has_any", Args: []Expr{F("x"), F("L")}}}),
			"let L = " + ipsText + "\nsource named [T]\nfilter has_any($x $L)\n"},
		{"the same name as a source and as the argument of a function that is not known",
			[]*Let{{Name: "L", Table: ips()}},
			from("T", joined("L"), &Filter{Cond: unknown(F("ip"), F("L"))}),
			"let L = " + ipsText + "\nsource named [T]\njoin inner on [k=k] " + ipsText + "\nfilter ?kql:f($ip $L)\n"},
		{"a binding of a value named as a column stays, as before",
			[]*Let{{Name: "L", Value: &Lit{Kind: Int, Text: "1"}}},
			from("T", &Extend{Sets: []Assign{{Name: "L", Value: F("z")}}}, &Filter{Cond: num("L", "gt", "2")}),
			"let L = 1\nsource named [T]\nextend L=$z\nfilter (gt $L 2)\n"},

		{"a table read inside the value of another binding",
			[]*Let{
				{Name: "B", Table: from("U", &Filter{Cond: num("n", "gt", "1")})},
				{Name: "Top", Value: &Scalar{Sub: &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"B"}}, Stages: []Stage{&Aggregate{Aggs: []Agg{{Name: "m", Fn: AggMax, Native: "max", Args: []Expr{F("n")}}}}}}}},
			},
			from("T", &Filter{Cond: &Cmp{Op: Gt, L: F("x"), R: F("Top")}}),
			"source named [T]\nfilter (gt $x (scalar {source named [U] | filter (gt $n 1) | aggregate by [] [m=max($n)]}))\n"},

		{"in over the list of the values of a column",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggValues)}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (inquery $x {source named [U] | filter (gt $n 1) | filter (not (isnull $k)) | project keep [k]})\n"},
		{"in over the list of every value of a column, letter case ignored",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggList)}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}, CI: true}}),
			"source named [T]\nfilter (inquery~ $x {source named [U] | filter (gt $n 1) | filter (not (isnull $k)) | project keep [k]})\n"},
		{"in over that list without a binding",
			nil,
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{&Scalar{Sub: all(AggValues)}}}}),
			"source named [T]\nfilter (inquery $x {source named [U] | filter (gt $n 1) | filter (not (isnull $k)) | project keep [k]})\n"},
		// The greatest value is one value, not a list of the column's.
		{"in over one value of a sub-query",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggMax)}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | filter (gt $n 1) | aggregate by [] [s=max($k)]})])\n"},
		// make_set(k, 2) keeps two values at most: not every row of k.
		{"in over a list of a limited size",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggValues, func(a *Agg) { a.Max = "2" })}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | filter (gt $n 1) | aggregate by [] [s=values($k) max 2]})])\n"},
		// make_set_if(k, a == 1) lists the k of some rows only.
		{"in over a list of the values of some rows",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggValues, func(a *Agg) { a.Cond = num("a", "eq", "1") })}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | filter (gt $n 1) | aggregate by [] [s=values($k) if (eq $a 1)]})])\n"},
		// A list for every key is a list of lists; the first row's list is
		// what toscalar takes.
		{"in over the list of one group",
			[]*Let{{Name: "S", Value: &Scalar{Sub: from("U", &Aggregate{Keys: []Key{{Name: "g"}}, Aggs: []Agg{{Name: "s", Fn: AggValues, Native: "make_set", Args: []Expr{F("k")}}}})}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | aggregate by [g] [s=values($k)]})])\n"},

		// f(U) as a source is a call of the binding: a column is no source.
		{"a function over a table, named as a column a step makes, called as the source",
			[]*Let{takes()},
			called("U", &Extend{Sets: []Assign{{Name: "f", Value: F("z")}}}),
			"let f(t:(k:string)) = {source let t}\nsource let f args [$U]\nextend f=$z\n"},
		// f(L): what a function takes as a table is the binding, also
		// where a step makes a column of that name.
		{"a binding named as a column it makes, given to a function that takes a table",
			[]*Let{{Name: "L", Table: ips()}, takes()},
			called("L"),
			"let L = " + ipsText + "\nlet f(t:(k:string)) = {source let t}\nsource let f args [$L]\n"},
		{"a table read inside the test of a function binding",
			[]*Let{
				{Name: "B", Table: from("U", &Filter{Cond: num("n", "gt", "1")})},
				{Name: "listed", Params: []Param{{Name: "v", Type: "string"}},
					Value: &InQuery{X: F("v"), Sub: &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"B"}}, Stages: []Stage{&Project{Mode: Keep, Cols: []Col{{Name: "k"}}}}}}},
			},
			from("T", &Filter{Cond: &Call{Native: "listed", Lang: KQL, Args: []Expr{F("src")}}}),
			"source named [T]\nfilter (inquery $src {source named [U] | filter (gt $n 1) | project keep [k]})\n"},

		// The list is put beside every row: the first column of the first
		// row, which toscalar takes, is a column of U.
		{"in over rows that each carry the list",
			[]*Let{{Name: "S", Value: &Scalar{Sub: from("U", &Aggregate{Scope: PerRow, Aggs: []Agg{{Name: "s", Fn: AggValues, Native: "values", Args: []Expr{F("k")}}}})}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | aggregate per-row by [] [s=values($k)]})])\n"},
		// make_set(tolower(k)) lists a computed value: its rows are not
		// those of a column.
		{"in over the list of a computed value",
			[]*Let{{Name: "S", Value: &Scalar{Sub: from("U", &Aggregate{Aggs: []Agg{{Name: "s", Fn: AggValues, Native: "make_set", Args: []Expr{&Call{Fn: FnLower, Native: "tolower", Args: []Expr{F("k")}}}}}})}}},
			from("T", &Filter{Cond: &In{X: F("x"), Items: []Expr{F("S")}}}),
			"source named [T]\nfilter (in $x [(scalar {source named [U] | aggregate by [] [s=values(lower($k))]})])\n"},

		// has_any takes the same list as in ("Each expression can be a
		// scalar value or a tabular expression that produces a set of
		// values"; its example with a dynamic array searches for every
		// item of it): the terms are the rows of the column.
		{"has_any over the list of the values of a column",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggValues)}}},
			from("T", hasAny(FnHasAny, F("S"))),
			"source named [T]\nfilter (inquery-term~ $x {source named [U] | filter (gt $n 1) | filter (not (isnull $k)) | project keep [k]})\n"},
		{"has_any over that list without a binding",
			nil,
			from("T", hasAny(FnHasAny, &Scalar{Sub: all(AggList)})),
			"source named [T]\nfilter (inquery-term~ $x {source named [U] | filter (gt $n 1) | filter (not (isnull $k)) | project keep [k]})\n"},

		// The greatest value is one term.
		{"has_any over one value of a sub-query",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggMax)}}},
			from("T", hasAny(FnHasAny, F("S"))),
			"source named [T]\nfilter has_any($x (scalar {source named [U] | filter (gt $n 1) | aggregate by [] [s=max($k)]}))\n"},
		// has_all asks for every item, a test over the rows of a
		// sub-query for one of them.
		{"has_all over the list of the values of a column",
			[]*Let{{Name: "S", Value: &Scalar{Sub: all(AggValues)}}},
			from("T", hasAny(FnHasAll, F("S"))),
			"source named [T]\nfilter has_all($x (scalar {source named [U] | filter (gt $n 1) | aggregate by [] [s=values($k)]}))\n"},

		// The name of a table in a list where the query makes no column of
		// that name: the table.
		{"a table in a list, no column of its name made",
			[]*Let{{Name: "A", Table: one()}},
			from("T", listed("A")),
			"source named [T]\nfilter (inquery $x " + oneText + ")\n"},
		// mv-expand A takes a column.
		{"a table in a list, behind a step that expands a column of that name",
			[]*Let{{Name: "A", Table: one()}},
			from("T", &Expand{Field: "A"}, listed("A")),
			"let A = " + oneText + "\nsource named [T]\nexpand A\nfilter (in $x [$A])\n"},
		// datatable(A:string, x:string)[...] and print A = ..., x = ...
		{"a table in a list, over rows that are declared with a column of that name",
			[]*Let{{Name: "A", Table: one()}},
			&Pipeline{Source: &Source{Kind: SourceRows, Names: []string{"A", "x"}, Rows: [][]Expr{{Str("1"), Str("2")}}}, Stages: []Stage{listed("A")}},
			"let A = " + oneText + "\nsource rows [A, x] [(\"1\" \"2\")]\nfilter (in $x [$A])\n"},
		// A step that only names a column makes none: a value bound under
		// that name is put in place as before.
		{"a value named as a column a step only names",
			[]*Let{{Name: "k", Value: &Lit{Kind: Int, Text: "5"}}},
			from("T", &Filter{Cond: &Cmp{Op: Gt, L: F("m"), R: F("k")}}, &Project{Mode: Keep, Cols: []Col{{Name: "k"}, {Name: "m"}}}),
			"source named [T]\nfilter (gt $m 5)\nproject keep [k, m]\n"},
		// x in (f(1)): no column is called, so the call is the function, and
		// while the call stays the function stays.
		{"a function named as a column a step makes, called inside a test",
			[]*Let{{Name: "f", Params: []Param{{Name: "n", Type: "long"}},
				Table: from("U", &Filter{Cond: &Cmp{Op: Gt, L: F("c"), R: F("n")}}, &Project{Mode: Keep, Cols: []Col{{Name: "k"}}})}},
			from("T", &Extend{Sets: []Assign{{Name: "f", Value: F("z")}}},
				&Filter{Cond: &In{X: F("x"), Items: []Expr{&Call{Native: "f", Lang: KQL, Args: []Expr{&Lit{Kind: Int, Text: "1"}}}}}}),
			"let f(n:long) = {source named [U] | filter (gt $c $n) | project keep [k]}\nsource named [T]\nextend f=$z\nfilter (in $x [?kql:f(1)])\n"},

		// let k = 5; let big = (k:long) { k > 10 }; T | where big(n) | where m > k
		{"a parameter named as a value bound before the function",
			[]*Let{
				{Name: "k", Value: &Lit{Kind: Int, Text: "5"}},
				{Name: "big", Params: []Param{{Name: "k", Type: "long"}}, Value: &Cmp{Op: Gt, L: F("k"), R: ten}},
			},
			from("T", &Filter{Cond: &Call{Native: "big", Lang: KQL, Args: []Expr{F("n")}}}, &Filter{Cond: &Cmp{Op: Gt, L: F("m"), R: F("k")}}),
			"source named [T]\nfilter (gt $n 10)\nfilter (gt $m 5)\n"},
		// let A = U | project k; let f = (A:dynamic) { V | where k in (A) };
		// f(dynamic(["z"])) | where x in (A)
		{"a parameter that takes a list, named as a table bound before the function",
			[]*Let{
				{Name: "A", Table: one()},
				{Name: "f", Params: []Param{{Name: "A", Type: "dynamic"}}, Table: from("V", &Filter{Cond: &In{X: F("k"), Items: []Expr{F("A")}}})},
			},
			&Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"f"}, Args: []Expr{&Call{Fn: FnArray, Args: []Expr{Str("z")}}}}, Stages: []Stage{listed("A")}},
			"source named [V]\nfilter (in $k [\"z\"])\nfilter (inquery $x " + oneText + ")\n"},
	}
	for _, c := range cases {
		got := InlineLets(&Query{Lang: KQL, Lets: c.lets, Root: c.root})
		if dump := Dump(got.Query); dump != "kql\n"+c.want {
			t.Errorf("%s:\n got\n%s\n want\nkql\n%s", c.name, dump, c.want)
		}
		if len(got.Unused) != 0 {
			t.Errorf("%s: unused bindings %v, want none", c.name, got.Unused)
		}
	}

	// Of the kept binding: the step that may read it counts as a use of
	// it, the join that has its steps in place does not.
	kept := InlineLets(&Query{Lang: KQL, Lets: []*Let{{Name: "L", Table: ips()}},
		Root: from("T", joined("L"), &Filter{Cond: unknown(F("ip"), F("L"))})}).Query
	if names := LetNames(kept); UsesLet(kept.Root.Stages[0], names) || !UsesLet(kept.Root.Stages[1], names) {
		t.Errorf("uses of the kept binding: join %v, test %v; want false, true",
			UsesLet(kept.Root.Stages[0], names), UsesLet(kept.Root.Stages[1], names))
	}

	// What stands before has_any is the column: no table stands there,
	// so nothing refers to the binding.
	before := InlineLets(&Query{Lang: KQL, Lets: []*Let{{Name: "L", Table: ips()}},
		Root: from("T", &Extend{Sets: []Assign{{Name: "L", Value: F("z")}}}, &Filter{Cond: &Call{Fn: FnHasAny, Native: "has_any", Args: []Expr{F("L"), F("other")}}})})
	if dump, want := Dump(before.Query), "kql\nsource named [T]\nextend L=$z\nfilter has_any($L $other)\n"; dump != want || len(before.Unused) != 1 {
		t.Errorf("a column before has_any:\n got (%d unused)\n%s\n want (1 unused)\n%s", len(before.Unused), dump, want)
	}

	// let end = f(); T | where t < end: the reader takes the result of a
	// function it does not know for a table. Nothing makes a column of that
	// name, so the read is of the binding, and the binding stays.
	guessed := &Let{Name: "end", Table: &Pipeline{Source: &Source{Kind: SourceOpaque, Origin: &Opaque{Lang: KQL, Text: "f()", Reason: External, What: "fn:f"}}}}
	read := InlineLets(&Query{Lang: KQL, Lets: []*Let{guessed}, Root: from("T", &Filter{Cond: &Cmp{Op: Lt, L: F("t"), R: F("end")}})})
	if names := LetNames(read.Query); !names["end"] || len(read.Unused) != 0 || !UsesLet(read.Query.Root.Stages[0], names) {
		t.Errorf("a binding read as a value where no step makes a column of its name: kept %v, unused %d, the test uses it %v; want true, 0, true",
			names["end"], len(read.Unused), UsesLet(read.Query.Root.Stages[0], names))
	}
}

func TestInlineLetsBoundAgain(t *testing.T) {
	number := func(text string) Expr { return &Lit{Kind: Int, Text: text} }
	above := func(field, name string) Expr { return &Cmp{Op: Gt, L: F(field), R: F(name)} }
	root := func(conds ...Expr) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{&Filter{Cond: AndOf(conds...)}}}
	}
	cases := []struct {
		name   string
		q      *Query
		want   string
		unused []int // places in q.Lets
	}{
		{"the first binding read by nothing", &Query{Lang: KQL, Lets: []*Let{
			{Name: "Limit", Value: number("5")},
			{Name: "Limit", Value: number("7")},
		}, Root: root(above("n", "Limit"))}, "kql\nsource named [T]\nfilter (gt $n 7)\n", []int{0}},
		{"the first binding read by a binding between the two", &Query{Lang: KQL, Lets: []*Let{
			{Name: "Limit", Value: number("5")},
			{Name: "Twice", Value: &Arith{Op: "*", L: F("Limit"), R: number("2")}},
			{Name: "Limit", Value: number("7")},
		}, Root: root(above("n", "Limit"), above("m", "Twice"))}, "kql\nsource named [T]\nfilter (and (gt $n 7) (gt $m (* 5 2)))\n", nil},
		{"both bindings read by nothing", &Query{Lang: KQL, Lets: []*Let{
			{Name: "Spare", Value: number("1")},
			{Name: "Spare", Value: number("2")},
		}, Root: root(above("n", "m"))}, "kql\nsource named [T]\nfilter (gt $n $m)\n", []int{0, 1}},
	}
	for _, c := range cases {
		got := InlineLets(c.q)
		if dump := Dump(got.Query); dump != c.want {
			t.Errorf("%s: inlined plan:\n got\n%s\n want\n%s", c.name, dump, c.want)
		}
		var unused []int
		for _, let := range got.Unused {
			for i, own := range c.q.Lets {
				if own.Name == let.Name && DumpExpr(own.Value) == DumpExpr(let.Value) {
					unused = append(unused, i)
				}
			}
		}
		if !slices.Equal(unused, c.unused) {
			t.Errorf("%s: unused bindings %v, want %v", c.name, unused, c.unused)
		}
	}
}

func TestInlineLetsUnusedChains(t *testing.T) {
	table := func(name string) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{name}}}
	}
	from := func(let string, stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{let}}, Stages: stages}
	}
	names := func(lets []*Let) string {
		out := ""
		for _, let := range lets {
			out += let.Name + " "
		}
		return out
	}
	cases := []struct {
		name         string
		q            *Query
		unused, kept string
	}{
		{"a binding used only by an unused binding", &Query{
			Lets: []*Let{{Name: "a", Table: table("T")}, {Name: "b", Table: from("a")}},
			Root: table("U"),
		}, "a b ", ""},
		{"a scalar used only by an unused table", &Query{
			Lets: []*Let{{Name: "n", Value: &Lit{Kind: Int, Text: "5"}}, {Name: "b", Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}}, Stages: []Stage{&Filter{Cond: &Cmp{Op: Gt, L: F("x"), R: F("n")}}}}}},
			Root: table("U"),
		}, "n b ", ""},
		{"three deep, none used", &Query{
			Lets: []*Let{{Name: "a", Table: table("T")}, {Name: "b", Table: from("a")}, {Name: "c", Table: from("b")}},
			Root: table("U"),
		}, "a b c ", ""},
		{"a chain the query uses", &Query{
			Lets: []*Let{{Name: "a", Table: table("T")}, {Name: "b", Table: from("a")}},
			Root: from("b", &Filter{Cond: eq("x", "1")}),
		}, "", ""},
		{"one branch used, one not", &Query{
			Lets: []*Let{{Name: "a", Table: table("T")}, {Name: "b", Table: from("a")}, {Name: "c", Table: from("a")}},
			Root: from("b"),
		}, "c ", ""},
	}
	for _, c := range cases {
		got := InlineLets(c.q)
		if names(got.Unused) != c.unused || names(got.Query.Lets) != c.kept {
			t.Errorf("%s: unused [%s] kept [%s], want unused [%s] kept [%s]", c.name, names(got.Unused), names(got.Query.Lets), c.unused, c.kept)
		}
	}
}

func TestTimeBound(t *testing.T) {
	now := &Call{Fn: FnNow}
	ago := func(d string) Expr { return &Call{Fn: FnAgo, Args: []Expr{&Lit{Kind: Duration, Text: d}}} }
	when := &Lit{Kind: Time, Text: "2024-01-01T00:00:00Z"}
	cmp := func(op CmpOp, l, r Expr) Expr { return &Cmp{Op: op, L: l, R: r} }
	at := &EventTime{}
	cases := []struct {
		name string
		e    Expr
		want bool
	}{
		{"after a relative time", cmp(Ge, at, ago("1d")), true},
		{"strictly after", cmp(Gt, at, ago("1d")), true},
		{"before now", cmp(Lt, at, now), true},
		{"up to a fixed time", cmp(Le, at, when), true},
		{"the time on the right", cmp(Lt, ago("7d"), at), true},
		{"a calculated start", cmp(Ge, at, &Call{Fn: FnStartOfDay, Args: []Expr{ago("7d")}}), true},
		{"now minus a duration", cmp(Ge, at, &Arith{Op: "-", L: now, R: &Lit{Kind: Duration, Text: "2h"}}), true},
		{"a function of the language", cmp(Ge, at, &Call{Native: "datetime_add", Lang: KQL, Args: []Expr{Str("day"), &Lit{Kind: Int, Text: "-1"}, now}}), true},
		{"both ends", AndOf(cmp(Ge, at, ago("7d")), cmp(Lt, at, now)), true},
		{"equal to a time", cmp(Eq, at, when), false},
		{"compared with a field", cmp(Gt, at, F("LastSeen")), false},
		{"compared with a calculation on a field", cmp(Gt, at, &Arith{Op: "-", L: F("LastSeen"), R: &Lit{Kind: Duration, Text: "1h"}}), false},
		{"another field", cmp(Gt, F("Created"), ago("1d")), false},
		{"a bucket of the time", cmp(Ge, &Call{Fn: FnBin, Args: []Expr{at, &Lit{Kind: Duration, Text: "1h"}}}, ago("1d")), false},
		{"the time on both sides", cmp(Gt, at, at), false},
		{"negated", NotOf(cmp(Ge, at, ago("1d"))), false},
		{"or another test", OrOf(cmp(Ge, at, ago("1d")), eq("user", "a")), false},
		{"and another test", AndOf(cmp(Ge, at, ago("1d")), eq("user", "a")), false},
		{"a value from a sub-query", cmp(Ge, at, &Scalar{Sub: &Pipeline{Source: &Source{}}}), false},
		{"a value nobody read", cmp(Ge, at, &OpaqueExpr{Lang: KQL, Text: "x", Reason: NotMapped}), false},
		{"no test at all", nil, false},
	}
	for _, c := range cases {
		if got := TimeBound(c.e); got != c.want {
			t.Errorf("%s: TimeBound(%s) = %v, want %v", c.name, DumpExpr(c.e), got, c.want)
		}
	}
	if TimeRange.Lossy() {
		t.Errorf("a time range does not make a result partial")
	}
}

// A running aggregation says which rows it takes its values from: every row
// so far, the last ones only, and with or without the row itself. Failure
// ways: the window or the "without the row itself" is not printed (two
// different steps would compare as one), or it is printed for a step that has
// neither (every text of a plain running aggregation would change).
func TestDumpRunningWindow(t *testing.T) {
	last := []Agg{{Name: "p", Fn: AggLast, Args: []Expr{F("x")}}}
	for _, c := range []struct {
		name string
		st   Stage
		want string
	}{
		{"every row so far", &Aggregate{Scope: Running, Aggs: last}, "aggregate running by [] [p=last($x)]"},
		{"the row before", &Aggregate{Scope: Running, Aggs: last, Window: "1", SkipCurrent: true}, "aggregate running window=1 before by [] [p=last($x)]"},
		{"the last five rows of the group", &Aggregate{Scope: Running, Keys: []Key{{Name: "k"}}, Aggs: last, Window: "5"}, "aggregate running window=5 by [k] [p=last($x)]"},
		{"the rows before, all of them", &Aggregate{Scope: Running, Aggs: last, SkipCurrent: true}, "aggregate running before by [] [p=last($x)]"},
		{"the row before of all rows, when it has the key", &Aggregate{Scope: Running, Keys: []Key{{Name: "k"}}, Aggs: last, Window: "1", SkipCurrent: true, AcrossKeys: true},
			"aggregate running window=1 across-keys before by [k] [p=last($x)]"},
	} {
		if got := DumpStage(c.st); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	same := func(a, b Stage) bool {
		return Canon(&Query{Root: &Pipeline{Source: &Source{}, Stages: []Stage{a}}}, Loose{}) ==
			Canon(&Query{Root: &Pipeline{Source: &Source{}, Stages: []Stage{b}}}, Loose{})
	}
	if same(&Aggregate{Scope: Running, Aggs: last}, &Aggregate{Scope: Running, Aggs: last, Window: "1", SkipCurrent: true}) {
		t.Error("the value of the row before and the value of the row itself compare as one step")
	}
	byKey := []Key{{Name: "k"}}
	if same(&Aggregate{Scope: Running, Keys: byKey, Aggs: last, Window: "1", SkipCurrent: true},
		&Aggregate{Scope: Running, Keys: byKey, Aggs: last, Window: "1", SkipCurrent: true, AcrossKeys: true}) {
		t.Error("the row before with the same key and the row before of all rows compare as one step")
	}
	// Without keys there is one window, and without a window nothing to count.
	if !same(&Aggregate{Scope: Running, Aggs: last, Window: "1", SkipCurrent: true},
		&Aggregate{Scope: Running, Aggs: last, Window: "1", SkipCurrent: true, AcrossKeys: true}) {
		t.Error("a window across keys differs from a window where there is no key")
	}
	if !same(&Aggregate{Scope: Running, Keys: byKey, Aggs: last, SkipCurrent: true},
		&Aggregate{Scope: Running, Keys: byKey, Aggs: last, SkipCurrent: true, AcrossKeys: true}) {
		t.Error("across keys differs where there is no window")
	}
}
