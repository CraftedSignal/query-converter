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
		{"spl", `a=1 | tail 5`, `where(a = 1) sort(asc) limit(5)`, []string{"list-order"}},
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
		{"kql", `T | distinct a`},
		{"kql", `T | where x == 1 | distinct a | take 88`},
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

// The comparison drops the written limit(10000) only directly after the
// grouping, or after a sort: a test of the groups between them is a gap of
// engine/plan.
func TestReadBackHaving(t *testing.T) {
	got := translate.Translate("kql", "leql", `T | summarize count() by a | where count_ > 5`, nil)
	if got.Agreement != translate.Same {
		t.Errorf("text %q, agreement %q", got.Text, got.Agreement)
	}
}
