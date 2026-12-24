package leql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/leql"
	"github.com/craftedsignal/query-converter/engine/plan"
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
		// select() renames keys, and where() tests the keys of the event
		// (Rapid7 components page: "you can change the order and rename the
		// keys"; "pair the select() clause with a where() clause"). Copies and
		// renames are one list of aliases over the event's own keys.
		{"spl", `a=1 | eval a=b | where a=2 | table a`, `select(b as a) where(a = 1 AND b = 2)`, nil},
		{"spl", `a=1 | eval b=a | eval a=c | where b=1 | where a=2 | table a b`, `select(c as a, a as b) where(a = 1 AND c = 2)`, nil},
		{"spl", `a=1 | rename a AS b | eval a=c | where b=1 | where a=2 | table a b`, `select(c as a, a as b) where(a = 1 AND c = 2)`, nil},
		{"kql", `T | extend a=b,b=c | where a==1 and b==2 | project a,b`, `select(b as a, c as b) where(b = 1 AND c = 2)`, nil},
		{"spl", `a=1 | eval d=a | fields - a | where d=1 | table d`, `select(a as d) where(a = 1)`, nil},
		{"spl", `a=1 | eval d=a | fields - a | eval a=b | where d=1 | where a=2 | table d a`, `select(a as d, b as a) where(a = 1 AND b = 2)`, nil},
		{"spl", `x=1 | eval a=b | where a=c | table a c`, `select(b as a, c) where(x = 1 AND b == c)`, nil},
		{"kql", `T | where x == 1 | project y, z | project-rename w = y`, `select(y as w, z) where(x = 1)`, nil},
		// A list that a later list makes unobservable is not written.
		{"kql", `T | project a,b | where a==1 | project b`, `select(b) where(a = 1)`, nil},
		// A computed column is not a key literal, and without where() there is
		// no select(): both stay beside the query.
		{"kql", `T | where x == 1 | extend y = strlen(a) | project y`, `where(x = 1)`, nil},
		{"kql", `T | project a | project b = a`, ``, nil},
		// A list before a grouping is not one of these.
		{"kql", `T | where x == 1 | extend b = a | summarize count() by b | take 3`, `where(x = 1)`, nil},
		// limit(10000) cuts nothing, so the reader adds no order for it: the
		// source's order is written.
		{"kql", `T | summarize count() by a | sort by count_ desc`, `groupby(a) calculate(count) sort(desc) limit(10000)`, []string{"group-limit"}},
		// The order is left out only beside a written limit() that cuts it:
		// here the limit is not written.
		{"kql", `T | summarize count() by a | sort by count_ desc | top 10 by count_`, `groupby(a) calculate(count) sort(desc) limit(10000)`, []string{"group-limit"}},
		// The entries are ordered and cut before the columns are chosen.
		{"kql", `T | where x == 1 | sort by TimeGenerated asc | take 5 | project a`, `select(a) where(x = 1) sort(asc) limit(5)`, nil},
		// Two cuts in one order of time are the smaller one.
		{"kql", `T | where x == 1 | top 5 by TimeGenerated | top 10 by TimeGenerated`, `where(x = 1) sort(desc) limit(5)`, nil},
		// Another order, a test of a column made in between, or a cut of no
		// order first: the second step is not the first one's.
		{"kql", `T | where x == 1 | top 10 by TimeGenerated desc | top 5 by TimeGenerated asc`, `where(x = 1) sort(desc) limit(10)`, nil},
		{"kql", `T | where x == 1 | top 10 by TimeGenerated | extend n = strlen(a) | where n > 1 | top 5 by TimeGenerated`, `where(x = 1) sort(desc) limit(10)`, nil},
		{"kql", `T | where x == 1 | take 10 | top 5 by TimeGenerated`, `where(x = 1) limit(10)`, nil},
		{"spl", `a=1 | head 10 | tail 5`, `where(a = 1) sort(desc) limit(10)`, nil},
		// An order of time slices is not LEQL's own: it is kept, not dropped.
		{"kql", `T | summarize count() by bin(TimeGenerated, 1h) | sort by count_ desc`, `calculate(count) timeslice(1h)`, nil},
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
		{"kql", `T | where x == 1 | sort by TimeGenerated asc | take 5 | project a`},
		{"kql", `T | summarize count() by a | sort by count_ desc`},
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
		// The number of a later grouping is not one of this one.
		`T | summarize count() by a, b | summarize count() by a | take 5`: {"the source lists them all"},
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

// A distinct is written as a count of each value, which the source does not
// ask for; the text reads back as the same query all the same.
func TestReadBackDistinct(t *testing.T) {
	for _, query := range []string{`T | distinct a`, `T | where x == 1 | distinct a | take 88`} {
		got := translate.Translate("kql", "leql", query, nil)
		if got.Agreement != translate.Same {
			t.Errorf("%s: text %q, agreement %q", query, got.Text, got.Agreement)
		}
	}
}

// The 40 groups of a query without limit() are not part of it (ruling R51): no
// target gets an order or a limit, and where the grouping is written a note
// says what LEQL itself lists. A written limit() is carried under its own
// text where a target cannot say it.
func TestDefaultGroups(t *testing.T) {
	for _, target := range []string{"kql", "spl", "sigma", "eql", "fql"} {
		got := translate.Translate("leql", target, `where(x=1) groupby(a) having(count > 5)`, nil)
		said := ""
		for _, n := range got.Notes {
			if n.Code == "group-limit" {
				said += n.Message
			}
		}
		// EQL and FQL have no grouping: they keep it as LEQL's own text, and a
		// note that speaks of the translated step is not shown beside it.
		kept := slices.ContainsFunc(got.Carried, func(c plan.Carried) bool { return c.Reason.Lossy() && c.Text == "groupby(a)" })
		if want := target == "eql" || target == "fql"; kept != want {
			t.Errorf("%s: grouping kept as text = %v, want %v", target, kept, want)
		}
		if strings.Contains(said, "40") == kept {
			t.Errorf("%s: note of the 40 groups %q, with the grouping kept as text = %v", target, said, kept)
		}
		for _, c := range got.Carried {
			if c.What == "sort" || c.What == "limit" {
				t.Errorf("%s: carried %s %q, which the query does not say", target, c.What, c.Text)
			}
		}
	}
	got := translate.Translate("leql", "sigma", `where(x=1) groupby(a) having(count > 5) limit(5)`, nil)
	if !slices.ContainsFunc(got.Carried, func(c plan.Carried) bool { return strings.Contains(c.Text, "limit(5)") }) {
		t.Errorf("the written limit is not what is carried: %v", got.Carried)
	}
}

// select() names the columns a result shows, so it comes after the order and
// the limit of the entries.
func TestSelectLast(t *testing.T) {
	got := translate.Translate("leql", "spl", `where(a=1) select(x) sort(asc) limit(5)`, nil)
	sorted, listed := strings.Index(got.Text, "sort"), strings.Index(got.Text, "table x")
	if sorted < 0 || listed < sorted || !strings.Contains(got.Text, "head 5") {
		t.Errorf("the order does not see the event time:\n%s", got.Text)
	}
}

// What select() cannot say is not hidden by what it can: a computed column
// keeps every step of the chain beside the query.
func TestSelectKeepsWholeChain(t *testing.T) {
	got := translate.Translate("kql", "leql", `T | where x == 1 | extend b = a | extend c = strlen(b) | project b, c`, nil)
	var kept []string
	for _, c := range got.Carried {
		kept = append(kept, c.Text)
	}
	for _, step := range []string{"extend b = a", "extend c = strlen(b)", "project b, c"} {
		if !slices.ContainsFunc(kept, func(s string) bool { return strings.Contains(s, step) }) {
			t.Errorf("%q is in neither the query nor beside it: %q, %v", step, got.Text, kept)
		}
	}
}

// The default note says what LEQL lists for this query.
func TestDefaultNote(t *testing.T) {
	for query, want := range map[string]string{
		`groupby(a)`:                                "the 40 most common groups",
		`groupby(a) calculate(count)`:               "the 40 most common groups",
		`groupby(a) sort(asc)`:                      "lists 40 groups unless",
		`groupby(a) sort(desc#key)`:                 "lists 40 groups unless",
		`groupby(a) calculate(sum:b)`:               "lists 40 groups unless",
		`groupby(a, b)`:                             "40 groups for each key",
		`groupby(a) calculate(count) timeslice(1h)`: "40 groups for each key",
	} {
		said := ""
		for _, n := range leql.Read(query).Notes {
			if n.Code == plan.NoteGroupLimit {
				said = n.Message
			}
		}
		if !strings.Contains(said, want) {
			t.Errorf("%s: note %q, want %q in it", query, said, want)
		}
	}
}

// A value with a leading zero is text, so that no writer drops the zero. An
// ordering compares numbers, and there it is the number.
func TestLeadingZero(t *testing.T) {
	for query, want := range map[string]string{
		`where(service=0365)`:   `$service "0365"`,
		`where(service!=-0365)`: `$service "-0365"`,
		`where(a=0365.5)`:       `$a "0365.5"`,
		`where(a IN [0365, 7])`: `["0365" 7]`,
		`where(a=0)`:            `$a 0)`,
		`where(a=0.5)`:          `$a 0.5)`,
		`where(a=-0.5)`:         `$a -0.5)`,
		`where(a>010)`:          `$a 10)`,
		`where(a<=-007.5)`:      `$a -7.5)`,
	} {
		if got := plan.Dump(leql.Read(query)); !strings.Contains(got, want) {
			t.Errorf("%s: plan %q, want %q in it", query, got, want)
		}
	}
	got := translate.Translate("leql", "kql", `where(service=0365 AND result=x)groupby(ip)`, nil)
	if got.SelfCheck != "" || !strings.Contains(got.Text, `"0365"`) {
		t.Errorf("self-check %q: %s", got.SelfCheck, got.Text)
	}
}

// A limit of as many groups as there are to list adds no order to carry.
func TestLimitThatCutsNothing(t *testing.T) {
	got := translate.Translate("leql", "sigma", `where(x=1) groupby(a) having(count > 5) limit(10000)`, nil)
	if len(got.Carried) != 0 {
		t.Errorf("carried %v:\n%s", got.Carried, got.Text)
	}
}

// LEQL's own select() is read back: a swap, and an alias beside a plain key.
func TestSelectAliasesReadBack(t *testing.T) {
	for _, query := range []string{`select(y as x, x as y) where(z = 1)`, `select(b as a, b) where(z = 1)`} {
		if got := leql.Write(leql.Read(query)).Text; got != query {
			t.Errorf("%s: got %s", query, got)
		}
	}
}
