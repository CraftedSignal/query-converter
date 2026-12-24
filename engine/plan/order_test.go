package plan

import "testing"

// The expectations of CanonBoth are worked out by hand from what the steps
// return, never from the canonical text. The rule under test: a result may
// state an order of rows that its source does not ask for. A step that reads
// its rows in no stated order takes any of them, so the result that sorts
// first returns rows its source allows. The other way round is a difference,
// and so is an order that replaces one the source states.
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
	assign := func(name string, value Expr) Stage { return &Extend{Sets: []Assign{{Name: name, Value: value}}} }
	is := func(field, value string) Stage { return keep(&Cmp{Op: Eq, L: F(field), R: Str(value)}) }
	joined := func(right ...Stage) Stage {
		return &Join{Kind: JoinInner, Keys: []JoinKey{{Left: "k", Right: "k"}}, Right: bare(right...)}
	}
	five := &Limit{N: "5"}
	prev := func(field string) Expr { return &Call{Native: "prev", Args: []Expr{F(field)}} }

	for _, c := range []struct {
		name           string
		source, result *Query
		asked, loose   Loose
		same           bool
	}{
		// Any row of every k, and the latest row of every k: the latest is
		// one of them.
		{"one row per key in no order, and the first row per key by time",
			one(firstOf("k")), one(byTime, firstOf("k")), Loose{}, Loose{}, true},
		// The source asks for the latest row; any row is not it.
		{"the first row per key by time, and one row per key in no order",
			one(byTime, firstOf("k")), one(firstOf("k")), Loose{}, Loose{}, false},
		// The first row by a, and the first row by b, are two rows.
		{"the first row per key by one field, and by another",
			one(by("a"), firstOf("k")), one(by("b"), firstOf("k")), Loose{}, Loose{}, false},
		// The values of a group in no order, and in time order: the same
		// values, and time order is one of the orders.
		{"the values of a group in no order, and by time",
			one(list(Key{Name: "k"})), one(byTime, list(Key{Name: "k"})), Loose{}, Loose{}, true},
		{"the values of a group by time, and in no order",
			one(byTime, list(Key{Name: "k"})), one(list(Key{Name: "k"})), Loose{}, Loose{}, false},
		// The key computed in the grouping, or assigned before the rows are
		// put in time order for it.
		{"a computed key, with the order the result states between the assignment and the grouping",
			one(list(Key{Name: "j", Value: F("x")})), one(assign("j", F("x")), byTime, list(Key{Name: "j"})), Loose{}, Loose{}, true},
		// The source sorts what it lists and leaves open which row a key
		// keeps: the result may say which.
		{"one row per key in no order and then sorted, and the first by time and then sorted",
			one(firstOf("k"), by("a")), one(byTime, firstOf("k"), by("a")), Loose{}, Loose{}, true},
		// The source lists its rows in the order of a (the first row of a
		// key keeps its place); the result lists them by b.
		{"an order the source states is not replaced by another",
			one(by("a"), firstOf("k")), one(by("a"), firstOf("k"), by("b")), Loose{}, Loose{}, false},
		// Without an order before it the listing is in any order: by b is one.
		{"rows listed in no order, and sorted",
			one(is("a", "x")), one(is("a", "x"), by("b")), Loose{}, Loose{}, true},
		{"rows sorted, and listed in no order",
			one(is("a", "x"), by("b")), one(is("a", "x")), Loose{}, Loose{}, false},
		// Inside the right side of a join.
		{"one row per key in no order on the right of a join, and the first by time",
			one(joined(is("a", "x"), firstOf("k"))), one(joined(is("a", "x"), byTime, firstOf("k"))), Loose{}, Loose{}, true},
		{"the first by time on the right of a join, and one row per key in no order",
			one(joined(is("a", "x"), byTime, firstOf("k"))), one(joined(is("a", "x"), firstOf("k"))), Loose{}, Loose{}, false},
		// Two places: the result states an order at both, the source at the
		// second only, and there it is the same one.
		{"an order the source does not state before one it does",
			one(firstOf("k"), by("a"), firstOf("j")), one(byTime, firstOf("k"), by("a"), firstOf("j")), Loose{}, Loose{}, true},
		// Which rows a limit keeps is never left to this rule: five rows in
		// no order and the first five by a are the same only where the
		// source says its limit takes any rows (Unordered).
		{"five rows in no order, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), by("b"), five), Loose{}, Loose{}, false},
		{"five rows of a source that limits in no order, and the first five of a sort",
			one(is("a", "x"), five), one(is("a", "x"), by("b"), five), Loose{Unordered: true}, Loose{Unordered: true}, true},
		// A count does not read the order; the groups come in no order.
		{"groups counted, and counted after a sort",
			one(count), one(byTime, count), Loose{}, Loose{}, true},
		// The value of the row before depends on the order: in no order it
		// is the value of any other row, and time order is one order.
		{"the value of the row before in no order, and in time order",
			one(assign("p", prev("x"))), one(byTime, assign("p", prev("x"))), Loose{}, Loose{}, true},
		{"the value of the row before in time order, and in no order",
			one(byTime, assign("p", prev("x"))), one(assign("p", prev("x"))), Loose{}, Loose{}, false},
		// The groups listed by their count, where the source only names
		// the groups: the count is read by nothing but the order the result
		// lists them in (the lens Counted lets a result add such a count).
		{"the groups, and the groups listed by a count the result added",
			one(&Aggregate{Keys: []Key{{Name: "k"}}}), one(count, &Sort{Keys: []SortKey{{Value: F("n"), Desc: true}}}), Loose{}, Loose{Counted: true}, true},
		// Without that lens the count is a column the source does not have.
		{"the groups, and the groups with their count",
			one(&Aggregate{Keys: []Key{{Name: "k"}}}), one(count, &Sort{Keys: []SortKey{{Value: F("n"), Desc: true}}}), Loose{}, Loose{}, false},
		// A sort after a step that keeps the order of an earlier sort
		// replaces that order, wherever it stands.
		{"the first rows by one field after a test, and a second sort the source does not have",
			one(by("a"), firstOf("k"), is("a", "x")), one(by("a"), firstOf("k"), is("a", "x"), by("b")), Loose{}, Loose{}, false},
		// Another difference stays one, sorted or not.
		{"another test, and a sort",
			one(is("a", "x")), one(is("a", "y"), by("b")), Loose{}, Loose{}, false},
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
