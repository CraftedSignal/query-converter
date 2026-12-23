package plan

import "testing"

// The expectations of Canon (failure ways 13 to 17 in plan_test.go) are worked
// out by hand from the meaning rules in plan.go: each case says whether two
// plans are the same query, never what the canonical text looks like.

func one(stages ...Stage) *Query {
	return &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}}
}

func keep(e Expr) Stage { return &Filter{Cond: e} }

func glob(field string, ci bool, tokens ...GlobTok) Expr {
	return &Match{Kind: Glob, X: F(field), Glob: tokens, CI: ci}
}

func text(kind MatchKind, field, pattern string, ci bool) Expr {
	return &Match{Kind: kind, X: F(field), Pattern: Str(pattern), CI: ci}
}

func span(text string) Expr { return &Lit{Kind: Duration, Text: text} }

func set(name string, value Expr) Assign { return Assign{Name: name, Value: value} }

func extractOf(regex, group string) Expr {
	return &Call{Fn: FnExtract, Args: []Expr{F("raw"), Str(regex), &Lit{Kind: Int, Text: group}}}
}

func formatOf(field, format string) Expr {
	return &Call{Fn: FnFormatTime, Args: []Expr{F(field), Str(format)}}
}

func agg(fn string, args ...Expr) Stage {
	return &Aggregate{Aggs: []Agg{{Name: "v", Fn: fn, Native: fn, Args: args}}}
}

func counted(keepMissing bool) Stage {
	return &Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "n", Fn: "count", Native: "count"}}, KeepMissing: keepMissing}
}

func TestCanon(t *testing.T) {
	a, b := eq("x", "a"), num("n", "gt", "5")
	anyTok, lit := GlobTok{Any: true}, func(s string) GlobTok { return GlobTok{Lit: s} }
	named := func(stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"T"}, Origin: &Opaque{Lang: KQL, Text: "T", Reason: DataSource}}, Stages: stages}
	}
	bare := func(stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}
	}
	join := func(kind JoinKind, right *Pipeline) Stage {
		return &Join{Kind: kind, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: right}
	}
	sortBy := func(desc bool, nulls NullOrder) Stage {
		return &Sort{Keys: []SortKey{{Value: F("x"), Desc: desc, Nulls: nulls}}}
	}
	withSource := func(q *Query) *Query {
		q.Root.Source = &Source{Kind: SourceNamed, Names: []string{"SecurityEvent"}, Origin: &Opaque{Lang: KQL, Text: "SecurityEvent", Reason: DataSource}}
		q.Blocks = []*Opaque{{Lang: KQL, Text: "who logs in", Reason: Comment}}
		return q
	}
	withLet := one(keep(&Cmp{Op: Gt, L: F("n"), R: F("Limit")}))
	withLet.Lets = []*Let{{Name: "Limit", Value: &Lit{Kind: Int, Text: "5"}}}

	runCanon(t, []canonCase{
		// 13. One query, two spellings.
		{"and in another order", one(keep(AndOf(a, b))), one(keep(AndOf(b, a))), Loose{}, true},
		{"two filters in a row are one and", one(keep(a), keep(b)), one(keep(AndOf(a, b))), Loose{}, true},
		{"or of equals is a list test", one(keep(OrOf(eq("x", "a"), eq("x", "b")))),
			one(keep(&In{X: F("x"), Items: []Expr{Str("b"), Str("a")}})), Loose{}, true},
		{"not (a or b) is not-in", one(keep(&Not{X: OrOf(eq("x", "a"), eq("x", "b"))})),
			one(keep(&Not{X: &In{X: F("x"), Items: []Expr{Str("a"), Str("b")}}})), Loose{}, true},
		{"5 > n is n < 5", one(keep(&Cmp{Op: Gt, L: &Lit{Kind: Int, Text: "5"}, R: F("n")})), one(keep(num("n", "lt", "5"))), Loose{}, true},
		{"*adm* is contains", one(keep(glob("x", true, anyTok, lit("adm"), anyTok))), one(keep(text(Contains, "x", "adm", true))), Loose{}, true},
		{"adm* is prefix", one(keep(glob("x", false, lit("adm"), anyTok))), one(keep(text(Prefix, "x", "adm", false))), Loose{}, true},
		{"*adm is suffix", one(keep(glob("x", false, anyTok, lit("adm")))), one(keep(text(Suffix, "x", "adm", false))), Loose{}, true},
		{"a pattern without wildcards is equality", one(keep(glob("x", false, lit("adm")))), one(keep(eq("x", "adm"))), Loose{}, true},
		{"not (a and b) is (not a) or (not b)", one(keep(&Not{X: AndOf(a, b)})), one(keep(OrOf(&Not{X: a}, &Not{X: b}))), Loose{}, true},
		{"independent assignments, one step or two",
			one(&Extend{Sets: []Assign{set("p", F("x")), set("q", F("n"))}}),
			one(&Extend{Sets: []Assign{set("p", F("x"))}}, &Extend{Sets: []Assign{set("q", F("n"))}}), Loose{}, true},
		{"independent assignments, in order or at once",
			one(&Extend{Sets: []Assign{set("p", F("x")), set("q", F("n"))}}),
			one(&Extend{Sequential: true, Sets: []Assign{set("p", F("x")), set("q", F("n"))}}), Loose{}, true},
		{"assignments in order, one step or two",
			one(&Extend{Sequential: true, Sets: []Assign{set("p", F("x")), set("q", F("p"))}}),
			one(&Extend{Sets: []Assign{set("p", F("x"))}}, &Extend{Sets: []Assign{set("q", F("p"))}}), Loose{}, true},
		{"top is sort and limit", one(&Top{N: "10", Keys: []SortKey{{Value: F("x"), Desc: true}}}),
			one(sortBy(true, NullsDefault), &Limit{N: "10"}), Loose{}, true},
		{"data source and comment are not the query", withSource(one(keep(a))), one(keep(a)), Loose{}, true},
		{"a display-only step is not the query", one(keep(a), &Opaque{Lang: KQL, Text: "render timechart", Reason: Display, What: "render"}), one(keep(a)), Loose{}, true},
		{"a binding and its value", withLet, one(keep(num("n", "gt", "5"))), Loose{}, true},
		{"a field marked optional", one(keep(&Cmp{Op: Eq, L: &Field{Name: "x", Optional: true}, R: Str("a")})), one(keep(a)), Loose{}, true},
		{"missing-key rule when the key has a value", one(keep(eq("k", "a")), counted(true)), one(keep(eq("k", "a")), counted(false)), Loose{}, true},
		{"60 minutes is one hour", one(keep(&Cmp{Op: Gt, L: &EventTime{}, R: &Call{Fn: FnAgo, Args: []Expr{span("60m")}}})),
			one(keep(&Cmp{Op: Gt, L: &EventTime{}, R: &Call{Fn: FnAgo, Args: []Expr{span("1h")}}})), Loose{}, true},
		{"spelling inside a join side", one(join(JoinInner, named(keep(AndOf(a, b))))), one(join(JoinInner, bare(keep(b), keep(a)))), Loose{}, true},
		{"spelling inside a sub-query of a test", one(keep(&InQuery{X: F("x"), Sub: named(keep(a), keep(b))})),
			one(keep(&InQuery{X: F("x"), Sub: bare(keep(AndOf(b, a)))})), Loose{}, true},
		{"spelling inside a union branch", one(&Union{Branches: []*Pipeline{named(keep(a), keep(b))}}),
			one(&Union{Branches: []*Pipeline{bare(keep(AndOf(b, a)))}}), Loose{}, true},

		{"rows without a key: dropped by the count, or by a test before it",
			one(counted(false)), one(keep(&Not{X: &IsEmpty{X: F("k")}}), counted(true)), Loose{}, true},
		{"rows without a key: the test may say no value or no text",
			one(counted(false)), one(keep(&Not{X: &IsNull{X: F("k")}}), counted(false)), Loose{}, true},
		{"rows without a key: the test stands beside another one",
			one(keep(a), counted(false)), one(keep(AndOf(a, &Not{X: &IsEmpty{X: F("k")}})), counted(true)), Loose{}, true},
		{"rows without a computed key",
			one(&Aggregate{Keys: []Key{{Name: "c", Value: &Call{Fn: FnLower, Args: []Expr{F("x")}}}}}),
			one(keep(&Not{X: &IsEmpty{X: &Call{Fn: FnLower, Args: []Expr{F("x")}}}}),
				&Aggregate{Keys: []Key{{Name: "c", Value: &Call{Fn: FnLower, Args: []Expr{F("x")}}}}, KeepMissing: true}), Loose{}, true},
		{"capture groups into fields, or one extract per field",
			one(&Extract{From: F("raw"), Regex: `User (?<u>\S+) from (?<h>\S+)`, Names: []string{"u", "h"}}),
			one(&Extend{Sets: []Assign{set("u", extractOf(`User (?P<u>\S+) from (?P<h>\S+)`, "1"))}},
				&Extend{Sets: []Assign{set("h", extractOf(`User (?P<u>\S+) from (?P<h>\S+)`, "2"))}}), Loose{}, true},
		{"a wildcard pattern as an anchored regular expression",
			one(keep(glob("p", true, lit(`C:\Users\`), anyTok, lit(`\AppData\`), anyTok))),
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`(?is)^C:\\Users\\.*\\AppData\\.*$`)})), Loose{}, true},
		{"a time format in one piece or in pieces",
			one(&Extend{Sets: []Assign{set("t", formatOf("t0", "%Y-%m-%dT%H:%M:%S"))}}),
			one(&Extend{Sets: []Assign{set("t", &Call{Fn: FnConcat, Args: []Expr{formatOf("t0", "%Y-%m-%d"), Str("T"), formatOf("t0", "%H:%M:%S")}})}}), Loose{}, true},

		{"the earliest event time is the smallest", one(agg(AggEarliest, &EventTime{})), one(agg(AggMin, &EventTime{})), Loose{}, true},
		{"the latest event time is the largest", one(agg(AggLatest, &EventTime{})), one(agg(AggMax, &EventTime{})), Loose{}, true},
		{"the value of the earliest event", one(agg(AggEarliest, F("x"))), one(agg(AggArgMin, &EventTime{}, F("x"))), Loose{}, true},
		{"first match only, or one row per key on the other side",
			one(&Join{Kind: JoinInner, FirstMatch: true, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a))}),
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a), &Dedup{Keys: []Expr{F("j")}})}), Loose{}, true},
		{"one row per key: rows without the key dropped by the step, or by a test before it",
			one(&Dedup{Keys: []Expr{F("k")}}), one(keep(&Not{X: &IsEmpty{X: F("k")}}), &Dedup{Keys: []Expr{F("k")}, KeepMissing: true}), Loose{}, true},

		// 14. Two queries.
		{"the smallest value is not the value of the earliest event", one(agg(AggEarliest, F("x"))), one(agg(AggMin, F("x"))), Loose{}, false},
		{"every match, or the first one", one(join(JoinInner, bare(keep(a)))),
			one(&Join{Kind: JoinInner, FirstMatch: true, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(keep(a))}), Loose{}, false},
		{"one row per key, with or without the rows that have no key",
			one(&Dedup{Keys: []Expr{F("k")}}), one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}), Loose{}, false},
		{"no value, or empty text", one(keep(&Not{X: &IsNull{X: F("x")}})), one(keep(&Not{X: &IsEmpty{X: F("x")}})), Loose{}, false},
		{"rows without one of two keys are kept",
			one(&Aggregate{Keys: []Key{{Name: "k"}, {Name: "j"}}}),
			one(keep(&Not{X: &IsEmpty{X: F("k")}}), &Aggregate{Keys: []Key{{Name: "k"}, {Name: "j"}}, KeepMissing: true}), Loose{}, false},
		{"a test for a value that is not a key stays a test",
			one(counted(false)), one(keep(&Not{X: &IsEmpty{X: F("x")}}), counted(false)), Loose{}, false},
		{"another capture group",
			one(&Extend{Sets: []Assign{set("u", extractOf(`(\S+) (\S+)`, "1"))}}),
			one(&Extend{Sets: []Assign{set("u", extractOf(`(\S+) (\S+)`, "2"))}}), Loose{}, false},
		{"a regular expression that may match in the middle is not the pattern",
			one(keep(glob("p", true, lit(`C:\Users\`), anyTok, lit(`\AppData\`), anyTok))),
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`(?is)C:\\Users\\.*\\AppData\\.*`)})), Loose{}, false},
		{"a regular expression that minds letter case is not the pattern that does not",
			one(keep(glob("p", true, lit(`C:\Users\`), anyTok, lit(`\AppData\`), anyTok))),
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`(?s)^C:\\Users\\.*\\AppData\\.*$`)})), Loose{}, false},
		{"a regular expression with a class is not a wildcard pattern",
			one(keep(glob("p", true, lit("a"), anyTok, lit("b"), anyTok))),
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`(?is)^a\d*b.*$`)})), Loose{}, false},
		{"time pieces of two fields are not one format",
			one(&Extend{Sets: []Assign{set("t", formatOf("t0", "%Y-%m-%dT%H:%M:%S"))}}),
			one(&Extend{Sets: []Assign{set("t", &Call{Fn: FnConcat, Args: []Expr{formatOf("t0", "%Y-%m-%d"), Str("T"), formatOf("t1", "%H:%M:%S")}})}}), Loose{}, false},
		{"less than, or at most", one(keep(num("n", "lt", "5"))), one(keep(num("n", "le", "5"))), Loose{}, false},
		{"contains or starts with", one(keep(text(Contains, "x", "adm", false))), one(keep(text(Prefix, "x", "adm", false))), Loose{}, false},
		{"letter case", one(keep(text(Contains, "x", "adm", true))), one(keep(text(Contains, "x", "adm", false))), Loose{}, false},
		{"equal, with and without letter case", one(keep(&Cmp{Op: Eq, L: F("x"), R: Str("a"), CI: true})), one(keep(a)), Loose{}, false},
		{"rows without the field, kept or dropped", one(keep(&Not{X: a, Strict: true})), one(keep(&Not{X: a})), Loose{}, false},
		{"in the list, or not", one(keep(&In{X: F("x"), Items: []Expr{Str("a"), Str("b")}})),
			one(keep(&Not{X: &In{X: F("x"), Items: []Expr{Str("a"), Str("b")}}})), Loose{}, false},
		{"and, or", one(keep(AndOf(a, b))), one(keep(OrOf(a, b))), Loose{}, false},
		{"whole term or any place", one(keep(text(Term, "x", "adm", true))), one(keep(text(Contains, "x", "adm", true))), Loose{}, false},
		{"field names differ in letter case", one(keep(eq("User", "a"))), one(keep(eq("user", "a"))), Loose{}, false},
		{"a filter before or after counting", one(keep(eq("k", "a")), counted(false)), one(counted(false), keep(eq("k", "a"))), Loose{}, false},
		{"a swap of two fields, at once or in order",
			one(&Extend{Sets: []Assign{set("x", F("n")), set("n", F("x"))}}),
			one(&Extend{Sequential: true, Sets: []Assign{set("x", F("n")), set("n", F("x"))}}), Loose{}, false},
		{"a value that reads the old field or the new one",
			one(&Extend{Sets: []Assign{set("p", F("x")), set("q", F("p"))}}),
			one(&Extend{Sets: []Assign{set("p", F("x"))}}, &Extend{Sets: []Assign{set("q", F("p"))}}), Loose{}, false},
		{"up or down", one(sortBy(false, NullsDefault)), one(sortBy(true, NullsDefault)), Loose{}, false},
		{"rows without the sort key first or last", one(sortBy(true, NullsFirst)), one(sortBy(true, NullsLast)), Loose{}, false},
		{"ten rows or eleven", one(&Limit{N: "10"}), one(&Limit{N: "11"}), Loose{}, false},
		{"a step nobody translated is not gone", one(keep(a), &Opaque{Lang: SPL, Text: "transaction host", Reason: NotMapped, What: "transaction"}), one(keep(a)), Loose{}, false},
		{"another test in a join side", one(join(JoinInner, bare(keep(a)))), one(join(JoinInner, bare(keep(b)))), Loose{}, false},
		{"another kind of join", one(join(JoinInner, bare(keep(a)))), one(join(JoinLeftOuter, bare(keep(a)))), Loose{}, false},
		{"missing-key rule when the key may be missing", one(counted(true)), one(counted(false)), Loose{}, false},
		{"60 minutes or 61", one(keep(&Cmp{Op: Gt, L: &EventTime{}, R: &Call{Fn: FnAgo, Args: []Expr{span("60m")}}})),
			one(keep(&Cmp{Op: Gt, L: &EventTime{}, R: &Call{Fn: FnAgo, Args: []Expr{span("61m")}}})), Loose{}, false},
		{"a test in a sub-query of a test", one(keep(&InQuery{X: F("x"), Sub: bare(keep(a))})), one(keep(&InQuery{X: F("x"), Sub: bare(keep(b))})), Loose{}, false},
		{"empty text, or no value either", one(keep(&IsEmpty{X: F("x")})), one(keep(eq("x", ""))), Loose{}, false},
		{"has a value and passes, or only passes", one(keep(AndOf(&Not{X: &IsNull{X: F("x")}}, b))), one(keep(b)), Loose{}, false},

		// 15. A declared difference is left out, and nothing else.
		{"terms: whole term and any place", one(keep(text(Term, "x", "adm", true))), one(keep(text(Contains, "x", "adm", true))), Loose{Terms: true}, true},
		{"terms: the start of a term and any place", one(keep(text(TermPrefix, "x", "adm", true))), one(keep(text(Contains, "x", "adm", true))), Loose{Terms: true}, true},
		{"terms: the end of a term and any place", one(keep(text(TermSuffix, "x", "adm", true))), one(keep(text(Contains, "x", "adm", true))), Loose{Terms: true}, true},
		// The start of the text loses the terms further in: the note does not say that.
		{"terms: the start of a term is not the start of the text", one(keep(text(TermPrefix, "x", "adm", true))), one(keep(text(Prefix, "x", "adm", true))), Loose{Terms: true}, false},
		{"terms: letter case still counts", one(keep(text(Term, "x", "adm", true))), one(keep(text(Contains, "x", "adm", false))), Loose{Terms: true}, false},
		{"terms: contains is still not starts-with", one(keep(text(Term, "x", "adm", true))), one(keep(text(Prefix, "x", "adm", true))), Loose{Terms: true}, false},
		{"case: letter case", one(keep(&Cmp{Op: Eq, L: F("x"), R: Str("a"), CI: true})), one(keep(a)), Loose{Case: true}, true},
		{"case: whole term still counts", one(keep(text(Term, "x", "adm", true))), one(keep(text(Contains, "x", "adm", false))), Loose{Case: true}, false},
		{"missing: rows without the field", one(keep(&Not{X: a, Strict: true})), one(keep(&Not{X: a})), Loose{Missing: true}, true},
		{"missing: has a value and passes", one(keep(AndOf(&Not{X: &IsNull{X: F("x")}}, b))), one(keep(b)), Loose{Missing: true}, true},
		{"missing: empty text", one(keep(&IsEmpty{X: F("x")})), one(keep(eq("x", ""))), Loose{Missing: true}, true},
		{"missing: the missing-key rule", one(counted(true)), one(counted(false)), Loose{Missing: true}, true},
		{"missing: the operator still counts", one(keep(num("n", "lt", "5"))), one(keep(num("n", "le", "5"))), Loose{Missing: true}, false},
		{"empty: no value and empty text", one(keep(&Not{X: &IsNull{X: F("x")}})), one(keep(&Not{X: &IsEmpty{X: F("x")}})), Loose{Empty: true}, true},
		{"empty: the field must be there, said in one test or two", one(keep(&Not{X: text(Suffix, "x", "$", true), Strict: true})),
			one(keep(AndOf(&Not{X: &IsEmpty{X: F("x")}}, &Not{X: text(Suffix, "x", "$", true)}))), Loose{Empty: true}, true},
		{"empty: no value and empty text as a result",
			one(&Extend{Sets: []Assign{set("p", &Call{Fn: FnIf, Args: []Expr{a, Str("hash"), &Lit{Kind: Null}}})}}),
			one(&Extend{Sets: []Assign{set("p", &Call{Fn: FnIf, Args: []Expr{a, Str("hash"), Str("")}})}}), Loose{Empty: true}, true},
		{"empty: a test the other side does not have still counts", one(keep(AndOf(b, &Not{X: &IsEmpty{X: F("x")}}))), one(keep(b)), Loose{Empty: true}, false},
		{"empty: rows without the field kept or dropped still counts", one(keep(&Not{X: a, Strict: true})), one(keep(&Not{X: a})), Loose{Empty: true}, false},
		{"empty: the operator still counts", one(keep(num("n", "lt", "5"))), one(keep(num("n", "le", "5"))), Loose{Empty: true}, false},
		{"order: rows without the sort key", one(sortBy(true, NullsFirst)), one(sortBy(true, NullsLast)), Loose{Order: true}, true},
		{"order: up or down still counts", one(sortBy(false, NullsFirst)), one(sortBy(true, NullsFirst)), Loose{Order: true}, false},
		{"order: a swap of two fields",
			one(&Extend{Sets: []Assign{set("x", F("n")), set("n", F("x"))}}),
			one(&Extend{Sequential: true, Sets: []Assign{set("x", F("n")), set("n", F("x"))}}), Loose{Order: true}, true},
	})
}

// canonCase says whether two plans are the same query when the details in
// loose are left out.
type canonCase struct {
	name  string
	x, y  *Query
	loose Loose
	same  bool
}

func runCanon(t *testing.T, cases []canonCase) {
	t.Helper()
	for _, c := range cases {
		before := Dump(c.x)
		x, y := Canon(c.x, c.loose), Canon(c.y, c.loose)
		if (x == y) != c.same {
			t.Errorf("%s: same = %v, want %v\n--- first\n%s--- second\n%s", c.name, x == y, c.same, x, y)
		}
		// 16. The form is stable: the same plan gives the same text again.
		if again := Canon(c.x, c.loose); again != x {
			t.Errorf("%s: asked twice, two answers\n%s\n%s", c.name, x, again)
		}
		// 17. The plan is not changed by asking.
		if after := Dump(c.x); after != before {
			t.Errorf("%s: Canon changed its input\n--- before\n%s--- after\n%s", c.name, before, after)
		}
	}
}

// The spellings below are the ones that two languages give one query: each
// was found as a difference between a real query and its translation read
// back, and judged by hand from the meaning rules in plan.go and funcs.go.
// The cases that must stay different guard each rule against saying more.
func TestCanonBetweenLanguages(t *testing.T) {
	a, b := eq("x", "a"), num("n", "gt", "5")
	bare := func(stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}
	}
	call := func(fn string, args ...Expr) Expr { return &Call{Fn: fn, Args: args} }
	ago := func(text string) Expr { return call(FnAgo, span(text)) }
	now := call(FnNow)
	at := &Lit{Kind: Time, Text: "2024-01-01T00:00:00Z"}
	when := func(op CmpOp, l, r Expr) Stage { return keep(&Cmp{Op: op, L: l, R: r}) }
	rx := func(pattern string, ci, full bool) Stage {
		return keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(pattern), CI: ci, Full: full})
	}
	lower := func(e Expr) Expr { return call(FnLower, e) }
	isTrue := func(field, value string) Expr {
		return &Cmp{Op: Eq, L: F(field), R: &Lit{Kind: Bool, Text: value}}
	}
	empty := func(field string) Expr { return &IsEmpty{X: F(field)} }
	cidr := &Match{Kind: CIDR, X: F("ip"), Pattern: Str("10.0.0.0/8")}
	differ := &Cmp{Op: Eq, L: F("x"), R: F("y")}
	where := func(fn string, cond Expr, args ...Expr) Stage {
		return &Aggregate{Aggs: []Agg{{Name: "v", Fn: fn, Native: fn, Args: args, Cond: cond}}}
	}
	orNothing := func(cond, value Expr) Expr { return call(FnIf, cond, value, &Lit{Kind: Null}) }
	by := func(keepMissing bool, keys ...Key) Stage {
		return &Aggregate{Keys: keys, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}, KeepMissing: keepMissing}
	}
	assign := func(name string, value Expr) Stage { return &Extend{Sets: []Assign{set(name, value)}} }
	fill := func(name, with string) Stage { return assign(name, call(FnCoalesce, F(name), Str(with))) }
	k, j, computed := Key{Name: "k"}, Key{Name: "j"}, Key{Name: "c", Value: lower(F("x"))}
	columns := func(cols ...Col) Stage { return &Project{Mode: Keep, Cols: cols} }
	join := func(kind JoinKind) Stage {
		return &Join{Kind: kind, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a))}
	}
	on := []JoinKey{{Left: "ip", Right: "addr"}}
	distinct := func(keepMissing bool, keys ...Key) Stage { return &Aggregate{Keys: keys, KeepMissing: keepMissing} }
	drop := func(names ...string) Stage {
		p := &Project{Mode: Drop}
		for _, name := range names {
			p.Cols = append(p.Cols, Col{Name: name})
		}
		return p
	}
	sortBy := func(value Expr, desc bool, nulls NullOrder) Stage {
		return &Sort{Keys: []SortKey{{Value: value, Desc: desc, Nulls: nulls}}}
	}
	latest := func(keepMissing bool) Stage {
		return &Aggregate{Keys: []Key{k}, KeepMissing: keepMissing,
			Aggs: []Agg{{Name: TimeName, Fn: AggArgMax, Native: "arg_max", Args: []Expr{&EventTime{}, &Star{}}}}}
	}
	has := keep(text(Contains, "j", "x", false))
	named := func(name, fn string, args ...Expr) Stage {
		return &Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: name, Fn: fn, Native: fn, Args: args}}}
	}
	groups := `a(x+)(b)(y+)`
	one3 := &Lit{Kind: Int, Text: "1"}

	runCanon(t, []canonCase{
		// 13. One query, two spellings.
		{"a bound relative to now, with or without the bound itself", one(when(Gt, &EventTime{}, ago("1h"))), one(when(Ge, &EventTime{}, ago("1h"))), Loose{}, true},
		{"before now, or now at the latest", one(when(Lt, &EventTime{}, now)), one(when(Le, &EventTime{}, now)), Loose{}, true},
		{"the relative bound on the left", one(when(Lt, ago("1h"), &EventTime{})), one(when(Ge, &EventTime{}, ago("1h"))), Loose{}, true},
		{"now minus a span is that long ago", one(when(Ge, &EventTime{}, &Arith{Op: "-", L: now, R: span("1h")})), one(when(Ge, &EventTime{}, ago("1h"))), Loose{}, true},

		{"an expression for the whole value with any text around it", one(rx(`.*[ ]{20,}.*`, false, true)), one(rx(`[ ]{20,}`, false, false)), Loose{}, true},
		{"an expression for the whole value, or one fixed at both ends", one(rx(`ab+c`, false, true)), one(rx(`^ab+c$`, false, false)), Loose{}, true},
		{"fixed at both ends, with or without a group around it", one(rx(`^(?:ab+c)$`, false, false)), one(rx(`^ab+c$`, false, false)), Loose{}, true},
		{"alternatives fixed at both ends, for the whole value or as a group", one(rx(`a+|b+`, false, true)), one(rx(`^(?:a+|b+)$`, false, false)), Loose{}, true},
		{"letter case as a flag in the expression", one(rx(`(?i)ab+c`, false, false)), one(rx(`ab+c`, true, false)), Loose{}, true},
		{"an expression that is plain text is contains", one(rx(`result`, false, false)), one(keep(text(Contains, "p", "result", false))), Loose{}, true},
		{"plain text with any text around it, letter case ignored", one(rx(`(?i).*ssh.*`, false, false)), one(keep(text(Contains, "p", "ssh", true))), Loose{}, true},
		{"plain text fixed at the start is starts-with", one(rx(`^C:\\Windows`, false, false)), one(keep(text(Prefix, "p", `C:\Windows`, false))), Loose{}, true},
		{"plain text fixed at the end is ends-with", one(rx(`\.exe$`, false, false)), one(keep(text(Suffix, "p", ".exe", false))), Loose{}, true},
		{"a term, or the text between two characters that are no letter or digit or an end",
			one(keep(text(Term, "p", "admin", false))), one(rx(`(^|[^0-9A-Za-z])admin($|[^0-9A-Za-z])`, false, false)), Loose{}, true},
		{"a term without letter case, as a flag in the expression",
			one(keep(text(Term, "p", "admin", true))), one(rx(`(?i)(^|[^0-9A-Za-z])admin($|[^0-9A-Za-z])`, false, false)), Loose{}, true},
		{"a term, as an expression for the whole value",
			one(keep(text(Term, "p", "admin", false))), one(rx(`(.*[^0-9A-Za-z])?admin([^0-9A-Za-z].*)?`, false, true)), Loose{}, true},
		{"a term, with the letters and digits of every script",
			one(keep(text(Term, "p", "admin", false))), one(rx(`(?:^|[^\p{L}\p{N}])admin(?:[^\p{L}\p{N}]|$)`, false, false)), Loose{}, true},
		{"a term with a character that the expression escapes",
			one(keep(text(Term, "p", "cmd.exe", false))), one(rx(`(^|[^0-9A-Za-z])cmd\.exe($|[^0-9A-Za-z])`, false, false)), Loose{}, true},
		{"the start of a term", one(keep(text(TermPrefix, "p", "adm", false))), one(rx(`(^|[^0-9A-Za-z])adm`, false, false)), Loose{}, true},
		{"the start of a term, as an expression for the whole value",
			one(keep(text(TermPrefix, "p", "adm", false))), one(rx(`(.*[^0-9A-Za-z])?adm.*`, false, true)), Loose{}, true},
		{"the end of a term", one(keep(text(TermSuffix, "p", "min", false))), one(rx(`min($|[^0-9A-Za-z])`, false, false)), Loose{}, true},
		{"the end of a term, as an expression for the whole value",
			one(keep(text(TermSuffix, "p", "min", false))), one(rx(`.*min([^0-9A-Za-z].*)?`, false, true)), Loose{}, true},
		{"a slash with or without a backslash before it", one(rx(`(\.\./|etc/passwd)x+`, false, false)), one(rx(`(\.\.\/|etc\/passwd)x+`, false, false)), Loose{}, true},
		{"the whole value, with a dot that is any character", one(rx(`a.+b`, false, true)), one(rx(`(?s)^a.+b$`, false, false)), Loose{}, true},

		{"a test, and the same test or another", one(keep(AndOf(a, OrOf(a, b)))), one(keep(a)), Loose{}, true},
		{"a test, or the same test and another", one(keep(OrOf(a, AndOf(a, b)))), one(keep(a)), Loose{}, true},
		{"a test, or not that test and another", one(keep(OrOf(a, AndOf(&Not{X: a}, b)))), one(keep(OrOf(a, b))), Loose{}, true},
		{"a test that holds says the field is not empty", one(keep(AndOf(a, &Not{X: empty("x")}))), one(keep(a)), Loose{}, true},
		{"empty, or a test that does not hold", one(keep(OrOf(empty("x"), &Not{X: a}))), one(keep(&Not{X: a})), Loose{}, true},
		{"a field as a test is the field being true", one(keep(F("flag"))), one(keep(isTrue("flag", "true"))), Loose{}, true},
		{"a field as a test beside another test", one(keep(AndOf(F("flag"), a))), one(keep(AndOf(a, isTrue("flag", "true")))), Loose{}, true},

		{"letter case ignored: the text in capitals or not", one(keep(text(Contains, "x", "PowerShell", true))), one(keep(text(Contains, "x", "powershell", true))), Loose{}, true},
		{"letter case ignored, or the lower-case value tested", one(keep(text(Contains, "x", "adm", true))),
			one(keep(&Match{Kind: Contains, X: lower(F("x")), Pattern: Str("adm")})), Loose{}, true},
		{"equal without letter case, or the lower-case value equal", one(keep(&Cmp{Op: Eq, L: F("x"), R: Str("Adm"), CI: true})),
			one(keep(&Cmp{Op: Eq, L: lower(F("x")), R: Str("adm")})), Loose{}, true},
		{"in a list without letter case, or the lower-case value in it", one(keep(&In{X: F("x"), Items: []Expr{Str("A"), Str("b")}, CI: true})),
			one(keep(&In{X: lower(F("x")), Items: []Expr{Str("a"), Str("b")}})), Loose{}, true},

		{"rows counted where a field has a value", one(agg(AggCount, F("x"))), one(where(AggCount, &Not{X: &IsNull{X: F("x")}})), Loose{}, true},
		{"count of everything, with or without the star", one(agg(AggCount, &Star{})), one(agg(AggCount)), Loose{}, true},
		{"a sum of some rows: by a condition, or by a value that is missing in the others", one(where(AggSum, a, F("n"))), one(agg(AggSum, orNothing(a, F("n")))), Loose{}, true},
		{"rows counted by a condition, or by a value that is missing in the others", one(where(AggCount, a)), one(agg(AggCount, orNothing(a, one3))), Loose{}, true},

		{"rows without a key kept, or the key filled with empty text first", one(by(true, k)), one(fill("k", ""), by(false, k)), Loose{}, true},
		{"rows without a key kept, or the key filled in the grouping", one(by(true, k)), one(by(false, Key{Name: "k", Value: call(FnCoalesce, F("k"), Str(""))})), Loose{}, true},
		{"a computed key, or its value assigned first", one(by(false, computed)), one(assign("c", lower(F("x"))), by(false, Key{Name: "c"})), Loose{}, true},
		{"a computed key with the rows without it kept: assigned and filled first",
			one(by(true, computed)), one(assign("c", lower(F("x"))), fill("c", ""), by(false, Key{Name: "c"})), Loose{}, true},
		{"group keys in another order", one(by(false, k, j)), one(by(false, j, k)), Loose{}, true},

		{"a column computed in the list, or assigned before it", one(columns(Col{Name: "T", From: F("Type")}, Col{Name: "x"})),
			one(assign("T", F("Type")), columns(Col{Name: "T"}, Col{Name: "x"})), Loose{}, true},
		{"one left row per key: in the join, or before it", one(join(JoinInnerUnique)), one(&Dedup{Keys: []Expr{F("k")}}, join(JoinInner)), Loose{}, true},
		{"a lookup table and its columns, or a query that keeps them", one(&Lookup{Table: "T", Keys: on, Out: []Col{{Name: "host"}}}),
			one(&Lookup{Right: bare(columns(Col{Name: "addr"}, Col{Name: "host"})), Keys: on}), Loose{}, true},
		{"a member of a text that holds JSON, parsed first or not", one(assign("p", &Index{X: call(FnParseJSON, F("x")), Key: Str("a")})),
			one(assign("p", &Index{X: F("x"), Key: Str("a")})), Loose{}, true},
		{"a field parsed into itself is no step", one(assign("x", call(FnParseJSON, F("x"))), keep(b)), one(keep(b)), Loose{}, true},
		{"capture groups by name, with a group without one between them",
			one(&Extract{From: F("raw"), Regex: `a(?<u>x+)(b)(?<h>y+)`, Names: []string{"u", "h"}}),
			one(assign("u", extractOf(groups, "1")), assign("h", extractOf(groups, "3"))), Loose{}, true},
		{"milliseconds, with or without their number of digits", one(assign("t", formatOf("t0", "%H:%M:%S.%Q"))),
			one(assign("t", formatOf("t0", "%H:%M:%S.%3Q"))), Loose{}, true},

		{"a test before or after a step that does not set what it reads", one(keep(a), assign("p", F("n")), keep(b)),
			one(keep(AndOf(a, b)), assign("p", F("n"))), Loose{}, true},
		{"a test before or after a list of columns that keeps what it reads", one(columns(Col{Name: "x"}, Col{Name: "n"}), keep(a)),
			one(keep(a), columns(Col{Name: "x"}, Col{Name: "n"})), Loose{}, true},
		{"a test before or after sorting", one(&Sort{Keys: []SortKey{{Value: F("n")}}}, keep(a)), one(keep(a), &Sort{Keys: []SortKey{{Value: F("n")}}}), Loose{}, true},
		{"two tests in one step, one of which can stand earlier", one(assign("y", lower(F("x"))), keep(AndOf(eq("y", "a"), b))),
			one(keep(b), assign("y", lower(F("x"))), keep(eq("y", "a"))), Loose{}, true},
		{"not at least 12 with the field there, or less than 12", one(keep(&Not{X: num("n", "ge", "12"), Strict: true})), one(keep(num("n", "lt", "12"))), Loose{}, true},
		{"one row per key on the other side of a join, with or without its rows that have no key",
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a), &Dedup{Keys: []Expr{F("j")}, KeepMissing: true})}),
			one(&Join{Kind: JoinInner, FirstMatch: true, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a))}), Loose{}, true},

		{"a key that has a value in every row needs no fill", one(has, distinct(true, k, j)), one(has, fill("k", ""), distinct(false, k, j)), Loose{}, true},
		{"a count that is computed and then dropped", one(by(false, k), drop("n")), one(distinct(false, k)), Loose{}, true},
		{"a count that is computed, dropped after a test of something else", one(by(false, k), keep(eq("k", "a")), drop("n")),
			one(distinct(false, k), keep(eq("k", "a"))), Loose{}, true},
		{"a list of all the columns an aggregation gives", one(by(false, k, j), columns(Col{Name: "n"}, Col{Name: "j"}, Col{Name: "k"})), one(by(false, k, j)), Loose{}, true},
		{"a list of the keys of an aggregation only", one(by(false, k), columns(Col{Name: "k"})), one(distinct(false, k)), Loose{}, true},
		{"every column with some of them first", one(columns(Col{Name: "x"}, Col{Name: "n"}, Col{Name: "*", Glob: true})),
			one(&Project{Mode: Reorder, Cols: []Col{{Name: "x"}, {Name: "n"}}}), Loose{}, true},
		{"the latest row of every key, as an aggregation or as the first row in time order",
			one(latest(false)), one(sortBy(&EventTime{}, true, NullsDefault), &Dedup{Keys: []Expr{F("k")}}), Loose{}, true},
		{"the latest row of every key and of the rows without one",
			one(latest(true)), one(fill("k", ""), sortBy(&EventTime{}, true, NullsLast), &Dedup{Keys: []Expr{F("k")}}), Loose{}, true},
		{"a place for the rows without a sort key that every row has", one(keep(b), sortBy(F("n"), false, NullsFirst)), one(keep(b), sortBy(F("n"), false, NullsLast)), Loose{}, true},

		{"a computed key with a test that it has a value, in a language that drops the rows without one",
			one(assign("c", lower(F("x"))), keep(&Not{X: empty("c")}), by(false, Key{Name: "c"})), one(by(false, computed)), Loose{}, true},
		{"a key that is a time written as text always has a value",
			one(keep(&Not{X: empty("k")}), by(true, k, Key{Name: "d", Value: call(FnFormatTime, &EventTime{}, Str("%Y"))})),
			one(by(false, k, Key{Name: "d", Value: call(FnFormatTime, &EventTime{}, Str("%Y"))})), Loose{}, true},
		{"a date and a time of day, in one letter or spelled out", one(assign("d", call(FnFormatTime, &EventTime{}, Str("%F %T")))),
			one(assign("d", call(FnFormatTime, &EventTime{}, Str("%Y-%m-%d %H:%M:%S")))), Loose{}, true},
		{"the start of the hour is the time in buckets of an hour", one(assign("h", call(FnStartOfHour, F("t")))), one(assign("h", call(FnBin, F("t"), span("1h")))), Loose{}, true},
		{"the start of the day is the time in buckets of a day", one(assign("h", call(FnStartOfDay, F("t")))), one(assign("h", call(FnBin, F("t"), span("1d")))), Loose{}, true},
		{"rounded down is in buckets of one", one(assign("h", call(FnFloor, F("n")))), one(assign("h", call(FnBin, F("n"), &Lit{Kind: Int, Text: "1"}))), Loose{}, true},
		{"the median is the 50th percentile", one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggMedian, Native: "median", Args: []Expr{F("n")}}}}),
			one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggPercentile, Native: "percentile", Args: []Expr{F("n"), &Lit{Kind: Int, Text: "50"}}}}}), Loose{}, true},

		{"a negation for rows that have the field, beside a test that holds only for such rows",
			one(keep(AndOf(a, &Not{X: text(Contains, "x", "b", false), Strict: true}))), one(keep(AndOf(a, &Not{X: text(Contains, "x", "b", false)}))), Loose{}, true},
		{"a negation for rows that have the field, after a step that tests it",
			one(keep(a), assign("p", F("n")), keep(&Not{X: text(Contains, "x", "b", false), Strict: true})),
			one(keep(a), assign("p", F("n")), keep(&Not{X: text(Contains, "x", "b", false)})), Loose{}, true},

		{"a test that the field is not empty, inside an alternative, under a test that holds only for a field with text",
			one(keep(AndOf(a, OrOf(AndOf(&Not{X: text(Contains, "x", "b", false)}, &Not{X: empty("x")}), eq("p", "c"))))),
			one(keep(AndOf(a, OrOf(&Not{X: text(Contains, "x", "b", false)}, eq("p", "c"))))), Loose{}, true},
		{"a negation for rows that have the field, beside alternatives that all need the field",
			one(keep(AndOf(OrOf(text(Contains, "x", "a", false), text(Prefix, "x", "b", false)), &Not{X: text(Suffix, "x", "c", false), Strict: true}))),
			one(keep(AndOf(OrOf(text(Contains, "x", "a", false), text(Prefix, "x", "b", false)), &Not{X: text(Suffix, "x", "c", false)}))), Loose{}, true},
		{"a negation for rows that have the field, as an alternative to a plain negation of the same field",
			one(keep(OrOf(&Not{X: text(Contains, "x", "a", false)}, &Not{X: text(Suffix, "x", "c", false), Strict: true}))),
			one(keep(OrOf(&Not{X: text(Contains, "x", "a", false)}, &Not{X: text(Suffix, "x", "c", false)}))), Loose{}, true},

		{"two flag groups or one", one(rx(`(?i)(?s)^.:\\Users\\.*$`, false, false)), one(rx(`(?is)^.:\\Users\\.*$`, false, false)), Loose{}, true},
		{"a wildcard pattern with one-character marks, as an expression", one(rx(`(?i)(?s)^.:\\Users\\.*\\AppData\\.*$`, false, false)),
			one(keep(&Match{Kind: Glob, X: F("p"), CI: true, Glob: []GlobTok{{One: true}, {Lit: `:\Users\`}, {Any: true}, {Lit: `\AppData\`}, {Any: true}}})), Loose{}, true},
		{"a term with an underscore that the expression escapes",
			one(keep(text(Term, "p", "asus_", false))), one(rx("(.*[^0-9A-Za-z])?asus\\_([^0-9A-Za-z].*)?", false, true)), Loose{}, true},
		{"a negation for rows that have the field, or a plain one beside a test that the field has a value",
			one(keep(&Not{X: a, Strict: true})), one(keep(AndOf(&Not{X: a}, &Not{X: &IsNull{X: F("x")}}))), Loose{}, true},
		{"a test that the field has a value, beside a test that holds only for a field with one",
			one(keep(AndOf(text(Regex, "x", "a+", false), &Not{X: &IsNull{X: F("x")}}))), one(keep(text(Regex, "x", "a+", false))), Loose{}, true},
		{"a test that the field has a value, beside a negation for rows that have the field",
			one(keep(AndOf(&Not{X: &IsNull{X: F("x")}}, &Not{X: a, Strict: true}))), one(keep(&Not{X: a, Strict: true})), Loose{}, true},
		{"true as a value or as the text of one", one(keep(isTrue("flag", "true"))), one(keep(eq("flag", "true"))), Loose{}, true},
		{"a join on two names, or on one after the other side is given that name",
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a))}),
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(keep(a), assign("k", F("j")))}), Loose{}, true},
		{"one or zero for a test, compared with zero, is the test negated",
			one(keep(&Cmp{Op: Eq, L: call(FnIf, a, &Lit{Kind: Int, Text: "1"}, &Lit{Kind: Int, Text: "0"}), R: &Lit{Kind: Int, Text: "0"}})), one(keep(&Not{X: a})), Loose{}, true},
		{"one or zero for a test, compared with one, is the test",
			one(keep(&Cmp{Op: Eq, L: call(FnIf, a, &Lit{Kind: Int, Text: "1"}, &Lit{Kind: Int, Text: "0"}), R: &Lit{Kind: Int, Text: "1"}})), one(keep(a)), Loose{}, true},
		{"a test without letter case of the value in lower case", one(keep(&Match{Kind: Suffix, X: lower(F("x")), Pattern: Str(".vbs"), CI: true})),
			one(keep(text(Suffix, "x", ".VBS", true))), Loose{}, true},
		{"a time span or its number of seconds", one(keep(&Cmp{Op: Le, L: &Arith{Op: "-", L: F("end"), R: F("start")}, R: span("5m")})),
			one(keep(&Cmp{Op: Le, L: &Arith{Op: "-", L: F("end"), R: F("start")}, R: &Lit{Kind: Int, Text: "300"}})), Loose{}, true},
		{"the one column of a list from another query, under its own name or another",
			one(keep(&InQuery{X: F("p"), Sub: bare(keep(a), distinct(false, Key{Name: "x"}))})),
			one(keep(&InQuery{X: F("p"), Sub: bare(keep(a), distinct(false, Key{Name: "x"}), &Project{Mode: Rename, Cols: []Col{{Name: "p", From: F("x")}}})})), Loose{}, true},
		{"a group in an expression that only tests, with or without a number", one(rx(`cmd (/c|/r) x+`, false, false)), one(rx(`cmd (?:/c|/r) x+`, false, false)), Loose{}, true},
		{"a negation for rows that have the field, of a list with empty text: the field has text and is none of the rest",
			one(keep(&Not{X: &In{X: F("x"), Items: []Expr{Str(""), Str("-")}, CI: true}, Strict: true})),
			one(keep(AndOf(&Not{X: empty("x")}, &Not{X: &Cmp{Op: Eq, L: F("x"), R: Str("-"), CI: true}, Strict: true}))), Loose{}, true},
		{"plain negations inside alternatives, or ones for rows that have the field, beside such a negation of the same field",
			one(keep(AndOf(&Not{X: a, Strict: true}, OrOf(&Not{X: text(Contains, "x", "b", false)}, &Not{X: text(Contains, "x", "c", false)})))),
			one(keep(AndOf(&Not{X: a, Strict: true}, OrOf(&Not{X: text(Contains, "x", "b", false), Strict: true}, &Not{X: text(Contains, "x", "c", false), Strict: true})))), Loose{}, true},
		{"a field that has text, beside a negation for rows that have the field or a plain one",
			one(keep(AndOf(&Not{X: empty("x")}, &Not{X: a, Strict: true}))), one(keep(AndOf(&Not{X: empty("x")}, &Not{X: a}))), Loose{}, true},
		{"empty text compared with or without letter case", one(keep(&Cmp{Op: Eq, L: F("x"), R: Str(""), CI: true})), one(keep(eq("x", ""))), Loose{}, true},
		{"text without letters, looked for with or without letter case", one(keep(text(Contains, "x", "12-3", true))), one(keep(text(Contains, "x", "12-3", false))), Loose{}, true},
		{"a list without letter case that has an item without letters, or that item compared apart",
			one(keep(&In{X: F("x"), Items: []Expr{Str("0x1"), Str("1")}, CI: true})),
			one(keep(OrOf(eq("x", "1"), &Cmp{Op: Eq, L: F("x"), R: Str("0X1"), CI: true}))), Loose{}, true},
		{"none of such a list, for rows that have the field, or the two negations apart",
			one(keep(&Not{X: &In{X: F("x"), Items: []Expr{Str("0x1"), Str("1")}, CI: true}, Strict: true})),
			one(keep(AndOf(&Not{X: eq("x", "1"), Strict: true}, &Not{X: &Cmp{Op: Eq, L: F("x"), R: Str("0x1"), CI: true}, Strict: true}))), Loose{}, true},
		{"two fields compared without letter case, or their values in lower case",
			one(keep(&Cmp{Op: Eq, L: F("p"), R: F("x"), CI: true})), one(keep(&Cmp{Op: Eq, L: lower(F("p")), R: lower(F("x"))})), Loose{}, true},
		{"alternatives anywhere in the value, or a group of them with anything around it for the whole value",
			one(rx(`467a|468b`, false, false)), one(rx(`.*(467a|468b).*`, false, true)), Loose{}, true},
		{"a time written with one digit for the month or with two",
			one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-5-1"}})), one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-05-01"}})), Loose{}, true},
		{"a day, or its first moment",
			one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-05-01"}})), one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-05-01T00:00:00Z"}})), Loose{}, true},
		{"as few as possible or as many as possible, in an expression that only tests",
			one(rx(`a\s+?-f.*?x{2,}?`, false, false)), one(rx(`a\s+-f.*x{2,}`, false, false)), Loose{}, true},
		{"an expression laid out with spaces and remarks, or the same without them",
			one(rx("(?x)\ncmd (?:\\.exe)?   # the program\n.* /(?:c|k)      # the switch\n[ #]x\\ y", false, false)), one(rx(`cmd(?:\.exe)?.*/(?:c|k)[ #]x\ y`, false, false)), Loose{}, true},
		{"a test of the text of a field already says that the field has a value",
			one(keep(OrOf(&IsNull{X: F("x")}, &Not{X: &Cmp{Op: Eq, L: call(FnToString, F("x")), R: Str("[]")}}))),
			one(keep(&Not{X: &Cmp{Op: Eq, L: call(FnToString, F("x")), R: Str("[]")}})), Loose{}, true},
		{"a backslash before an angle bracket, or none", one(rx(`a\<b\>c+`, false, false)), one(rx(`a<b>c+`, false, false)), Loose{}, true},
		{"the letter-case flag as a group around everything", one(rx(`(?i:ab+c|d)`, false, false)), one(rx(`ab+c|d`, true, false)), Loose{}, true},
		{"alternatives each fixed at both ends, or the group of them fixed",
			one(rx(`(?:^a+$)|(?:^b+$)|(?:^c{4}$)`, false, false)), one(rx(`^(?:a+|b+|c{4})$`, false, false)), Loose{}, true},
		{"a line break as an escape or as the character", one(rx("a\\nb+\\tc", false, false)), one(rx("a\nb+\tc", false, false)), Loose{}, true},
		{"a term with a line break in it, or the expression for it",
			one(keep(text(Term, "p", "nt\nds", true))), one(rx("(?i)(^|[^0-9A-Za-z])nt\\nds($|[^0-9A-Za-z])", false, false)), Loose{}, true},
		{"an expression that needs a character already says that the field has text",
			one(keep(AndOf(&Not{X: empty("p")}, &Match{Kind: Regex, X: F("p"), Pattern: Str(`ab+\d`)}))), one(rx(`ab+\d`, false, false)), Loose{}, true},
		{"a place for the rows without a sort key that is a count",
			one(named("n", AggCount), sortBy(F("n"), true, NullsLast)), one(named("n", AggCount), sortBy(F("n"), true, NullsDefault)), Loose{}, true},
		{"a place for the rows without a sort key that is a count of different values",
			one(named("n", AggDCount, F("u")), sortBy(F("n"), false, NullsFirst)), one(named("n", AggDCount, F("u")), sortBy(F("n"), false, NullsDefault)), Loose{}, true},
		{"one address, or the block that holds only it",
			one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("::1")})), one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("::1/128")})), Loose{}, true},
		{"one address of four numbers, or the block that holds only it",
			one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("127.0.0.1")})), one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("127.0.0.1/32")})), Loose{}, true},
		{"a plain negation beside one for the rows that have the field, or both for those rows",
			one(keep(AndOf(&Not{X: text(Suffix, "x", "$", false)}, &Not{X: text(Contains, "x", "fw", true), Strict: true}))),
			one(keep(AndOf(&Not{X: text(Suffix, "x", "$", false), Strict: true}, &Not{X: text(Contains, "x", "fw", true), Strict: true}))), Loose{}, true},
		{"an angle bracket with a backslash in the dialect where a bare one opens a range of numbers, and a bare one elsewhere",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a\<1-9\>`), Full: true, Flavor: EQL})), one(rx(`a<1-9>`, false, true)), Loose{}, true},
		{"the whole row with the greatest value of all rows, or the rows by that value and the first one",
			one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), &Star{}}}}}),
			one(sortBy(F("v"), true, NullsLast), &Limit{N: "1"}), Loose{}, true},
		{"some fields of the row with the greatest value for every key, or the first row of each key and those columns",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), F("a"), F("b")}}}}),
			one(sortBy(F("v"), true, NullsLast), &Dedup{Keys: []Expr{F("k")}}, columns(Col{Name: "k"}, Col{Name: "v"}, Col{Name: "a"}, Col{Name: "b"})), Loose{}, true},
		{"rows looked up in a query, or joined with it and the rows without a match kept",
			one(&Lookup{Right: bare(keep(a)), Keys: on}), one(&Join{Kind: JoinLeftOuter, Keys: on, Right: bare(keep(a))}), Loose{}, true},
		{"the whole row with the greatest value for a computed key, or the key assigned and the first row of each key",
			one(&Aggregate{Keys: []Key{computed, k}, Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), &Star{}}}}}),
			one(assign("c", lower(F("x"))), sortBy(F("v"), true, NullsLast), &Dedup{Keys: []Expr{F("c"), F("k")}}), Loose{}, true},
		{"the text of the whole match, or of a group around the whole expression",
			one(assign("d", call(FnExtract, F("x"), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F("x"), Str(`(ab+c)`), one3))), Loose{}, true},
		{"the text of the whole match by a call, or a step with one named group around the whole expression",
			one(assign("d", call(FnExtract, F("x"), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(&Extract{From: F("x"), Regex: `(?<d>ab+c)`, Names: []string{"d"}}), Loose{}, true},
		{"text taken from the text of the event, or from the field written in its place",
			one(assign("d", call(FnExtract, &AnyField{}, Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F(RawName), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))), Loose{EventText: true}, true},
		{"a test of the text of the event, or of the field written in its place",
			one(keep(&Match{Kind: Regex, X: &AnyField{}, Pattern: Str(`ab+c`)})),
			one(keep(&Match{Kind: Regex, X: F(RawName), Pattern: Str(`ab+c`)})), Loose{EventText: true}, true},
		{"a test as a value, or the text \"true\" where it holds and \"false\" where not",
			one(assign("b", a)), one(assign("b", call(FnIf, a, Str("true"), Str("false")))), Loose{}, true},
		{"a test as a value, or the truth value where it holds and the other where not",
			one(assign("b", a)), one(assign("b", call(FnIf, a, boolean(true), boolean(false)))), Loose{}, true},
		{"a test, or the text of its truth compared with \"true\"",
			one(keep(a)), one(keep(&Cmp{Op: Eq, L: call(FnIf, a, Str("true"), Str("false")), R: Str("true")})), Loose{}, true},
		{"the negation of a test, or the text of its truth compared with \"false\"",
			one(keep(&Not{X: a})), one(keep(&Cmp{Op: Eq, L: call(FnIf, a, Str("true"), Str("false")), R: Str("false")})), Loose{}, true},
		{"a negated test of the text of the event: every event has its text",
			one(keep(&Not{X: &Match{Kind: Contains, X: &AnyField{}, Pattern: Str("x")}})),
			one(keep(&Not{X: &Match{Kind: Contains, X: &AnyField{}, Pattern: Str("x")}, Strict: true})), Loose{}, true},
		{"the length of a field that is there is not above a number, or it is at most the number",
			one(keep(&Not{X: &Cmp{Op: Gt, L: call(FnLen, F("f")), R: &Lit{Kind: Int, Text: "30"}}, Strict: true})), one(keep(&Cmp{Op: Le, L: call(FnLen, F("f")), R: &Lit{Kind: Int, Text: "30"}})), Loose{}, true},
		{"alternatives each in a group with a number and fixed at both ends, or the group of them fixed",
			one(keep(&Match{Kind: Regex, X: F("x"), Pattern: Str(`(^a{4}$)|(^b{8}$)`)})),
			one(keep(&Match{Kind: Regex, X: F("x"), Pattern: Str(`^(?:a{4}|b{8})$`)})), Loose{}, true},
		{"a character by its number to the base sixteen, or the character",
			one(rx(`a\x22b+`, false, false)), one(rx(`a"b+`, false, false)), Loose{}, true},
		{"characters by their numbers in braces or with four digits, or the characters",
			one(rx(`[\x{4e00}-\x{9fff}]+\u00e9`, false, false)), one(rx(`[一-鿿]+é`, false, false)), Loose{}, true},
		{"a full stop by its number, or the full stop with a backslash",
			one(rx(`a\x2eb+`, false, false)), one(rx(`a\.b+`, false, false)), Loose{}, true},
		{"a key filled once, for two steps that group by it",
			one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, by(true, k)),
			one(fill("k", ""), &Dedup{Keys: []Expr{F("k")}}, by(false, k)), Loose{}, true},
		{"a key filled once, a list in another field taken apart, and the next grouping",
			one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, &Expand{Field: "tags"}, by(true, k)),
			one(fill("k", ""), &Dedup{Keys: []Expr{F("k")}}, &Expand{Field: "tags"}, by(false, k)), Loose{}, true},
		{"a computed key filled once, for two steps that group by it",
			one(assign("k", lower(F("x"))), by(true, k), distinct(true, k, Key{Name: "n"})),
			one(assign("k", lower(F("x"))), fill("k", ""), by(false, k), distinct(false, k, Key{Name: "n"})), Loose{}, true},
		{"one row for every key before a join that needs a match: the rows without the key kept or not",
			one(&Dedup{Keys: []Expr{F("k")}}, join(JoinInner)), one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, join(JoinInner)), Loose{}, true},
		{"a key filled once, for one row for every key and a join that needs a match",
			one(by(true, k), &Dedup{Keys: []Expr{F("k")}}, join(JoinInner)),
			one(fill("k", ""), by(false, k), &Dedup{Keys: []Expr{F("k")}}, join(JoinInner)), Loose{}, true},
		{"a key filled once, and the latest time of each group as a key of the next grouping",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "last", Fn: AggMax, Native: "max", Args: []Expr{&EventTime{}}}}, KeepMissing: true}, by(true, k, Key{Name: "last"})),
			one(fill("k", ""), &Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "last", Fn: AggMax, Native: "max", Args: []Expr{&EventTime{}}}}}, by(false, k, Key{Name: "last"})), Loose{}, true},
		{"every match of an expression that is plain text replaced, and that text replaced",
			one(assign("v", call(FnReplaceRe, F("x"), Str(`https://a\.b`), Str("")))), one(assign("v", call(FnReplace, F("x"), Str("https://a.b"), Str("")))), Loose{}, true},
		{"an expression that is a backslash and a digit as plain text",
			one(assign("v", call(FnReplaceRe, F("x"), Str(`\\1`), Str("-")))), one(assign("v", call(FnReplace, F("x"), Str(`\1`), Str("-")))), Loose{}, true},
		{"a backslash in the new text of an expression, written twice there",
			one(assign("v", call(FnReplaceRe, F("x"), Str("abc"), Str(`a\\b`)))), one(assign("v", call(FnReplace, F("x"), Str("abc"), Str(`a\b`)))), Loose{}, true},
		{"whole numbers added, multiplied and subtracted, and the result",
			one(when(Ge, &EventTime{}, ago("1h")), assign("v", &Arith{Op: "-", L: &Arith{Op: "*", L: &Lit{Kind: Int, Text: "2"}, R: &Lit{Kind: Int, Text: "60"}}, R: &Lit{Kind: Int, Text: "20"}})),
			one(when(Ge, &EventTime{}, ago("1h")), assign("v", &Lit{Kind: Int, Text: "100"})), Loose{}, true},
		{"two spans added, and the span that long",
			one(when(Ge, &EventTime{}, call(FnAgo, &Arith{Op: "+", L: span("1h"), R: span("30s")}))), one(when(Ge, &EventTime{}, ago("3630s"))), Loose{}, true},
		{"one piece joined, and the piece as text",
			one(assign("v", call(FnConcat, call(FnSubstr, F("x"), &Lit{Kind: Int, Text: "0"}, &Lit{Kind: Int, Text: "2"})))),
			one(assign("v", call(FnSubstr, F("x"), &Lit{Kind: Int, Text: "0"}, &Lit{Kind: Int, Text: "2"}))), Loose{}, true},
		{"one field joined, and the field as text",
			one(assign("v", call(FnConcat, F("x")))), one(assign("v", call(FnToString, F("x")))), Loose{}, true},
		{"a whole number to the base sixteen",
			one(keep(&Cmp{Op: Eq, L: F("n"), R: &Lit{Kind: Int, Text: "0x0010"}})), one(keep(num("n", "eq", "16"))), Loose{}, true},
		{"the value of the first row where the query asks for the value of any row",
			one(named("v", AggAny, F("x"))), one(named("v", AggFirst, F("x"))), Loose{AnyRow: true}, true},
		{"a list without letter case of a text and a number, or the number plain and the text without letter case",
			one(keep(&In{X: F("x"), Items: []Expr{Str("DWORD (0x0)"), one3}, CI: true})),
			one(keep(OrOf(&Cmp{Op: Eq, L: F("x"), R: one3}, &Cmp{Op: Eq, L: F("x"), R: Str("dword (0x0)"), CI: true}))), Loose{}, true},
		{"a number compared with or without letter case",
			one(keep(&Cmp{Op: Eq, L: F("x"), R: one3, CI: true})), one(keep(&Cmp{Op: Eq, L: F("x"), R: one3})), Loose{}, true},
		{"an at sign with a backslash in the dialect where a bare one is any text, and a bare one elsewhere",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a+\@b`), Full: true, Flavor: EQL})), one(rx(`a+@b`, false, true)), Loose{}, true},
		{"a bare at sign in the dialect where it is any text and elsewhere, the dialect declared",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a+@b`), Full: true, Flavor: EQL})), one(rx(`a+@b`, false, true)), Loose{Dialect: true}, true},
		{"an at sign inside a set of characters, in either dialect",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a+[@#]b`), Full: true, Flavor: EQL})), one(rx(`a+[@#]b`, false, true)), Loose{}, true},
		{"an ampersand with or without a backslash before it", one(rx(`a+\&\&b`, false, false)), one(rx(`a+&&b`, false, false)), Loose{}, true},

		// 14. Two queries.
		{"a negation for rows that have the field, or a plain one beside a test of another field's value",
			one(keep(&Not{X: a, Strict: true})), one(keep(AndOf(&Not{X: a}, &Not{X: &IsNull{X: F("p")}}))), Loose{}, false},
		{"two negations for rows that have the field, or two plain ones",
			one(keep(AndOf(&Not{X: a, Strict: true}, &Not{X: text(Contains, "x", "b", false), Strict: true}))),
			one(keep(AndOf(&Not{X: a}, &Not{X: text(Contains, "x", "b", false)}))), Loose{}, false},
		{"a test that the field has text, beside a test that holds for empty text too",
			one(keep(AndOf(text(Regex, "x", "a*", false), &Not{X: empty("x")}))), one(keep(text(Regex, "x", "a*", false))), Loose{}, false},
		{"a test that another field has a value, beside a negation for rows that have the field",
			one(keep(AndOf(&Not{X: &IsNull{X: F("p")}}, &Not{X: a, Strict: true}))), one(keep(&Not{X: a, Strict: true})), Loose{}, false},
		{"a negation for rows that have the field, of a list with empty text or without it",
			one(keep(&Not{X: &In{X: F("x"), Items: []Expr{Str(""), Str("-")}, CI: true}, Strict: true})),
			one(keep(&Not{X: &Cmp{Op: Eq, L: F("x"), R: Str("-"), CI: true}, Strict: true})), Loose{}, false},
		{"plain negations as alternatives, or ones for rows that have the field, nothing beside them",
			one(keep(OrOf(&Not{X: text(Contains, "x", "b", false)}, &Not{X: text(Contains, "x", "c", false)}))),
			one(keep(OrOf(&Not{X: text(Contains, "x", "b", false), Strict: true}, &Not{X: text(Contains, "x", "c", false), Strict: true}))), Loose{}, false},
		{"plain negations inside alternatives, or ones for rows that have the field, beside such a negation of another field",
			one(keep(AndOf(&Not{X: eq("p", "a"), Strict: true}, OrOf(&Not{X: text(Contains, "x", "b", false)}, &Not{X: text(Contains, "x", "c", false)})))),
			one(keep(AndOf(&Not{X: eq("p", "a"), Strict: true}, OrOf(&Not{X: text(Contains, "x", "b", false), Strict: true}, &Not{X: text(Contains, "x", "c", false), Strict: true})))), Loose{}, false},
		{"text with a letter, looked for with or without letter case", one(keep(text(Contains, "x", "a-3", true))), one(keep(text(Contains, "x", "a-3", false))), Loose{}, false},
		{"a list with or without letter case, one item without letters",
			one(keep(&In{X: F("x"), Items: []Expr{Str("0x1"), Str("1")}, CI: true})),
			one(keep(&In{X: F("x"), Items: []Expr{Str("0x1"), Str("1")}})), Loose{}, false},
		{"two fields compared with or without letter case",
			one(keep(&Cmp{Op: Eq, L: F("p"), R: F("x"), CI: true})), one(keep(&Cmp{Op: Eq, L: F("p"), R: F("x")})), Loose{}, false},
		{"two fields compared without letter case, or one of them in lower case",
			one(keep(&Cmp{Op: Eq, L: F("p"), R: F("x"), CI: true})), one(keep(&Cmp{Op: Eq, L: lower(F("p")), R: F("x")})), Loose{}, false},
		{"alternatives, or a group of them before more text",
			one(rx(`467a|468b`, false, false)), one(rx(`(467a|468b)c`, false, false)), Loose{}, false},
		{"the first of May or the fifth of January",
			one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-5-1"}})), one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-01-05"}})), Loose{}, false},
		{"a day, or a later moment of it",
			one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-05-01"}})), one(keep(&Cmp{Op: Ge, L: F("t"), R: &Lit{Kind: Time, Text: "2024-05-01T00:00:01Z"}})), Loose{}, false},
		{"one or more, or none or more", one(rx(`a\s+?-f`, false, false)), one(rx(`a\s*-f`, false, false)), Loose{}, false},
		{"a question mark after a character that may be missing, or after a quantifier",
			one(rx(`ab??c`, false, false)), one(rx(`abc`, false, false)), Loose{}, false},
		{"an expression laid out with spaces, or one in which the spaces count",
			one(rx("(?x)cmd x", false, false)), one(rx(`cmd x`, false, false)), Loose{}, false},
		{"a test of another field's text beside a test that the field has no value",
			one(keep(OrOf(&IsNull{X: F("p")}, &Not{X: &Cmp{Op: Eq, L: call(FnToString, F("x")), R: Str("[]")}}))),
			one(keep(&Not{X: &Cmp{Op: Eq, L: call(FnToString, F("x")), R: Str("[]")}})), Loose{}, false},
		{"an angle bracket in the dialect where it opens a range of numbers, and one elsewhere",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a<1-9>`), Full: true, Flavor: EQL})), one(rx(`a<1-9>`, false, true)), Loose{}, false},
		{"the letter-case flag for a part only", one(rx(`(?i:ab+)c`, false, false)), one(rx(`ab+c`, true, false)), Loose{}, false},
		{"alternatives of which one is open at the start", one(rx(`(?:^a+$)|(?:b+$)`, false, false)), one(rx(`^(?:a+|b+)$`, false, false)), Loose{}, false},
		{"a backslash and n in the dialect where it is the letter, and a line break elsewhere",
			one(rx("a\\nb+", false, true)), one(rx("^a\\nb+$", false, false)), Loose{}, false},
		{"an expression that also takes empty text, beside a test for text",
			one(keep(AndOf(&Not{X: empty("p")}, &Match{Kind: Regex, X: F("p"), Pattern: Str(`a*`)}))), one(rx(`a*`, false, false)), Loose{}, false},
		{"a place for the rows without a sort key that is a sum",
			one(named("n", AggSum, F("u")), sortBy(F("n"), true, NullsLast)), one(named("n", AggSum, F("u")), sortBy(F("n"), true, NullsFirst)), Loose{}, false},
		{"a place for the rows without a sort key that was a count and is set again",
			one(named("n", AggCount), assign("n", F("y")), sortBy(F("n"), true, NullsLast)),
			one(named("n", AggCount), assign("n", F("y")), sortBy(F("n"), true, NullsFirst)), Loose{}, false},
		{"one address, or a block around it",
			one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("127.0.0.1")})), one(keep(&Match{Kind: CIDR, X: F("ip"), Pattern: Str("127.0.0.1/8")})), Loose{}, false},
		{"a plain negation beside one for the rows that have another field",
			one(keep(AndOf(&Not{X: text(Suffix, "x", "$", false)}, &Not{X: text(Contains, "y", "fw", true), Strict: true}))),
			one(keep(AndOf(&Not{X: text(Suffix, "x", "$", false), Strict: true}, &Not{X: text(Contains, "y", "fw", true), Strict: true}))), Loose{}, false},
		{"the whole row with the greatest value of all rows, and the first row by the smallest",
			one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), &Star{}}}}}),
			one(sortBy(F("v"), false, NullsLast), &Limit{N: "1"}), Loose{}, false},
		{"some fields of the row with the greatest value, and the whole first row of each key",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), F("a"), F("b")}}}}),
			one(sortBy(F("v"), true, NullsLast), &Dedup{Keys: []Expr{F("k")}}), Loose{}, false},
		{"some fields of the row with the greatest value under another name, and the columns by their own names",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "w", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), F("a")}}}}),
			one(sortBy(F("v"), true, NullsLast), &Dedup{Keys: []Expr{F("k")}}, columns(Col{Name: "k"}, Col{Name: "v"}, Col{Name: "a"})), Loose{}, false},
		{"rows looked up in a query, or joined with it and the rows without a match left out",
			one(&Lookup{Right: bare(keep(a)), Keys: on}), one(&Join{Kind: JoinInner, Keys: on, Right: bare(keep(a))}), Loose{}, false},
		{"a lookup that takes one column of a query, or all of them",
			one(&Lookup{Right: bare(keep(a)), Keys: on, Out: []Col{{Name: "host"}}}), one(&Lookup{Right: bare(keep(a)), Keys: on}), Loose{}, false},
		{"rows looked up in a query, or joined with the first match only",
			one(&Lookup{Right: bare(keep(a)), Keys: on}), one(&Join{Kind: JoinLeftOuter, Keys: on, Right: bare(keep(a)), FirstMatch: true}), Loose{}, false},
		{"the whole row with the greatest value for a computed key, the key assigned another way",
			one(&Aggregate{Keys: []Key{computed, k}, Aggs: []Agg{{Name: "v", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("v"), &Star{}}}}}),
			one(assign("c", call(FnUpper, F("x"))), sortBy(F("v"), true, NullsLast), &Dedup{Keys: []Expr{F("c"), F("k")}}), Loose{}, false},
		{"the whole row with the greatest value of the computed key itself: the key is not assigned before the value is read",
			one(&Aggregate{Keys: []Key{computed, k}, Aggs: []Agg{{Name: "c", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("c"), &Star{}}}}}),
			one(assign("c", lower(F("x"))), sortBy(F("c"), true, NullsLast), &Dedup{Keys: []Expr{F("c"), F("k")}}), Loose{}, false},
		{"the text of a group around a part of the expression, and of the whole match",
			one(assign("d", call(FnExtract, F("x"), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F("x"), Str(`(ab+)c`), one3))), Loose{}, false},
		{"the text of the first of two groups, and of the whole match",
			one(assign("d", call(FnExtract, F("x"), Str(`a+)(b+`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F("x"), Str(`(a+)(b+)`), one3))), Loose{}, false},
		{"the text of the whole match by a call, and a step with a named group around a part",
			one(assign("d", call(FnExtract, F("x"), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(&Extract{From: F("x"), Regex: `(?<d>ab+)c`, Names: []string{"d"}}), Loose{}, false},
		{"text taken from the text of the event, and from a field of that name nobody declared",
			one(assign("d", call(FnExtract, &AnyField{}, Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F(RawName), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))), Loose{}, false},
		{"text taken from the text of the event, and from another field",
			one(assign("d", call(FnExtract, &AnyField{}, Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))),
			one(assign("d", call(FnExtract, F("message"), Str(`ab+c`), &Lit{Kind: Int, Text: "0"}))), Loose{EventText: true}, false},
		{"a test as a value, and two other texts for it",
			one(assign("b", a)), one(assign("b", call(FnIf, a, Str("yes"), Str("no")))), Loose{}, false},
		{"a test as a value, and \"false\" where it holds",
			one(assign("b", a)), one(assign("b", call(FnIf, a, Str("false"), Str("true")))), Loose{}, false},
		{"a negated test of the text of the event or of a field, for every row and for the rows that have the field",
			one(keep(&Not{X: OrOf(&Match{Kind: Contains, X: &AnyField{}, Pattern: Str("x")}, eq("f", "y"))})),
			one(keep(&Not{X: OrOf(&Match{Kind: Contains, X: &AnyField{}, Pattern: Str("x")}, eq("f", "y")), Strict: true})), Loose{}, false},
		{"the length of a field is not above a number, also where the field is not there, and it is at most the number",
			one(keep(&Not{X: &Cmp{Op: Gt, L: call(FnLen, F("f")), R: &Lit{Kind: Int, Text: "30"}}})), one(keep(&Cmp{Op: Le, L: call(FnLen, F("f")), R: &Lit{Kind: Int, Text: "30"}})), Loose{}, false},
		{"a number read from a field that is there is not above a number, and it is at most the number: the text may hold no number",
			one(keep(&Not{X: &Cmp{Op: Gt, L: call(FnToNumber, F("f")), R: &Lit{Kind: Int, Text: "30"}}, Strict: true})),
			one(keep(&Cmp{Op: Le, L: call(FnToNumber, F("f")), R: &Lit{Kind: Int, Text: "30"}})), Loose{}, false},
		{"alternatives in groups, one of them read again later, and the group of them fixed",
			one(keep(&Match{Kind: Regex, X: F("x"), Pattern: Str(`(^a{4}\1$)|(^b{8}$)`)})),
			one(keep(&Match{Kind: Regex, X: F("x"), Pattern: Str(`^(?:a{4}\1|b{8})$`)})), Loose{}, false},
		{"a full stop by its number, and any character",
			one(rx(`a\x2eb+`, false, false)), one(rx(`a.b+`, false, false)), Loose{}, false},
		{"a backslash before x where it gives the letter x, and the character with that number",
			one(rx(`a\x41+`, false, true)), one(rx(`aA+`, false, true)), Loose{}, false},
		{"one row for every key before a join that keeps the rows without a match: the rows without the key kept or not",
			one(&Dedup{Keys: []Expr{F("k")}}, join(JoinLeftOuter)), one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, join(JoinLeftOuter)), Loose{}, false},
		{"one row for every value of another field before a join that needs a match: the rows without that field kept or not",
			one(&Dedup{Keys: []Expr{F("x")}}, join(JoinInner)), one(&Dedup{Keys: []Expr{F("x")}, KeepMissing: true}, join(JoinInner)), Loose{}, false},
		{"a key filled once, and given another value before the next grouping",
			one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, assign("k", F("other")), by(true, k)),
			one(fill("k", ""), &Dedup{Keys: []Expr{F("k")}}, assign("k", F("other")), by(false, k)), Loose{}, false},
		{"a key filled once, and the rows of another query before the next grouping",
			one(&Dedup{Keys: []Expr{F("k")}, KeepMissing: true}, &Union{Branches: []*Pipeline{bare(keep(a))}}, by(true, k)),
			one(fill("k", ""), &Dedup{Keys: []Expr{F("k")}}, &Union{Branches: []*Pipeline{bare(keep(a))}}, by(false, k)), Loose{}, false},
		{"a key filled once, and the greatest of a value that may be missing as a key of the next grouping",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "m", Fn: AggMax, Native: "max", Args: []Expr{F("v")}}}, KeepMissing: true}, by(true, Key{Name: "m"})),
			one(fill("k", ""), &Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "m", Fn: AggMax, Native: "max", Args: []Expr{F("v")}}}}, by(false, Key{Name: "m"})), Loose{}, false},
		{"an expression with a dot for any character, and the text with a dot",
			one(assign("v", call(FnReplaceRe, F("x"), Str("a.b"), Str("")))), one(assign("v", call(FnReplace, F("x"), Str("a.b"), Str("")))), Loose{}, false},
		{"an expression without letter case, and the text with it",
			one(assign("v", call(FnReplaceRe, F("x"), Str("(?i)abc"), Str("")))), one(assign("v", call(FnReplace, F("x"), Str("abc"), Str("")))), Loose{}, false},
		{"an expression for the start of the value only, and the text anywhere",
			one(assign("v", call(FnReplaceRe, F("x"), Str("^abc"), Str("")))), one(assign("v", call(FnReplace, F("x"), Str("abc"), Str("")))), Loose{}, false},
		{"a new text that names a group of the expression, and those characters as text",
			one(assign("v", call(FnReplaceRe, F("x"), Str("abc"), Str(`\1`)))), one(assign("v", call(FnReplace, F("x"), Str("abc"), Str(`\1`)))), Loose{}, false},
		{"an expression that matches the empty text, and the empty text replaced",
			one(assign("v", call(FnReplaceRe, F("x"), Str(""), Str("-")))), one(assign("v", call(FnReplace, F("x"), Str(""), Str("-")))), Loose{}, false},
		{"whole numbers divided, and the whole part of the result",
			one(assign("v", &Arith{Op: "/", L: &Lit{Kind: Int, Text: "7"}, R: &Lit{Kind: Int, Text: "2"}})), one(assign("v", &Lit{Kind: Int, Text: "3"})), Loose{}, false},
		{"a field and a number added, and another number",
			one(assign("v", &Arith{Op: "+", L: F("n"), R: &Lit{Kind: Int, Text: "1"}})), one(assign("v", &Lit{Kind: Int, Text: "1"})), Loose{}, false},
		{"one field joined, and the field itself",
			one(assign("v", call(FnConcat, F("x")))), one(assign("v", F("x"))), Loose{}, false},
		{"a whole number to the base sixteen, and its digits to the base ten",
			one(keep(&Cmp{Op: Eq, L: F("n"), R: &Lit{Kind: Int, Text: "0x0010"}})), one(keep(num("n", "eq", "10"))), Loose{}, false},
		{"the value of the first row where the query does not ask for any row",
			one(named("v", AggAny, F("x"))), one(named("v", AggFirst, F("x"))), Loose{}, false},
		{"a list without letter case of a text and a number, or both plain",
			one(keep(&In{X: F("x"), Items: []Expr{Str("DWORD (0x0)"), one3}, CI: true})),
			one(keep(OrOf(&Cmp{Op: Eq, L: F("x"), R: one3}, &Cmp{Op: Eq, L: F("x"), R: Str("dword (0x0)")}))), Loose{}, false},
		{"a bare at sign in the dialect where it is any text, and an at sign elsewhere",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a+@b`), Full: true, Flavor: EQL})), one(rx(`a+@b`, false, true)), Loose{}, false},
		{"a quoted run in the dialect that has quotes, and the quote characters elsewhere",
			one(keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(`a+"b.c"`), Full: true, Flavor: EQL})), one(rx(`a+"b.c"`, false, true)), Loose{}, false},
		{"true or false", one(keep(isTrue("flag", "true"))), one(keep(eq("flag", "false"))), Loose{}, false},
		{"a join on two names, or on one name on both sides",
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "j"}}, Right: bare(keep(a))}),
			one(&Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(keep(a))}), Loose{}, false},
		{"one or zero for a test, compared with two",
			one(keep(&Cmp{Op: Eq, L: call(FnIf, a, &Lit{Kind: Int, Text: "1"}, &Lit{Kind: Int, Text: "0"}), R: &Lit{Kind: Int, Text: "2"}})), one(keep(&Not{X: a})), Loose{}, false},
		{"a test with letter case of the value in lower case", one(keep(&Match{Kind: Suffix, X: lower(F("x")), Pattern: Str(".VBS")})),
			one(keep(text(Suffix, "x", ".VBS", true))), Loose{}, false},
		{"five minutes or five seconds", one(keep(&Cmp{Op: Le, L: F("d"), R: span("5m")})), one(keep(&Cmp{Op: Le, L: F("d"), R: &Lit{Kind: Int, Text: "5"}})), Loose{}, false},
		{"a list from another query, with or without a test in it",
			one(keep(&InQuery{X: F("p"), Sub: bare(keep(a), distinct(false, Key{Name: "x"}))})),
			one(keep(&InQuery{X: F("p"), Sub: bare(distinct(false, Key{Name: "x"}))})), Loose{}, false},
		{"a group that is referred to later, with or without a number", one(rx(`(a|b)x\1`, false, false)), one(rx(`(?:a|b)x\1`, false, false)), Loose{}, false},
		{"a negation for rows that have the field, beside alternatives of which one needs the field",
			one(keep(AndOf(OrOf(text(Contains, "x", "a", false), eq("p", "b")), &Not{X: text(Suffix, "x", "c", false), Strict: true}))),
			one(keep(AndOf(OrOf(text(Contains, "x", "a", false), eq("p", "b")), &Not{X: text(Suffix, "x", "c", false)}))), Loose{}, false},
		{"a test that another field is empty, as an alternative to a negation",
			one(keep(OrOf(&Not{X: text(Contains, "x", "a", false)}, empty("p")))), one(keep(&Not{X: text(Contains, "x", "a", false)})), Loose{}, false},
		{"a negation with or without the rows that lack the field, beside a test of another field",
			one(keep(AndOf(a, &Not{X: text(Contains, "p", "b", false), Strict: true}))), one(keep(AndOf(a, &Not{X: text(Contains, "p", "b", false)}))), Loose{}, false},
		{"a negation with or without the rows that lack the field, as an alternative to a test of it",
			one(keep(OrOf(a, &Not{X: text(Contains, "x", "b", false), Strict: true}))), one(keep(OrOf(a, &Not{X: text(Contains, "x", "b", false)}))), Loose{}, false},
		{"a computed key that a test reads before the grouping", one(assign("c", lower(F("x"))), keep(eq("c", "a")), by(false, Key{Name: "c"})), one(by(false, computed)), Loose{}, false},
		{"a key that is a text taken out of a field may have no value",
			one(keep(&Not{X: empty("k")}), by(true, k, Key{Name: "d", Value: call(FnExtract, F("x"), Str("a(b+)"), &Lit{Kind: Int, Text: "1"})})),
			one(by(false, k, Key{Name: "d", Value: call(FnExtract, F("x"), Str("a(b+)"), &Lit{Kind: Int, Text: "1"})})), Loose{}, false},
		{"the start of the hour or of the day", one(assign("h", call(FnStartOfHour, F("t")))), one(assign("h", call(FnBin, F("t"), span("1d")))), Loose{}, false},
		{"the median or the 95th percentile", one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggMedian, Native: "median", Args: []Expr{F("n")}}}}),
			one(&Aggregate{Aggs: []Agg{{Name: "v", Fn: AggPercentile, Native: "percentile", Args: []Expr{F("n"), &Lit{Kind: Int, Text: "95"}}}}}), Loose{}, false},
		{"a count under one name or another, where no note says so", one(named("Hits", AggCount)), one(named("count", AggCount)), Loose{}, false},
		{"equal to empty text, or no value, where a language keeps the two apart", one(keep(eq("x", ""))), one(keep(&IsNull{X: F("x")})), Loose{}, false},
		{"a key that may be missing is not filled", one(distinct(true, k, j)), one(fill("k", ""), distinct(false, k, j)), Loose{}, false},
		{"a count that a test reads before it is dropped", one(by(false, k), keep(num("n", "gt", "5")), drop("n")), one(distinct(false, k)), Loose{}, false},
		{"a key that is dropped after the aggregation", one(distinct(false, k, j), drop("j")), one(distinct(false, k)), Loose{}, false},
		{"a list that leaves a key out", one(by(false, k, j), columns(Col{Name: "k"}, Col{Name: "n"})), one(by(false, k, j)), Loose{}, false},
		{"some columns, or every column with those first", one(columns(Col{Name: "x"}, Col{Name: "n"})),
			one(&Project{Mode: Reorder, Cols: []Col{{Name: "x"}, {Name: "n"}}}), Loose{}, false},
		{"the latest row of every key, or the earliest", one(latest(false)), one(sortBy(&EventTime{}, false, NullsDefault), &Dedup{Keys: []Expr{F("k")}}), Loose{}, false},
		{"the latest row of every key, or any row of it", one(latest(false)), one(&Dedup{Keys: []Expr{F("k")}}), Loose{}, false},
		{"the latest row of every key, with or without the rows that have no key",
			one(latest(true)), one(sortBy(&EventTime{}, true, NullsDefault), &Dedup{Keys: []Expr{F("k")}}), Loose{}, false},
		{"a place for the rows without a sort key that may be missing", one(sortBy(F("n"), false, NullsFirst)), one(sortBy(F("n"), false, NullsLast)), Loose{}, false},
		{"a test before or after the step that sets what it reads", one(assign("x", F("n")), keep(a)), one(keep(a), assign("x", F("n"))), Loose{}, false},
		{"a test before or after a row limit", one(&Limit{N: "10"}, keep(a)), one(keep(a), &Limit{N: "10"}), Loose{}, false},
		{"a test before or after a list of columns without the field it reads", one(columns(Col{Name: "n"}), keep(a)), one(keep(a), columns(Col{Name: "n"})), Loose{}, false},
		{"not at least 12, or less than 12, for a row without the field", one(keep(&Not{X: num("n", "ge", "12")})), one(keep(num("n", "lt", "12"))), Loose{}, false},
		{"a term, or its start only", one(keep(text(Term, "p", "admin", false))), one(rx(`(^|[^0-9A-Za-z])admin`, false, false)), Loose{}, false},
		{"a term, or the text between two characters that are no letter, digit or underscore",
			one(keep(text(Term, "p", "admin", false))), one(rx(`(^|\W)admin($|\W)`, false, false)), Loose{}, false},
		{"a term, or the text between two characters and never at an end",
			one(keep(text(Term, "p", "admin", false))), one(rx(`[^0-9A-Za-z]admin[^0-9A-Za-z]`, false, false)), Loose{}, false},
		{"a term, or one in the first line only",
			one(keep(text(Term, "p", "admin", false))), one(rx(`^(.*[^0-9A-Za-z])?admin([^0-9A-Za-z].*)?$`, false, false)), Loose{}, false},
		{"a term, or an expression between the two characters",
			one(keep(text(Term, "p", "adm.n", false))), one(rx(`(^|[^0-9A-Za-z])adm.n($|[^0-9A-Za-z])`, false, false)), Loose{}, false},
		{"a fixed bound, with or without the bound itself", one(when(Gt, &EventTime{}, at)), one(when(Ge, &EventTime{}, at)), Loose{}, false},
		{"after or before a relative bound", one(when(Gt, &EventTime{}, ago("1h"))), one(when(Lt, &EventTime{}, ago("1h"))), Loose{}, false},
		{"a relative bound compared with a field or with now", one(when(Gt, F("n"), ago("1h"))), one(when(Gt, &EventTime{}, ago("1h"))), Loose{}, false},
		{"the whole value or a part of it", one(rx(`ab+c`, false, true)), one(rx(`ab+c`, false, false)), Loose{}, false},
		{"a start that holds for one alternative or for both", one(rx(`^a+|b+$`, false, false)), one(rx(`^(?:a+|b+)$`, false, false)), Loose{}, false},
		{"a dot that stops at a line break or does not", one(rx(`a.+b`, false, true)), one(rx(`^a.+b$`, false, false)), Loose{}, false},
		{"any text before it on the first line, or anywhere", one(rx(`^.*ab+c`, false, false)), one(rx(`ab+c`, false, false)), Loose{}, false},
		{"a dot or any character", one(rx(`a\.b+`, false, false)), one(rx(`a.b+`, false, false)), Loose{}, false},
		{"a digit or the letter d", one(rx(`\d+`, false, false)), one(rx(`d+`, false, false)), Loose{}, false},
		{"plain text anywhere or at the start", one(rx(`result`, false, false)), one(keep(text(Prefix, "p", "result", false))), Loose{}, false},
		{"equal to empty text does not say the field is not empty", one(keep(AndOf(eq("x", ""), &Not{X: empty("x")}))), one(keep(eq("x", ""))), Loose{}, false},
		{"empty, or a test of another field", one(keep(OrOf(empty("x"), &Not{X: eq("y", "a")}))), one(keep(&Not{X: eq("y", "a")})), Loose{}, false},
		{"a test and another one, or the first alone", one(keep(AndOf(a, OrOf(b, eq("y", "a"))))), one(keep(a)), Loose{}, false},
		{"a field that is not true, or false", one(keep(&Not{X: F("flag")})), one(keep(isTrue("flag", "false"))), Loose{}, false},
		{"letter case minded: the text in capitals or not", one(keep(text(Contains, "x", "ADM", false))), one(keep(text(Contains, "x", "adm", false))), Loose{}, false},
		{"the lower-case value against capitals never holds", one(keep(&Cmp{Op: Eq, L: lower(F("x")), R: Str("Adm")})),
			one(keep(&Cmp{Op: Eq, L: F("x"), R: Str("adm"), CI: true})), Loose{}, false},
		{"the lower-case value tested, or the value", one(keep(&Match{Kind: Contains, X: lower(F("x")), Pattern: Str("adm")})),
			one(keep(text(Contains, "x", "adm", false))), Loose{}, false},
		{"a sum of some rows or of all", one(where(AggSum, a, F("n"))), one(agg(AggSum, F("n"))), Loose{}, false},
		{"a sum of the rows of one condition or of another", one(where(AggSum, a, F("n"))), one(agg(AggSum, orNothing(b, F("n")))), Loose{}, false},
		{"rows counted, or rows in which a field has a value", one(agg(AggCount)), one(agg(AggCount, F("x"))), Loose{}, false},
		{"a key filled with another text", one(by(true, k)), one(fill("k", "none"), by(false, k)), Loose{}, false},
		{"one of two keys filled", one(by(true, k, j)), one(fill("k", ""), by(false, k, j)), Loose{}, false},
		{"a field filled that is not a key", one(by(false, k)), one(fill("x", ""), by(false, k)), Loose{}, false},
		{"a computed key that an aggregate reads before or after it is computed",
			one(&Aggregate{Keys: []Key{computed}, Aggs: []Agg{{Name: "v", Fn: AggValues, Native: "values", Args: []Expr{F("c")}}}}),
			one(assign("c", lower(F("x"))), &Aggregate{Keys: []Key{{Name: "c"}}, Aggs: []Agg{{Name: "v", Fn: AggValues, Native: "values", Args: []Expr{F("c")}}}}), Loose{}, false},
		{"a column computed in the list, or the column of that name", one(columns(Col{Name: "T", From: F("Type")}, Col{Name: "x"})),
			one(columns(Col{Name: "T"}, Col{Name: "x"})), Loose{}, false},
		{"one left row per key, or every left row", one(join(JoinInnerUnique)), one(join(JoinInner)), Loose{}, false},
		{"a lookup that takes one column or two", one(&Lookup{Table: "T", Keys: on, Out: []Col{{Name: "host"}}}),
			one(&Lookup{Table: "T", Keys: on, Out: []Col{{Name: "host"}, {Name: "os"}}}), Loose{}, false},
		{"a member of one field or of another", one(assign("p", &Index{X: call(FnParseJSON, F("x")), Key: Str("a")})),
			one(assign("p", &Index{X: F("y"), Key: Str("a")})), Loose{}, false},
		{"the group after the one without a name",
			one(&Extract{From: F("raw"), Regex: `a(?<u>x+)(b)(?<h>y+)`, Names: []string{"u", "h"}}),
			one(assign("u", extractOf(groups, "1")), assign("h", extractOf(groups, "2"))), Loose{}, false},
		{"milliseconds or microseconds", one(assign("t", formatOf("t0", "%H:%M:%S.%3Q"))), one(assign("t", formatOf("t0", "%H:%M:%S.%6Q"))), Loose{}, false},

		// 15. A declared difference is left out, and nothing else.
		{"empty: an address outside a network, with the empty case said or not", one(keep(&Not{X: cidr})),
			one(keep(OrOf(empty("ip"), AndOf(&Not{X: cidr}, &Not{X: empty("ip")})))), Loose{Empty: true}, true},
		{"empty: two fields differ and both are there, with a test more that says the same",
			one(keep(&Not{X: differ, Strict: true})),
			one(keep(AndOf(&Not{X: differ}, OrOf(&Not{X: empty("x")}, &Not{X: empty("y")}), &Not{X: empty("x")}, &Not{X: empty("y")}))), Loose{Empty: true}, true},
		{"empty: a sum of some rows, the others empty text", one(where(AggSum, a, F("n"))),
			one(agg(AggSum, call(FnIf, a, F("n"), Str("")))), Loose{Empty: true}, true},
		{"empty and missing: a negation for rows that have the field is one for rows in which it is not empty",
			one(keep(&Not{X: a, Strict: true})), one(keep(AndOf(&Not{X: a}, &Not{X: empty("x")}))), Loose{Empty: true, Missing: true}, true},
		{"empty and missing: no value and empty text are the rows that are not compared",
			one(keep(AndOf(b, &Not{X: &IsNull{X: F("x")}}))), one(keep(AndOf(b, &Not{X: eq("x", "")}))), Loose{Empty: true, Missing: true}, true},
		{"empty and missing: the test that is negated still counts",
			one(keep(&Not{X: a, Strict: true})), one(keep(a)), Loose{Empty: true, Missing: true}, false},
		{"empty: equal to empty text is having no value", one(keep(eq("x", ""))), one(keep(&IsNull{X: F("x")})), Loose{Empty: true}, true},
		{"empty: one of a list with empty text in it", one(keep(&In{X: F("x"), Items: []Expr{Str(""), Str("a")}})),
			one(keep(OrOf(empty("x"), eq("x", "a")))), Loose{Empty: true}, true},
		{"empty: equal to empty text or to another text still counts", one(keep(eq("x", ""))), one(keep(eq("x", "a"))), Loose{Empty: true}, false},
		{"empty: an address outside a network or inside it still counts", one(keep(&Not{X: cidr})), one(keep(cidr)), Loose{Empty: true}, false},
		{"format: a time written with the name of its zone or with fixed letters", one(assign("d", formatOf("t", "%Y-%m-%d %Z"))),
			one(assign("d", formatOf("t", "%Y-%m-%d UTC"))), Loose{Format: true}, true},
		{"format: which time is written still counts", one(assign("d", formatOf("t", "%Y-%m-%d %Z"))),
			one(assign("d", formatOf("u", "%Y-%m-%d UTC"))), Loose{Format: true}, false},
		{"format: not declared", one(assign("d", formatOf("t", "%Y-%m-%d %Z"))), one(assign("d", formatOf("t", "%Y-%m-%d UTC"))), Loose{}, false},
		{"names: a count under the name the query gives it or the one the language gives it",
			one(named("Hits", AggCount), sortBy(F("Hits"), true, NullsDefault)), one(named("count", AggCount), sortBy(F("count"), true, NullsDefault)), Loose{Names: true}, true},
		{"names: an average under two names", one(named("AvgDur", AggAvg, F("d"))), one(named("average:d", AggAvg, F("d"))), Loose{Names: true}, true},
		{"names: a test of the result after the aggregation", one(named("Hits", AggCount), keep(num("Hits", "gt", "5"))),
			one(named("count", AggCount), keep(num("count", "gt", "5"))), Loose{Names: true}, true},
		{"names: what is computed still counts", one(named("Hits", AggCount)), one(named("Hits", AggDCount, F("u"))), Loose{Names: true}, false},
		{"names: which result a later step reads still counts",
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "Hits", Fn: AggCount}, {Name: "Users", Fn: AggDCount, Args: []Expr{F("u")}}}}, sortBy(F("Hits"), true, NullsDefault)),
			one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "count", Fn: AggCount}, {Name: "unique", Fn: AggDCount, Args: []Expr{F("u")}}}}, sortBy(F("unique"), true, NullsDefault)),
			Loose{Names: true}, false},
		{"names: the name of a key still counts", one(&Aggregate{Keys: []Key{k}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}),
			one(&Aggregate{Keys: []Key{j}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}), Loose{Names: true}, false},
		{"dialect: a term in any line or in the first one", one(keep(text(Term, "p", "admin", false))),
			one(rx(`^(.*[^0-9A-Za-z])?admin([^0-9A-Za-z].*)?$`, false, false)), Loose{Dialect: true}, true},
		{"dialect: a dot that stops at a line break or does not", one(rx(`a.+b`, false, true)), one(rx(`^a.+b$`, false, false)), Loose{Dialect: true}, true},
		{"dialect: any text around it, for the whole value or line by line", one(rx(`a.+b`, false, false)), one(rx(`.*a.+b.*`, false, true)), Loose{Dialect: true}, true},
		{"dialect: the whole value or a part of it still counts", one(rx(`ab+c`, false, true)), one(rx(`ab+c`, false, false)), Loose{Dialect: true}, false},
		{"names: a key that is computed, by another name",
			one(&Aggregate{Keys: []Key{k, {Name: "Day", Value: call(FnBin, F("t"), one3)}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}, sortBy(F("Day"), false, NullsDefault)),
			one(&Aggregate{Keys: []Key{{Name: "slot", Value: call(FnBin, F("t"), one3)}, k}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}, sortBy(F("slot"), false, NullsDefault)), Loose{Names: true}, true},
		{"names: a key that is computed another way",
			one(&Aggregate{Keys: []Key{k, {Name: "Day", Value: call(FnBin, F("t"), one3)}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}),
			one(&Aggregate{Keys: []Key{k, {Name: "Day", Value: call(FnBin, F("u"), one3)}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}), Loose{Names: true}, false},
		{"a key that is computed, by another name, when names count",
			one(&Aggregate{Keys: []Key{k, {Name: "Day", Value: call(FnBin, F("t"), one3)}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}),
			one(&Aggregate{Keys: []Key{k, {Name: "slot", Value: call(FnBin, F("t"), one3)}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}}), Loose{}, false},
		{"nulls: rows without the sort key", one(&Sort{Keys: []SortKey{{Value: F("x"), Desc: true}}}),
			one(&Sort{Keys: []SortKey{{Value: F("x"), Desc: true, Nulls: NullsLast}}}), Loose{Nulls: true}, true},
		{"nulls: up or down still counts", one(&Sort{Keys: []SortKey{{Value: F("x")}}}),
			one(&Sort{Keys: []SortKey{{Value: F("x"), Desc: true, Nulls: NullsLast}}}), Loose{Nulls: true}, false},
	})
}

// 17. A plan with every kind of step is not changed by asking.
func TestCanonKeepsItsInput(t *testing.T) {
	q := one(keep(AndOf(num("n", "gt", "5"), eq("x", "a"))), keep(eq("y", "b")),
		&Extend{Sequential: true, Sets: []Assign{set("p", F("x")), set("q", F("n"))}},
		&Top{N: "10", Keys: []SortKey{{Value: F("x"), Desc: true}}})
	before := Dump(q)
	Canon(q, Loose{Terms: true, Case: true, Missing: true, Order: true})
	if after := Dump(q); after != before {
		t.Errorf("Canon changed its input\n--- before\n%s--- after\n%s", before, after)
	}
}
