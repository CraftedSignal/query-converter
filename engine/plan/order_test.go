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
	// free: the source's language gives its rows no order of their own.
	free := Loose{AnyOrder: true}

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
		// --- Another difference stays one, sorted or not.
		{"another test, and a sort",
			one(is("a", "x")), one(is("a", "y"), by("b")), free, free, false},
		// A backslash before x gives the letter x where the whole value is
		// matched (canon_test.go, "a backslash before x where it gives the
		// letter x"): the two tests differ, with a sort beside one or not.
		{"two tests that differ, and a sort beside the second",
			one(whole(`aA+`)), one(by("b"), whole(`a\x41+`)), free, free, false},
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
