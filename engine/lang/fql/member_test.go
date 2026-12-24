package fql_test

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Ways writing a member of the JSON of a stored field (ruling R44) can fail:
//
//  1. The member stays carried although the stored field says it.
//  2. It is written and nothing says it holds only where the JSON was read
//     when the event was stored, or one member is noted more than once (the
//     writer tries a step before it writes it, and asks twice for "empty").
//  3. A negation drops the events without the member.
//  4. A member of a column the query made, or an item by its number, is
//     written as a property of that name.
//  5. A note stays behind for a step that is carried after all.
//  6. The text does not read back as the same query.
func TestStoredMember(t *testing.T) {
	for _, c := range []struct {
		name, where, text string
		notes             int
	}{
		{"a member", `parse_json(a).k == "x"`, `a.k:['x']`, 1},
		{"a member of a member, negated", `parse_json(a)["k"]["l"] != "x"`, `a.k.l:null,a.k.l:!['x']`, 1},
		{"a text test on a converted member", `tostring(parse_json(a).k) contains "x"`, `a.k:~*'*x*'`, 1},
		{"an empty member", `isempty(parse_json(a).k)`, `a.k:null,a.k:['']`, 1},
		// Another test needs the member, so its negation names no missing one.
		{"a member another test needs", `(parse_json(a).k endswith "x" or parse_json(a).k endswith "y") and parse_json(a).k !startswith "z"`, `(a.k:~*'*x',a.k:~*'*y')+a.k:~*!'z*'`, 3},
		{"two members", `parse_json(a).k == "x" and parse_json(a).m == 1`, `a.k:['x']+a.m:1`, 2},
		{"a column the query made", `strcat(b, c) != "" | extend j = strcat(b, c) | where parse_json(j).k == "x"`, ``, 0},
		{"an item by its number", `parse_json(a)[0] == "x"`, ``, 0},
		{"a condition that stays carried", `parse_json(a).k == "x" or b == c`, ``, 0},
	} {
		out := translate.Translate(plan.KQL, plan.FQL, "T\n| where "+c.where, nil)
		notes := 0
		for _, n := range out.Notes {
			if n.Code == plan.NoteStoredJSON {
				notes++
			}
		}
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s", c.name, out.SelfCheck)
		}
		if c.text != "" && (out.Text != c.text || out.Agreement != translate.Same) {
			t.Errorf("%s: %q (%s) %s, want %q read back the same", c.name, out.Text, out.Agreement, out.Difference, c.text)
		}
		// Each carried case is one filter that cannot be said, so any text at
		// all would be a test of something else.
		if c.text == "" && out.Text != "" {
			t.Errorf("%s: %q, want it carried", c.name, out.Text)
		}
		if notes != c.notes {
			t.Errorf("%s: %d %s notes, want %d (%s)", c.name, notes, plan.NoteStoredJSON, c.notes, out.Text)
		}
	}
}

// Ways writing a time test with "now" can fail:
//
//  1. "now() - 5m" stays carried as arithmetic although 'now-5m' says it.
//  2. A test with the moment on the left stays carried, or is written with the
//     operator unturned.
//  3. Something else than a span taken from now is written as 'now-…'.
func TestNowComparisons(t *testing.T) {
	for _, c := range []struct{ name, where, text string }{
		{"now minus a span", `Timestamp >= now() - 5m`, `| timerange(5m)`},
		{"later than now minus a span", `t > now() - 60d and a == 1`, `t:>'now-60d'+a:1`},
		{"before now minus a span", `t < now() - 1h`, `t:<'now-1h'`},
		{"now on the left", `now() between (From .. Until)`, `From:<='now'+Until:>='now'`},
		{"now minus a span on the left", `now() - 1d < t`, `t:>'now-1d'`},
		{"now plus a span", `t < now() + 1h`, ``},
		{"a field minus a span", `t < u - 1h`, ``},
		// The relative times of CrowdStrike's public FQL texts count in h and
		// d; another unit is written only where it is a whole number of those.
		{"whole days", `t < ago(7d)`, `t:<'now-7d'`},
		{"minutes that are whole hours", `t < ago(120m)`, `t:<'now-2h'`},
		{"minutes that are a whole day", `t < ago(1440m)`, `t:<'now-1d'`},
		{"seconds that are a whole hour", `t < ago(3600s)`, `t:<'now-1h'`},
		{"minutes", `t < ago(5m)`, ``},
		{"minutes and a part of an hour", `t < ago(90m)`, ``},
		{"seconds", `t < ago(30s)`, ``},
		{"milliseconds", `t < ago(500ms)`, ``},
	} {
		out := translate.Translate(plan.KQL, plan.FQL, "T\n| where "+c.where, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s", c.name, out.SelfCheck)
		}
		if c.text != "" && (out.Text != c.text || out.Agreement != translate.Same) {
			t.Errorf("%s: %q (%s) %s, want %q read back the same", c.name, out.Text, out.Agreement, out.Difference, c.text)
		}
		if c.text == "" && out.Text != "" {
			t.Errorf("%s: %q, want it carried", c.name, out.Text)
		}
	}
}
