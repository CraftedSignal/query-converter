package plan

import "testing"

// The expectations of CanonBoth are worked out by hand from what the steps
// return, never from the canonical text. The rule under test: a result may
// state an order of rows that its source does not ask for.
//
// A sort of the result that nothing reads but the list of the rows is one
// order of a list the source leaves in no order. A sort that a step reads (a
// dedup, a limit, a running value, a list of values) says which rows that
// step takes: the result may say so only where the source, as its language
// has it, takes any rows there. That is a source whose language gives its
// rows no order of their own (Loose.AnyOrder, KQL). A source in a language
// with an order of its own that states none before such a step has an order
// the plan does not name, and the rows of that order are not known to be the
// rows of the result's.
//
// In no case may an order be stated before the sort: the sort then replaces
// an order, it does not add one. And the other way round is a difference: a
// result that does not sort where its source does.
func TestCanonBoth(t *testing.T) {
	bare := func(stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}
	}
	byTime := &Sort{Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}
	by := func(field string) Stage { return &Sort{Keys: []SortKey{{Value: F(field)}}} }
	firstOf := func(key string) Stage { return &Dedup{Keys: []Expr{F(key)}} }
	list := func(key Key) Stage {
		return &Aggregate{Keys: []Key{key}, Aggs: []Agg{{Name: "l", Fn: AggList, Native: "list", Args: []Expr{F("y")}}}}
	}
	count := &Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	counted := func(scope AggScope) Stage {
		return &Aggregate{Scope: scope, Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	}
	latest := &Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "t", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("t"), &Star{}}}}}
	assign := func(name string, value Expr) Stage { return &Extend{Sets: []Assign{{Name: name, Value: value}}} }
	is := func(field, value string) Stage { return keep(&Cmp{Op: Eq, L: F(field), R: Str(value)}) }
	joined := func(first bool, right ...Stage) Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(right...), FirstMatch: first}
	}
	with := func(branch ...Stage) Stage { return &Union{Branches: []*Pipeline{bare(branch...)}} }
	five, lastFive := &Limit{N: "5"}, &Limit{N: "5", Tail: true}
	prev := func(field string) Expr { return &Call{Native: "prev", Args: []Expr{F(field)}} }
	whole := func(pattern string) Stage {
		return keep(&Match{Kind: Regex, X: F("p"), Pattern: Str(pattern), Full: true})
	}
	pair := &Sequence{Ordered: true, Steps: []SeqStep{{Cond: &Cmp{Op: Eq, L: F("a"), R: Str("x")}}, {Cond: &Cmp{Op: Eq, L: F("a"), R: Str("y")}}}}
	// greatest, smallest: the row with the greatest value of t, or the
	// smallest, of all rows.
	greatest := &Aggregate{Aggs: []Agg{{Name: "t", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("t"), &Star{}}}}}
	smallest := &Aggregate{Aggs: []Agg{{Name: "t", Fn: AggArgMin, Native: "arg_min", Args: []Expr{F("t"), &Star{}}}}}
	// free: the source's language gives its rows no order of their own.
	free := Loose{AnyOrder: true}
	// unionOf: the rows of several queries, and steps behind them.
	unionOf := func(stages []Stage, sides ...*Pipeline) *Query {
		return &Query{Root: &Pipeline{Source: &Source{Kind: SourceUnion, Sub: sides}, Stages: stages}}
	}
	// bound: the rows of a binding B that sorts them, and steps behind.
	bound := func(stages ...Stage) *Query {
		return &Query{
			Lets: []*Let{{Name: "B", Table: bare(by("c"))}},
			Root: &Pipeline{Source: &Source{Kind: SourceLet, Names: []string{"B"}}, Stages: stages},
		}
	}
	text := func() Stage { return &Opaque{Lang: KQL, Reason: NotMapped, What: "step", Text: "step"} }
	of := func(fn, native string) Stage {
		return &Aggregate{Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "v", Fn: fn, Native: native, Args: []Expr{F("y")}}}}
	}

	for _, c := range []struct {
		name           string
		source, result *Query
		asked, loose   Loose
		same           bool
	}{
		// --- A sort that only the list of the rows reads: any source.

		// Without an order before it the list is in any order: by b is one.
		{"rows listed in no order, and sorted",
			one(is("a", "x")), one(is("a", "x"), by("b")), Loose{}, Loose{}, true},
		{"rows sorted, and listed in no order",
			one(is("a", "x"), by("b")), one(is("a", "x")), Loose{}, Loose{}, false},
		// A count does not read the order, and the groups come in no order.
		{"groups counted, and counted after a sort",
			one(count), one(byTime, count), Loose{}, Loose{}, true},
		// The groups listed by their count, where the source only names
		// the groups: the count is read by nothing but the order the result
		// lists them in (the lens Counted lets a result add such a count).
		{"the groups, and the groups listed by a count the result added",
			one(&Aggregate{Keys: []Key{{Name: "k"}}}), one(count, &Sort{Keys: []SortKey{{Value: F("n"), Desc: true}}}), Loose{}, Loose{Counted: true}, true},
		// Without that lens the count is a column the source does not have.
		{"the groups, and the groups with their count",
			one(&Aggregate{Keys: []Key{{Name: "k"}}}), one(count, &Sort{Keys: []SortKey{{Value: F("n"), Desc: true}}}), Loose{}, Loose{}, false},
		// The row with the greatest t of every key: the groups come in no
		// order, whatever order the value was looked for in. Listing them
		// by x is one order of that list.
		{"the row with the greatest value of every key, and those rows sorted",
			one(latest), one(latest, by("x")), Loose{}, Loose{}, true},
		// The first sort is replaced by the second before any step reads
		// it: the rows are those of the second sort, in an order of it.
		{"the first row per key by one field, and the same after a sort that the next one replaces",
			one(by("a"), firstOf("k")), one(by("b"), by("a"), firstOf("k")), Loose{}, Loose{}, true},

		// The matches of a sequence come in an order that the plan does not
		// name (by time, as the language has it): listing them by b is an
		// order of a list for which none is asked. A limit reads the order.
		{"the matches of a sequence, and the same listed by a field",
			one(pair), one(pair, by("b")), Loose{}, Loose{}, true},
		{"the first five matches of a sequence, and the first five by a field",
			one(pair, five), one(pair, by("b"), five), Loose{}, Loose{}, false},

		// --- A sort that a step reads: only a source whose rows come in no
		// order of their own.

		// Any row of every k, and the latest row of every k: the latest is
		// one of them.
		{"any order: one row per key in no order, and the first row per key by time",
			one(firstOf("k")), one(byTime, firstOf("k")), free, free, true},
		// The source's language lists its rows in an order of its own that
		// the plan does not name: the row it keeps is the first of that
		// order, which is not known to be the latest.
		{"an order of its own: one row per key in no stated order, and the first row per key by time",
			one(firstOf("k")), one(byTime, firstOf("k")), Loose{}, Loose{}, false},
		// The source asks for the latest row; any row is not it.
		{"the first row per key by time, and one row per key in no order",
			one(byTime, firstOf("k")), one(firstOf("k")), free, free, false},
		// The first row by a, and the first row by b, are two rows.
		{"the first row per key by one field, and by another",
			one(by("a"), firstOf("k")), one(by("b"), firstOf("k")), free, free, false},
		// The values of a group in no order, and in time order: the same
		// values, and time order is one of the orders.
		{"any order: the values of a group in no order, and by time",
			one(list(Key{Name: "k"})), one(byTime, list(Key{Name: "k"})), free, free, true},
		{"an order of its own: the values of a group in no stated order, and by time",
			one(list(Key{Name: "k"})), one(byTime, list(Key{Name: "k"})), Loose{}, Loose{}, false},
		{"the values of a group by time, and in no order",
			one(byTime, list(Key{Name: "k"})), one(list(Key{Name: "k"})), free, free, false},
		// The key computed in the grouping, or assigned before the rows are
		// put in time order for it.
		{"any order: a computed key, with the order the result states between the assignment and the grouping",
			one(list(Key{Name: "j", Value: F("x")})), one(assign("j", F("x")), byTime, list(Key{Name: "j"})), free, free, true},
		// The source sorts what it lists and leaves open which row a key
		// keeps: the result may say which.
		{"any order: one row per key in no order and then sorted, and the first by time and then sorted",
			one(firstOf("k"), by("a")), one(byTime, firstOf("k"), by("a")), free, free, true},
		{"an order of its own: one row per key in no stated order and then sorted, and the first by time and then sorted",
			one(firstOf("k"), by("a")), one(byTime, firstOf("k"), by("a")), Loose{}, Loose{}, false},
		// Two places: the result states an order at both, the source at the
		// second only, and there it is the same one.
		{"any order: an order the source does not state before one it does",
			one(firstOf("k"), by("a"), firstOf("j")), one(byTime, firstOf("k"), by("a"), firstOf("j")), free, free, true},
		// Five rows of a source that takes any five, and the first five by
		// b: five of its rows.
		{"any order: five rows in no order, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), by("b"), five), free, free, true},
		{"an order of its own: five rows in no stated order, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), by("b"), five), Loose{}, Loose{}, false},
		// The last five of rows in no order are any five.
		{"any order: the last five rows in no order, and the last five of a sort",
			one(is("a", "x"), lastFive), one(is("a", "x"), by("b"), lastFive), free, free, true},
		{"an order of its own: the last five rows in no stated order, and the last five of a sort",
			one(is("a", "x"), lastFive), one(is("a", "x"), by("b"), lastFive), Loose{}, Loose{}, false},
		// The order reaches the limit through the step that keeps one row
		// of every key: which keys the limit keeps depends on it.
		{"an order of its own: one row per count and five of them, and the same after a sort",
			one(count, firstOf("n"), five), one(count, by("k"), firstOf("n"), five), Loose{}, Loose{}, false},
		{"any order: one row per count and five of them, and the same after a sort",
			one(count, firstOf("n"), five), one(count, by("k"), firstOf("n"), five), free, free, true},
		// The value of the row before depends on the order: in no order it
		// is the value of any other row, and time order is one order.
		{"any order: the value of the row before in no order, and in time order",
			one(assign("p", prev("x"))), one(byTime, assign("p", prev("x"))), free, free, true},
		{"an order of its own: the value of the row before in no stated order, and in time order",
			one(assign("p", prev("x"))), one(byTime, assign("p", prev("x"))), Loose{}, Loose{}, false},
		{"the value of the row before in time order, and in no order",
			one(byTime, assign("p", prev("x"))), one(assign("p", prev("x"))), free, free, false},
		// A running count numbers the rows in the order they come in.
		{"an order of its own: rows numbered in no stated order, and numbered after a sort",
			one(counted(Running)), one(by("a"), counted(Running)), Loose{}, Loose{}, false},
		{"any order: rows numbered in no order, and numbered after a sort",
			one(counted(Running)), one(by("a"), counted(Running)), free, free, true},

		// --- Inside a step.

		// The right side of a join that takes the first match: which row
		// that is depends on the order of the right side.
		{"an order of its own: the first match of a right side in no stated order, and of one that sorts",
			one(joined(true, is("a", "x"))), one(joined(true, is("a", "x"), by("b"))), Loose{}, Loose{}, false},
		{"any order: one row per key in no order on the right of a join, and the first by time",
			one(joined(false, is("a", "x"), firstOf("k"))), one(joined(false, is("a", "x"), byTime, firstOf("k"))), free, free, true},
		{"the first by time on the right of a join, and one row per key in no order",
			one(joined(false, is("a", "x"), byTime, firstOf("k"))), one(joined(false, is("a", "x"), firstOf("k"))), free, free, false},
		// The rows a branch adds, sorted or not, and five of all the rows:
		// the limit reads the order the branch gives them.
		{"an order of its own: five rows after a branch in no stated order, and after a branch that sorts",
			one(with(is("a", "x")), five), one(with(is("a", "x"), by("b")), five), Loose{}, Loose{}, false},

		// --- An order stated before the sort: the sort replaces it.

		// The source lists its rows in the order of a (the first row of a
		// key keeps its place); the result lists them by b.
		{"an order the source states is not replaced by another",
			one(by("a"), firstOf("k")), one(by("a"), firstOf("k"), by("b")), free, free, false},
		{"the first rows by one field after a test, and a second sort the source does not have",
			one(by("a"), firstOf("k"), is("a", "x")), one(by("a"), firstOf("k"), is("a", "x"), by("b")), free, free, false},
		// A count beside every row, and a number for every row, keep the
		// rows and their order: the list is in the order of a.
		{"an order holds through a value every row of a group gets",
			one(by("a"), counted(PerRow)), one(by("a"), counted(PerRow), by("b")), free, free, false},
		{"an order holds through a running value",
			one(by("a"), counted(Running)), one(by("a"), counted(Running), by("b")), free, free, false},
		// The rows a branch adds come in the order the branch states.
		{"an order that a branch states is not replaced by another",
			one(with(is("a", "x"), by("a"))), one(with(is("a", "x"), by("a")), by("b")), free, free, false},
		{"the first row per key after a branch that sorts, and after a sort of everything",
			one(with(is("a", "x"), by("a")), firstOf("k")), one(with(is("a", "x"), by("a")), by("b"), firstOf("k")), free, free, false},
		// The first five by a, then sorted by b, or not.
		{"an order holds through a limit",
			one(by("a"), five), one(by("a"), five, by("b")), free, free, false},

		// The five latest rows, listed oldest first (EQL tail): five rows of
		// a source that takes any five and lists them in no order. The
		// source states no order anywhere, so no sort of the result can
		// replace one it asks for.
		{"any order: five rows of a source that states no order, and the five latest listed oldest first",
			one(is("a", "x"), five),
			one(is("a", "x"), &Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, &Sort{Keys: []SortKey{{Value: &EventTime{}}}}),
			Loose{AnyOrder: true, Unordered: true}, Loose{AnyOrder: true, Unordered: true}, true},
		// The first five by a, listed by a, and the same five listed by b.
		{"the first five by one field, and the same five listed by another",
			one(&Top{N: "5", Keys: []SortKey{{Value: F("a")}}}), one(&Top{N: "5", Keys: []SortKey{{Value: F("a")}}}, by("b")), free, free, false},
		// --- The first rows of a sort (Top) are rows that a limit takes: a
		// result may say which rows where its source takes any, for this
		// limit alone. Another step of the source may find its row in an
		// order (the row with the greatest value), and that one stays.
		{"free: any five rows, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), &Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}), free, free, true},
		{"any five rows of a source with an order of its own, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), &Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}), Loose{}, Loose{}, false},
		{"free: the first five of a sort, and any five rows",
			one(is("a", "x"), &Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}), one(is("a", "x"), five), free, free, false},
		{"free: any five rows, and the first five of a sort listed in another order",
			one(is("a", "x"), five),
			one(is("a", "x"), &Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, &Sort{Keys: []SortKey{{Value: &EventTime{}}}}), free, free, true},
		// The source lists its five rows by a: the result lists them by b.
		{"free: any five rows listed by one field, and the first five of a sort listed by that field and then by another",
			one(five, by("a")), one(&Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, by("a"), by("b")), free, free, false},
		{"free: the first five of one sort, and of another",
			one(&Top{N: "5", Keys: []SortKey{{Value: F("a")}}}), one(&Top{N: "5", Keys: []SortKey{{Value: F("b")}}}), free, free, false},
		{"free: the row with the greatest value of any five rows, and of the first five of a sort",
			one(five, greatest), one(&Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, greatest), free, free, true},
		{"free: the row with the greatest value of any five rows, and any row of the first five of a sort",
			one(five, greatest), one(&Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, &Limit{N: "1"}), free, free, false},
		{"free: the row with the greatest value of any five rows, and the row with the smallest of the first five",
			one(five, greatest), one(&Top{N: "5", Keys: []SortKey{{Value: &EventTime{}, Desc: true}}}, smallest), free, free, false},
		{"free: any five of the first three of a sort, and the first five of the first three of that sort",
			one(&Top{N: "3", Keys: []SortKey{{Value: F("a")}}}, with(is("a", "x")), five),
			one(&Top{N: "3", Keys: []SortKey{{Value: F("a")}}}, with(is("a", "x")), &Top{N: "5", Keys: []SortKey{{Value: F("b")}}}), free, free, false},
		// --- Another difference stays one, sorted or not.
		{"another test, and a sort",
			one(is("a", "x")), one(is("a", "y"), by("b")), free, free, false},
		// A backslash before x gives the letter x where the whole value is
		// matched (canon_test.go, "a backslash before x where it gives the
		// letter x"): the two tests differ, with a sort beside one or not.
		{"two tests that differ, and a sort beside the second",
			one(whole(`aA+`)), one(by("b"), whole(`a\x41+`)), free, free, false},

		// --- An order that may be stated before a sort of the result, in
		// places a step of the pipeline does not show.

		// The rows of one side of the source come sorted: the result lists
		// all rows by d, the source lists that side by c.
		{"rows of a union with a sorted side, and the same sorted",
			unionOf(nil, bare(by("c")), bare(is("a", "x"))), unionOf([]Stage{by("d")}, bare(by("c")), bare(is("a", "x"))), Loose{}, Loose{}, false},
		{"free: rows of a union with a sorted side, and the same sorted",
			unionOf(nil, bare(by("c")), bare(is("a", "x"))), unionOf([]Stage{by("d")}, bare(by("c")), bare(is("a", "x"))), free, free, false},
		// A binding that stays in place (a step defines a field of its
		// name) sorts the rows the query starts from.
		{"rows of a binding that sorts, and the same sorted",
			bound(assign("B", F("x"))), bound(assign("B", F("x")), by("d")), Loose{}, Loose{}, false},
		// A step kept as text may be a sort: a sort behind it may replace
		// its order.
		{"rows behind a step kept as text, and the same sorted",
			one(is("a", "x"), text()), one(is("a", "x"), text(), by("d")), Loose{}, Loose{}, false},
		// The first value of a group, its last one and a function the plan
		// does not know read the order of the rows of the group.
		{"the first value of every group, and of every group of sorted rows",
			one(of(AggFirst, "first")), one(by("c"), of(AggFirst, "first")), Loose{}, Loose{}, false},
		{"free: the first value of every group, and of every group of sorted rows",
			one(of(AggFirst, "first")), one(by("c"), of(AggFirst, "first")), free, free, true},
		{"the last value of every group, and of every group of sorted rows",
			one(of(AggLast, "last")), one(by("c"), of(AggLast, "last")), Loose{}, Loose{}, false},
		{"free: the last value of every group, and of every group of sorted rows",
			one(of(AggLast, "last")), one(by("c"), of(AggLast, "last")), free, free, true},
		{"a function of every group that the plan does not know, and of every group of sorted rows",
			one(of("", "tdigest")), one(by("c"), of("", "tdigest")), Loose{}, Loose{}, false},
		{"free: a function of every group that the plan does not know, and of every group of sorted rows",
			one(of("", "tdigest")), one(by("c"), of("", "tdigest")), free, free, true},
	} {
		want, got := CanonBoth(c.source, c.result, c.asked, c.loose)
		if same := want == got; same != c.same {
			t.Errorf("%s: same = %v, want %v\nsource:\n%s\nresult:\n%s", c.name, same, c.same, want, got)
		}
	}

	// A difference is shown as the result stands, with its sorts.
	_, got := CanonBoth(one(is("a", "x")), one(is("a", "y"), by("b")), Loose{}, Loose{})
	if alone := Canon(one(is("a", "y"), by("b")), Loose{}); got != alone {
		t.Errorf("a difference is shown as\n%s\nwant the form of the result itself\n%s", got, alone)
	}
}

// The expectations of an order that ends are worked out by hand from what
// Kusto documents. serialize operator, "Serialization behavior of
// operators": "The output row set of the following operators is marked as
// nonserialized. … join … summarize …". take: "There is no guarantee which
// records are returned, unless the source data is sorted." take_any():
// "Arbitrarily chooses one record for each group in a summarize operator".
//
// A result that ends an order which its source keeps is another query
// wherever something reads the order after the end: a limit, the first row
// of a key, a running value, the list of the rows. The other way round is
// one of the answers: a result that keeps an order where its source ends
// one.
func TestOrderEnds(t *testing.T) {
	bare := func(stages ...Stage) *Pipeline {
		return &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}
	}
	by := func(field string) Stage { return &Sort{Keys: []SortKey{{Value: F(field)}}} }
	latestFirst := func() Stage { return &Sort{Keys: []SortKey{{Value: F("t"), Desc: true, Nulls: NullsLast}}} }
	firstOf := func(key string) Stage { return &Dedup{Keys: []Expr{F(key)}} }
	is := func(field, value string) Stage { return keep(&Cmp{Op: Eq, L: F(field), R: Str(value)}) }
	// greatest: summarize arg_max(t, *) by k.
	greatest := func(keys ...Key) Stage {
		return &Aggregate{Keys: keys, Aggs: []Agg{{Name: "t", Fn: AggArgMax, Native: "arg_max", Args: []Expr{F("t"), &Star{}}}}}
	}
	k := Key{Name: "k"}
	count := func() Stage {
		return &Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	}
	numbered := func() Stage {
		return &Aggregate{Scope: Running, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	}
	joined := func() Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(is("a", "x"))}
	}
	two, one1 := func() Stage { return &Limit{N: "2"} }, func() Stage { return &Limit{N: "1"} }
	items := func() Stage { return &Expand{Field: "m"} }
	rightOf := func(first bool, right ...Stage) Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(right...), FirstMatch: first}
	}
	pair := func() Stage {
		return &Sequence{Ordered: true, Steps: []SeqStep{{Cond: &Cmp{Op: Eq, L: F("a"), R: Str("x")}}, {Cond: &Cmp{Op: Eq, L: F("a"), R: Str("y")}}}}
	}
	within := func(sub ...Stage) Stage { return keep(&InQuery{X: F("x"), Sub: bare(sub...)}) }
	xOnly := func() Stage { return &Project{Mode: Keep, Cols: []Col{{Name: "x"}}} }
	kAndX := func() Stage { return &Project{Mode: Keep, Cols: []Col{{Name: "k"}, {Name: "x"}}} }
	firstValue := func() Stage {
		return &Aggregate{Keys: []Key{{Name: "y"}}, Aggs: []Agg{{Name: "v", Fn: AggFirst, Native: "first", Args: []Expr{F("x")}}}}
	}
	// before: a function the plan does not know, which may read the row before.
	before := func() Stage {
		return &Extend{Sets: []Assign{{Name: "r", Value: &Call{Native: "prev", Args: []Expr{F("x")}}}}}
	}
	sortedJoin := func() Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(is("a", "x"), by("d"))}
	}
	end := func() Stage { return &Unsorted{} }
	marked := func() Stage { return &Extend{Sets: []Assign{{Name: "z", Value: Str("1")}}} }
	// otherRows: a join that returns rows of the other side, which keeps
	// one row for every k, in the order of d.
	otherRows := func(kind JoinKind, more ...Stage) Stage {
		return &Join{Kind: kind, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(append([]Stage{by("d"), firstOf("k")}, more...)...)}
	}
	// perKey: one row for every k, and one for every k and y.
	perKey := func(more ...Key) Stage {
		return &Aggregate{Keys: append([]Key{{Name: "k"}}, more...), Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	}
	// sideOf: a join of a kind with the other side given.
	sideOf := func(kind JoinKind, right ...Stage) Stage {
		return &Join{Kind: kind, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(right...)}
	}
	// perKeyOrNone: one row for every k, and one for the rows without k.
	perKeyOrNone := func() Stage {
		return &Aggregate{KeepMissing: true, Keys: []Key{{Name: "k"}}, Aggs: []Agg{{Name: "n", Fn: AggCount, Native: "count"}}}
	}
	// firstOrNone: the first row of every key, and every row without one.
	firstOrNone := func(key string) Stage { return &Dedup{Keys: []Expr{F(key)}, KeepMissing: true} }
	// asText: a column whose value is kept as text, which may read the
	// rows around.
	asText := func() Stage {
		return &Extend{Sets: []Assign{{Name: "r", Value: &OpaqueExpr{Lang: KQL, Text: "prev(x)", Reason: NotMapped, What: "fn:prev"}}}}
	}

	// anyOrder: the language of the source gives its rows no order of
	// their own.
	anyOrder := Loose{AnyOrder: true}

	for _, c := range []struct {
		name           string
		source, result *Query
		loose          Loose
		same           bool
	}{
		// --- The order ends before a step that reads it.

		// sort by c | summarize take_any(*) by b | take 2: any row of every
		// b, and any two of them. The source asks for the first row by c of
		// every b and for the first two of those.
		{"the first row per key and the first two, and any row per key and any two",
			one(by("c"), firstOf("b"), two()), one(by("c"), end(), firstOf("b"), two()), Loose{}, false},
		{"any row per key and any two, and the first row per key and the first two",
			one(by("c"), end(), firstOf("b"), two()), one(by("c"), firstOf("b"), two()), Loose{}, true},
		// sort by c | join … | take 2: the rows of a join come in no order.
		{"the first two rows after a join, and any two",
			one(by("c"), joined(), two()), one(by("c"), joined(), end(), two()), Loose{}, false},
		{"any two rows after a join, and the first two",
			one(by("c"), joined(), end(), two()), one(by("c"), joined(), two()), Loose{}, true},
		// A test between the end and the limit states no order.
		{"the first two rows after a join and a test, and any two",
			one(by("c"), joined(), is("b", "y"), two()), one(by("c"), joined(), end(), is("b", "y"), two()), Loose{}, false},
		{"rows numbered in their order after a join, and numbered in any",
			one(by("c"), joined(), numbered()), one(by("c"), joined(), end(), numbered()), Loose{}, false},
		// The list of the rows: by c in the source, in no order in the result.
		{"rows listed in their order after a join, and listed in none",
			one(by("c"), joined()), one(by("c"), joined(), end()), Loose{}, false},
		{"rows listed in no order after a join, and listed in one",
			one(by("c"), joined(), end()), one(by("c"), joined()), Loose{}, true},
		// The note that the order of the list is not kept leaves it out.
		{"listed: rows listed in their order after a join, and listed in none",
			one(by("c"), joined()), one(by("c"), joined(), end()), Loose{Listed: true}, true},

		// --- No order to end, or nothing that reads it.

		{"no order stated: two rows after a join, with the end of an order or without",
			one(joined(), two()), one(joined(), end(), two()), Loose{}, true},
		{"no order stated: two rows after a join, without the end of an order or with",
			one(joined(), end(), two()), one(joined(), two()), Loose{}, true},
		// A count of groups reads no order, and its groups come in none.
		{"an order that ends before the rows are counted",
			one(by("c"), joined(), count()), one(by("c"), joined(), end(), count()), Loose{}, true},
		{"an order that ends before the rows are counted, and two of the groups",
			one(by("c"), joined(), count(), two()), one(by("c"), joined(), end(), count(), two()), Loose{}, true},
		// The groups of a count come in no order: nothing ends there.
		{"the end of an order after a count",
			one(by("c"), count(), two()), one(by("c"), count(), end(), two()), Loose{}, true},
		// A sort after the end states the order anew.
		{"an order that ends and is stated anew",
			one(by("c"), joined(), by("d"), two()), one(by("c"), joined(), end(), by("d"), two()), Loose{}, true},
		{"an order that ends, a test, and an order stated anew",
			one(by("c"), joined(), is("b", "y"), by("d")), one(by("c"), joined(), end(), is("b", "y"), by("d")), Loose{}, true},
		// One row is in every order.
		{"the first row of a sort, and the end of an order after it",
			one(by("c"), one1()), one(by("c"), one1(), end()), Loose{}, true},

		// --- The items of a list come in the order of the list: the rows
		// that one row is expanded into have an order that no sort states.
		// Kusto marks mv-expand nonserialized: sort by c | take 1 |
		// mv-expand m | take 2 returns any two of the items, where Splunk's
		// sort 0 c | head 1 | mvexpand m | head 2 returns the first two.
		{"the first two items of the list of one row, and any two",
			one(by("c"), one1(), items(), two()), one(by("c"), one1(), items(), end(), two()), Loose{}, false},
		{"any two items of the list of one row, and the first two",
			one(by("c"), one1(), items(), end(), two()), one(by("c"), one1(), items(), two()), Loose{}, true},
		{"the first two items of the lists of the groups, and any two",
			one(count(), items(), two()), one(count(), items(), end(), two()), Loose{}, false},
		// "An order that a query does not state is not part of what it asks
		// for": the order of the items is none that a sort states, so the
		// list of the rows is asked for in no order, with the end of that
		// order or without. Only a step that reads the order says which rows
		// it takes (the limits above).
		{"the items of the list of one row listed in their order, and in none",
			one(by("c"), one1(), items()), one(by("c"), one1(), items(), end()), Loose{}, true},
		{"the items of the lists of the groups listed in their order, and in none",
			one(count(), items()), one(count(), items(), end()), Loose{}, true},
		{"the items of the lists of the groups listed in no order, and in theirs",
			one(count(), items(), end()), one(count(), items()), Loose{}, true},
		// The same for the matches of a sequence: listed in no order that a
		// sort states, and a limit behind them takes the first ones (R53).
		{"the matches of a sequence, with the end of an order or without",
			one(pair()), one(pair(), end()), Loose{}, true},
		{"the first two matches of a sequence, and any two",
			one(pair(), two()), one(pair(), end(), two()), Loose{}, false},
		{"any two matches of a sequence, and the first two",
			one(pair(), end(), two()), one(pair(), two()), Loose{}, true},

		// --- The end of an order says something where the order is read:
		// steps between that read none change nothing.
		{"an order that ends before a join with a side in no order, and is stated anew",
			one(by("c"), items(), end(), joined(), by("d")), one(by("c"), items(), joined(), by("d")), Loose{}, true},
		{"the first two rows after the items of a list and a join, and any two",
			one(by("c"), items(), joined(), two()), one(by("c"), items(), end(), joined(), two()), Loose{}, false},
		{"an order that ends before the items of a list, and is stated anew",
			one(by("c"), joined(), end(), items(), by("d")), one(by("c"), joined(), items(), by("d")), Loose{}, true},
		{"an order that ends before the items of a list, and the rows counted",
			one(by("c"), joined(), end(), items(), count()), one(by("c"), joined(), items(), count()), Loose{}, true},
		{"an order that ends before the items of a list and after them, and after them alone",
			one(by("c"), joined(), end(), items(), end(), two()), one(by("c"), joined(), items(), end(), two()), Loose{}, true},
		{"an order that ends after the items of a list alone, and before them and after",
			one(by("c"), joined(), items(), end(), two()), one(by("c"), joined(), end(), items(), end(), two()), Loose{}, true},
		// The first items of the lists of rows in no order are not any items.
		{"the leading items of rows in no order, and any two items",
			one(by("c"), joined(), end(), items(), two()), one(by("c"), joined(), items(), end(), two()), Loose{}, false},

		// A step that read the order before another one was stated took
		// its rows in it.
		{"the first two rows sorted again, and any two sorted",
			one(by("c"), joined(), two(), by("d")), one(by("c"), joined(), end(), two(), by("d")), Loose{}, false},
		{"the first value of every group of rows in an order, and of rows in none",
			one(by("c"), joined(), firstValue()), one(by("c"), joined(), end(), firstValue()), Loose{}, false},
		{"a value of the row before among rows in an order, and among rows in none",
			one(by("c"), joined(), before(), by("d")), one(by("c"), joined(), end(), before(), by("d")), Loose{}, false},
		{"an order that ends before a test, or behind it",
			one(by("c"), joined(), end(), is("b", "y"), two()), one(by("c"), joined(), is("b", "y"), end(), two()), Loose{}, true},
		// The matches of a row come in the order of the other side.
		{"the leading matches of rows in no order, and any two matches",
			one(by("c"), items(), end(), sortedJoin(), two()), one(by("c"), items(), sortedJoin(), end(), two()), Loose{}, false},

		// --- The other side of a join. The matches of a row come in the
		// order of that side, so the end of an order behind its last step
		// says that they come in none. With one row for every key there is
		// one match at most, and no order among the matches to end. The
		// first match reads the order.
		{"joined with the rows with the greatest value per key, or with the first rows per key of a sort",
			one(rightOf(false, greatest(k))), one(rightOf(false, latestFirst(), firstOf("k"))), Loose{}, true},
		{"joined with the first rows per key of a sort, or with the rows with the greatest value per key",
			one(rightOf(false, latestFirst(), firstOf("k"))), one(rightOf(false, greatest(k))), Loose{}, true},
		{"joined with the rows with the greatest value per key and some of their columns, or with the first rows per key of a sort",
			one(rightOf(false, greatest(k), kAndX())), one(rightOf(false, latestFirst(), firstOf("k"), kAndX())), Loose{}, true},
		// Kusto: the rows behind a join come in no order either.
		{"joined with the first rows per key of a sort, or with the rows with the greatest value per key and the rows in no order",
			one(rightOf(false, latestFirst(), firstOf("k"))), one(rightOf(false, greatest(k)), end()), Loose{}, true},
		{"the first two rows joined with the first rows per key of a sort, and any two",
			one(by("c"), rightOf(false, latestFirst(), firstOf("k")), two()), one(by("c"), rightOf(false, greatest(k)), end(), two()), Loose{}, false},
		{"the matches of a row in the order of the other side, and in none",
			one(rightOf(false, by("d"))), one(rightOf(false, by("d"), end())), Loose{}, false},
		{"the matches of a row in no order, and in the order of the other side",
			one(rightOf(false, by("d"), end())), one(rightOf(false, by("d"))), Loose{}, true},
		// The end of the order behind the join ends the order of the
		// matches too.
		{"rows in no order behind a join, with the end of the order of the other side or without",
			one(rightOf(false, by("d")), end()), one(rightOf(false, by("d"), end()), end()), Loose{}, true},
		{"rows in no order behind a join and a test, with the end of the order of the other side or without",
			one(rightOf(false, by("d"), end()), is("b", "y"), end()), one(rightOf(false, by("d")), is("b", "y"), end()), Loose{}, true},
		// One row per key: the first match is the only one.
		{"the first match among the first rows per key of a sort, or among the rows with the greatest value per key",
			one(rightOf(true, latestFirst(), firstOf("k"))), one(rightOf(true, greatest(k))), Loose{}, true},
		{"the first match in the order of the other side, and any match",
			one(rightOf(true, by("d"))), one(rightOf(true, by("d"), end())), Loose{}, false},
		{"any match, and the first match in the order of the other side",
			one(rightOf(true, by("d"), end())), one(rightOf(true, by("d"))), Loose{}, true},
		// The values of a list are read in no order.
		{"a test for the values of the rows with the greatest value per key, or of the first rows per key of a sort",
			one(within(greatest(k), xOnly())), one(within(latestFirst(), firstOf("k"), xOnly())), Loose{}, true},
		{"a test for the values of the first rows per key of a sort, or of the rows with the greatest value per key",
			one(within(latestFirst(), firstOf("k"), xOnly())), one(within(greatest(k), xOnly())), Loose{}, true},
		// The matches of one row come in no stated order: the other side
		// of the join states none.
		{"two of the matches of one row, with the end of an order or without",
			one(by("c"), one1(), joined(), two()), one(by("c"), one1(), joined(), end(), two()), Loose{}, true},
		// The same with a side that states one.
		{"the first two matches of one row in the order of the other side, and any two",
			one(by("c"), one1(), sortedJoin(), two()), one(by("c"), one1(), sortedJoin(), end(), two()), Loose{}, false},

		// --- The row with the greatest value of every key: summarize
		// arg_max(t, *) by k returns one row for every k, in no order.

		// Splunk sort 0 - t | dedup k lists the rows it keeps by t.
		{"the first row per key of a sort, and the row with the greatest value per key",
			one(latestFirst(), firstOf("k")), one(greatest(k)), Loose{}, false},
		{"the row with the greatest value per key, and the first row per key of a sort",
			one(greatest(k)), one(latestFirst(), firstOf("k")), Loose{}, true},
		// … | sort by t desc: the order of the source, stated again.
		{"the first row per key of a sort, and the row with the greatest value per key sorted again",
			one(latestFirst(), firstOf("k")), one(greatest(k), latestFirst()), Loose{}, true},
		// … | take 2: any two of the rows.
		{"the first two of the first rows per key, and any two of the rows with the greatest value",
			one(latestFirst(), firstOf("k"), two()), one(greatest(k), two()), Loose{}, false},
		// … | top 2 by t desc: the two with the greatest t.
		{"the first two of the first rows per key, and the first two of the rows with the greatest value sorted again",
			one(latestFirst(), firstOf("k"), two()),
			one(greatest(k), &Top{N: "2", Keys: []SortKey{{Value: F("t"), Desc: true, Nulls: NullsLast}}}), Loose{}, true},
		{"the first rows per key counted, and the rows with the greatest value counted",
			one(latestFirst(), firstOf("k"), count()), one(greatest(k), count()), Loose{}, true},
		// The same step on both sides.
		{"the row with the greatest value per key and two of them, twice",
			one(greatest(k), two()), one(greatest(k), two()), Loose{}, true},
		// Without a key it is one row.
		{"the first row of a sort, and the row with the greatest value",
			one(latestFirst(), one1()), one(greatest()), Loose{}, false},
		{"the row with the greatest value, and the first row of a sort",
			one(greatest()), one(latestFirst(), one1()), Loose{}, false},

		// The row with the greatest t is the first row of the order by t. A
		// result that sorts again before it takes that row takes the row of
		// the other order, also where the language of the source gives its
		// rows no order of their own: that leaves open which rows a limit
		// takes where the query states no order, not the row it asks for.
		{"the row with the greatest value, and the first row of a second sort",
			one(greatest()), one(latestFirst(), by("u"), one1()), anyOrder, false},
		{"the row with the greatest value, and the first row of another sort behind that sort",
			one(greatest()), one(latestFirst(), &Top{N: "1", Keys: []SortKey{{Value: F("u")}}}), anyOrder, false},
		{"the row with the greatest value per key, and the first row per key of a second sort",
			one(greatest(k)), one(latestFirst(), by("u"), firstOf("k")), anyOrder, false},
		{"the row with the greatest value of two rows, and the first row of a second sort of them",
			one(two(), greatest()), one(two(), latestFirst(), by("u"), one1()), anyOrder, false},
		{"the row with the greatest value, and the first row of a second sort, in a language with an order",
			one(greatest()), one(latestFirst(), by("u"), one1()), Loose{}, false},
		{"the row with the greatest value, and the first row of that sort, in a language without an order",
			one(greatest()), one(latestFirst(), one1()), anyOrder, false},
		{"the row with the greatest value per key, and the first row per key of that sort, in a language without an order",
			one(greatest(k)), one(latestFirst(), firstOf("k")), anyOrder, true},

		// --- A limit before a list of columns or behind it keeps the same
		// rows, and so it does where the order of the rows ended before:
		// two columns of any two rows, or any two rows with those columns.
		{"two of the rows with the greatest value with two columns, and two columns of two of them",
			one(greatest(k), kAndX(), two()), one(greatest(k), two(), kAndX()), Loose{}, true},
		{"two columns of two of the rows with the greatest value, and two of them with two columns",
			one(greatest(k), two(), kAndX()), one(greatest(k), kAndX(), two()), Loose{}, true},
		{"two of the rows with the greatest value with a value assigned, and a value assigned to two of them",
			one(greatest(k), marked(), two()), one(greatest(k), two(), marked()), Loose{}, true},
		// The end of an order behind a list of columns is the end before it.
		{"any two rows of a join with two columns: the order ends behind the columns, or before them",
			one(by("c"), joined(), kAndX(), end(), two()), one(by("c"), joined(), end(), two(), kAndX()), Loose{}, true},
		// The source reads the row before in the order of c, the result
		// among two rows in no order.
		{"a value of the row before in an order and any two rows, and any two rows and a value of the row before",
			one(by("c"), joined(), before(), end(), two()), one(by("c"), joined(), end(), two(), before()), Loose{}, false},

		{"a value kept as text in an order and any two rows, and any two rows and that value",
			one(by("c"), joined(), asText(), end(), two()), one(by("c"), joined(), end(), two(), asText()), Loose{}, false},

		// --- The first match of a row is its only match where the other
		// side has one row for every key, and the first row of every key of
		// such a side is every row of it.
		{"the first match of a side with one row per key, and every match of it",
			one(rightOf(true, perKey())), one(rightOf(false, perKey())), Loose{}, true},
		{"the first match of a side with one row per key, and every match of its first rows per key",
			one(rightOf(true, perKey())), one(rightOf(false, perKey(), firstOf("k"))), Loose{}, true},
		{"every match of the first rows per key of a side with one row per key, and its first match",
			one(rightOf(false, perKey(), firstOf("k"))), one(rightOf(true, perKey())), Loose{}, true},
		{"every match of a side with one row per key, and of its first rows per key",
			one(rightOf(false, perKey())), one(rightOf(false, perKey(), firstOf("k"))), Loose{}, true},
		// A side with a row for every k and y may have several for one k.
		{"the first match of a side with several rows per key, and every match of it",
			one(rightOf(true, perKey(Key{Name: "y"}))), one(rightOf(false, perKey(Key{Name: "y"}))), Loose{}, false},
		{"every match of a side with several rows per key, and of its first rows per key",
			one(rightOf(false, perKey(Key{Name: "y"}))), one(rightOf(false, perKey(Key{Name: "y"}), firstOf("k"))), Loose{}, false},

		// --- A join that returns the rows of the other side that match
		// nothing returns the rows without a key among them (Kusto on
		// rightouter: "Returns all the records from the right side and only
		// matching records from the left side"): a step that drops those
		// rows there drops rows of the result. Where only rows with a
		// match count, a row without a key is none of them.
		{"the first rows per key of a side with one row per key and one without a key, in a right outer join",
			one(sideOf(JoinRightOuter, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinRightOuter, perKeyOrNone())), Loose{}, false},
		{"the same in a full outer join",
			one(sideOf(JoinFullOuter, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinFullOuter, perKeyOrNone())), Loose{}, false},
		{"the same in a right anti join",
			one(sideOf(JoinRightAnti, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinRightAnti, perKeyOrNone())), Loose{}, false},
		{"the same in an inner join",
			one(sideOf(JoinInner, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinInner, perKeyOrNone())), Loose{}, true},
		{"the same in a left outer join",
			one(sideOf(JoinLeftOuter, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinLeftOuter, perKeyOrNone())), Loose{}, true},
		{"the same in a right semi join, which returns the rows with a match",
			one(sideOf(JoinRightSemi, perKeyOrNone(), firstOf("k"))), one(sideOf(JoinRightSemi, perKeyOrNone())), Loose{}, true},
		{"the first rows per key with the rows without a key, and without them, in a right outer join",
			one(sideOf(JoinRightOuter, firstOrNone("k"))), one(sideOf(JoinRightOuter, firstOf("k"))), Loose{}, false},
		{"the same in a full outer join, kept or not",
			one(sideOf(JoinFullOuter, firstOrNone("k"))), one(sideOf(JoinFullOuter, firstOf("k"))), Loose{}, false},
		{"the same in a right anti join, kept or not",
			one(sideOf(JoinRightAnti, firstOrNone("k"))), one(sideOf(JoinRightAnti, firstOf("k"))), Loose{}, false},
		{"the same in an inner join, kept or not",
			one(sideOf(JoinInner, firstOrNone("k"))), one(sideOf(JoinInner, firstOf("k"))), Loose{}, true},
		{"the first rows per key that keep the rows without a key, of a side with one row per key, in a right outer join",
			one(sideOf(JoinRightOuter, perKeyOrNone(), firstOrNone("k"))), one(sideOf(JoinRightOuter, perKeyOrNone())), Loose{}, true},

		// --- A join that returns rows of the other side returns them in the
		// order of that side, with one row for every key as with several.
		{"the first two rows of the other side of a right semi join, and any two",
			one(otherRows(JoinRightSemi), two()), one(otherRows(JoinRightSemi), end(), two()), Loose{}, false},
		{"any two rows of the other side of a right semi join, and the first two",
			one(otherRows(JoinRightSemi), end(), two()), one(otherRows(JoinRightSemi), two()), Loose{}, true},
		{"the first two rows of the other side of a right anti join, and any two",
			one(otherRows(JoinRightAnti), two()), one(otherRows(JoinRightAnti), end(), two()), Loose{}, false},
		{"the first two rows of a right outer join, and any two",
			one(otherRows(JoinRightOuter), two()), one(otherRows(JoinRightOuter), end(), two()), Loose{}, false},
		{"the first two rows of a full outer join, and any two",
			one(otherRows(JoinFullOuter), two()), one(otherRows(JoinFullOuter), end(), two()), Loose{}, false},
		// The order of the other side may end on that side.
		{"the first two rows of the other side of a right semi join, and any two where that side ends its order",
			one(otherRows(JoinRightSemi), two()), one(otherRows(JoinRightSemi, end()), two()), Loose{}, false},
		{"any two rows of the other side of a right semi join that ends its order, and the first two",
			one(otherRows(JoinRightSemi, end()), two()), one(otherRows(JoinRightSemi), two()), Loose{}, true},
		// A join that returns rows of this side alone: each has one match
		// at most, so the order of the other side arranges nothing.
		{"two rows of a left outer join with one match at most, with the end of an order or without",
			one(otherRows(JoinLeftOuter), two()), one(otherRows(JoinLeftOuter), end(), two()), Loose{}, true},
	} {
		want, got := CanonBoth(c.source, c.result, c.loose, c.loose)
		if same := want == got; same != c.same {
			t.Errorf("%s: same = %v, want %v\nsource:\n%s\nresult:\n%s", c.name, same, c.same, want, got)
		}
	}

	// A plan without the ends of an order keeps every other step.
	with := one(by("c"), joined(), end(), two())
	if got, want := Dump(OrderKept(with)), Dump(one(by("c"), joined(), two())); got != want {
		t.Errorf("OrderKept gives\n%s\nwant\n%s", got, want)
	}
	if kept := one(by("c"), two()); OrderKept(kept) != kept {
		t.Errorf("OrderKept copies a plan that ends no order")
	}
}
