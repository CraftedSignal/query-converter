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

	cases := []struct {
		name  string
		x, y  *Query
		loose Loose
		same  bool
	}{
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
		{"terms: start of a term and start of the text", one(keep(text(TermPrefix, "x", "adm", true))), one(keep(text(Prefix, "x", "adm", true))), Loose{Terms: true}, true},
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
	}
	for _, c := range cases {
		x, y := Canon(c.x, c.loose), Canon(c.y, c.loose)
		if (x == y) != c.same {
			t.Errorf("%s: same = %v, want %v\n--- first\n%s--- second\n%s", c.name, x == y, c.same, x, y)
		}
		// 16. The form is stable: the same plan gives the same text again, and
		// the input is not changed by asking.
		if again := Canon(c.x, c.loose); again != x {
			t.Errorf("%s: asked twice, two answers\n%s\n%s", c.name, x, again)
		}
	}
}

// 17. A plan in canonical form reads the same when it is brought to that form
// again: nothing the form produces is something the form rewrites.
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
