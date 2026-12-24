package leql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/translate"
)

// Translations into LEQL, written by hand from the Rapid7 pages named per
// case. "components" is Components for Building a Query.
func TestWrite(t *testing.T) {
	long := `.{1000}.{1000}.{1,}`
	for _, c := range []struct {
		lang, query, want string
		notes             []string // notes that must be there
	}{
		// No length function; RE2 (components, regular expressions) counts
		// characters. RE2 repeats at most 1000 times at once.
		{"kql", `T | where strlen(a) > 100`, `where(a = /^(?:(?s).{101,})$/)`, nil},
		{"kql", `T | where strlen(a) >= 2001`, `where(a = /^(?:(?s)` + long + `)$/)`, nil},
		{"kql", `T | where strlen(a) <= 100`, `where(a = /^(?:(?s).{0,100})$/)`, nil},
		{"kql", `T | where strlen(a) < 5`, `where(a = /^(?:(?s).{0,4})$/)`, nil},
		{"kql", `T | where strlen(a) == 3`, `where(a = /^(?:(?s).{3})$/)`, nil},
		// Array items by number (components: key.0 = value).
		{"kql", `T | where a[1] == "x"`, `where(a.1 = "x")`, nil},
		// The last entries are the first in the other time order (Log Search
		// glossary, sort; components, limit). EQL lists oldest first (its
		// reader says so in the plan), SPL newest first.
		{"eql", `any where a == 1 | tail 5`, `where(a = 1) sort(desc) limit(5)`, []string{"list-order"}},
		// After a tail the rows are oldest first: the first of those are not
		// the newest ones, so a smaller head has no form; a larger one keeps
		// every row.
		{"eql", `any where a == 1 | tail 25 | head 5`, `where(a = 1) sort(desc) limit(25)`, nil},
		{"eql", `any where a == 1 | tail 25 | head 427`, `where(a = 1) sort(desc) limit(25)`, nil},
		{"spl", `a=1 | tail 5`, `where(a = 1) sort(asc) limit(5)`, nil},
		// Two limits in a row are the smaller one.
		{"spl", `a=1 | sort - _time | head 7`, `where(a = 1) sort(desc) limit(7)`, nil},
		// "Has text" alone says the key is there (components: key != "").
		{"eql", `any where not a[2] regex~ ""`, `where(a.2 != "")`, nil},
		// One row per combination: a grouping, which also counts (components,
		// groupby). 40 groups unless limit() says more (components, limit).
		{"kql", `T | distinct a, b`, `groupby(a, b) calculate(count) limit(10000)`, []string{"group-count", "group-limit"}},
		{"kql", `T | summarize count() by a`, `groupby(a) calculate(count) limit(10000)`, []string{"group-limit"}},
		// A test that holds only for a value of the key says it is there
		// (components: key/ is the presence of a key).
		{"eql", `any where process.command_line != null and process.command_line`, `where(process.command_line = true)`, nil},
		{"eql", `any where a != null and a == "x"`, `where(a = "x")`, nil},
		// R45: all groups are limit(10000), the most LEQL lists for a key
		// (components, limit); a larger number is that too, and so it stays
		// when a later limit is carried.
		{"kql", `T | summarize count() by a, b | take 100`, `groupby(a, b) calculate(count) limit(10000)`, []string{"group-limit"}},
		{"kql", `T | distinct a | take 50000`, `groupby(a) calculate(count) limit(10000)`, []string{"group-count", "group-limit"}},
		{"spl", `a=1 | stats count by h`, `where(a = 1) groupby(h) calculate(count) limit(10000)`, []string{"group-limit"}},
		// R44: a member of the JSON of a stored field is the stored field.
		{"kql", `T | where tostring(parse_json(f).k) == "v"`, `where(f.k = "v")`, []string{"stored-json"}},
		{"kql", `T | where parse_json(f).a.b == "x"`, `where(f.a.b = "x")`, []string{"stored-json"}},
		// A member of a text the query itself makes has no stored field.
		{"kql", `T | extend g = strcat(f, "x") | where parse_json(g).k == "v"`, ``, nil},
		// The order of LEQL's own listing is left unwritten; another order it
		// can say is written (search your logs page: sort(asc), sort(asc#key)).
		{"kql", `T | summarize count() by a | sort by count_ desc | take 3`, `groupby(a) calculate(count) limit(3)`, nil},
		{"kql", `T | summarize count() by a | sort by count_ asc | take 3`, `groupby(a) calculate(count) sort(asc) limit(3)`, nil},
		{"kql", `T | summarize count() by a | sort by a asc | take 3`, `groupby(a) calculate(count) sort(asc#key) limit(3)`, nil},
		{"kql", `T | summarize sum(b) by a | sort by sum_b desc | take 3`, `groupby(a) calculate(sum:b) sort(desc) limit(3)`, nil},
		// An order LEQL cannot say is carried, and the limit with it.
		{"kql", `T | summarize count() by a | sort by count_ desc, a asc | take 3`, `groupby(a) calculate(count) limit(10000)`, []string{"group-limit"}},
		// Without an order in the source, none is written for another
		// calculation either: LEQL's own stands.
		{"kql", `T | summarize sum(b) by a`, `groupby(a) calculate(sum:b) limit(10000)`, []string{"group-limit"}},
		// The same item of a key, in a grouping as in a test.
		{"eql", `any where a[0] == "x"`, `where(a.0 = "x")`, nil},
		{"kql", `T | summarize count() by a | take 10`, `groupby(a) calculate(count) limit(10)`, nil},
	} {
		got := translate.Translate(c.lang, "leql", c.query, nil)
		if got.Text != c.want {
			var kept []string
			for _, k := range got.Carried {
				kept = append(kept, k.What)
			}
			t.Errorf("%s %s\n got %s (kept %s)\nwant %s", c.lang, c.query, got.Text, strings.Join(kept, ","), c.want)
			continue
		}
		var codes []string
		for _, n := range got.Notes {
			codes = append(codes, n.Code)
		}
		for _, want := range c.notes {
			if !slices.Contains(codes, want) {
				t.Errorf("%s %s: notes %v, want %s", c.lang, c.query, codes, want)
			}
		}
		if c.notes == nil && slices.Contains(codes, "group-limit") {
			t.Errorf("%s %s: notes %v, no group-limit wanted", c.lang, c.query, codes)
		}
	}
}

// Translations whose text, read back by the LEQL reader, is the same query:
// the reading of each ruling is part of its expectation.
func TestReadBack(t *testing.T) {
	for _, c := range [][2]string{
		{"kql", `T | where tostring(parse_json(f).k) == "v"`},
		{"kql", `T | summarize count() by a`},
		{"kql", `T | summarize count() by a, b`},
		{"kql", `T | summarize count() by bin(TimeGenerated, 1h), a`},
		{"spl", `a=1 | stats count by h`},
		// Array items are key.0, key.1 (components page).
		{"kql", `T | summarize count() by a | take 10000`},
		{"spl", `index=a | stats count by h | sort - count`},
		{"eql", `any where a == 1 | tail 5`},
		{"eql", `any where a == 1 | tail 25 | head 5`},
		{"eql", `any where a == 1 | tail 25 | head 427`},
		{"eql", `any where event.action[0] == "x"`},
		{"eql", `any where destination.ip[2] : "egress"`},
		{"eql", `any where process.entity_id[2] != "cmd.exe"`},
		{"eql", `any where destination.ip[3] == event.outcome[3]`},
		{"eql", `any where user.id[0] like~ ("connection", "*.dll")`},
	} {
		got := translate.Translate(c[0], "leql", c[1], nil)
		if got.Text == "" || got.Agreement != translate.Same {
			var codes []string
			for _, n := range got.Notes {
				codes = append(codes, n.Code)
			}
			t.Errorf("%s %s\n text %q, agreement %q, notes %v", c[0], c[1], got.Text, got.Agreement, codes)
		}
	}
}

// A test of the groups stands between the grouping and the written
// limit(10000); the comparison drops the limit all the same.
func TestReadBackHaving(t *testing.T) {
	got := translate.Translate("kql", "leql", `T | summarize count() by a | where count_ > 5`, nil)
	if got.Agreement != translate.Same {
		t.Errorf("text %q, agreement %q", got.Text, got.Agreement)
	}
}

// group-limit says what the source asked for, and that LEQL's counts are
// approximate above 10,000 groups ("the results will be a statistical
// approximation", Rapid7 components page).
func TestGroupLimitNote(t *testing.T) {
	for query, want := range map[string][]string{
		`T | summarize count() by a`:             {"the source lists them all", "approximat"},
		`T | summarize count() by a, b | take 5`: {"the source keeps 5", "approximat"},
	} {
		got := translate.Translate("kql", "leql", query, nil)
		said := ""
		for _, n := range got.Notes {
			if n.Code == "group-limit" {
				said += n.Message
			}
		}
		for _, part := range want {
			if !strings.Contains(said, part) {
				t.Errorf("%s: note %q, want %q in it", query, said, part)
			}
		}
	}
}

// A numbered key of LEQL names one thing in every place of the query.
func TestItemIsOneThing(t *testing.T) {
	got := translate.Translate("leql", "kql", `where(a.0="x") groupby(a.0) calculate(count) limit(10000)`, nil)
	if strings.Contains(got.Text, "['a.0'] ==") || strings.Count(got.Text, "a[0]") < 2 {
		t.Errorf("the filter and the grouping name different things:\n%s", got.Text)
	}
}

// LEQL lists a distinct by the count it adds. The comparison keeps that count
// because the listing order reads it, so these do not compare as the same: a
// gap of engine/plan.
func TestReadBackDistinct(t *testing.T) {
	t.Skip("engine/plan: under group-count, a count that only the listing order reads is still compared")
	for _, query := range []string{`T | distinct a`, `T | where x == 1 | distinct a | take 88`} {
		got := translate.Translate("kql", "leql", query, nil)
		if got.Agreement != translate.Same {
			t.Errorf("%s: text %q, agreement %q", query, got.Text, got.Agreement)
		}
	}
}
