package eql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/eql"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// The expected EQL is written by hand.
//
// head and tail: the EQL syntax page, "Pipes": head returns matches "starting
// with the earliest", tail "starting with the most recent".
// Array index: Elasticsearch's EqlParser rejects one ("Array indexes are not
// supported"); only EQL text that came with one gets it back.
// Regular expressions: Lucene has no anchors and no "\b", and "regex" matches
// the whole value, so an anchor or a word boundary beside plain text is
// written as what may stand there.
// notCompared are the queries whose correct result the comparison does not
// yet take for the source.
var notCompared = map[string]bool{
	// "\r?$" is written "(\r)?", which reads back as another regex text.
	`T | where c matches regex @"a(\r?$)"`:   true,
	`T | where c matches regex @"a(-|\r?$)"`: true,
}

func TestWriteForms(t *testing.T) {
	const word = `[^0-9A-Za-z_]`
	for _, c := range []struct {
		source, query string
		want          []string // parts of the written text
		carried       string   // what is kept as text for a lossy reason, comma-separated
		not           string   // text the result must not have
		note          string   // a note the result has
		quiet         bool     // no note about the order of rows
	}{
		{source: "kql", query: `T | where u == "a" | top 10 by TimeGenerated desc`, want: []string{"\n| tail 10"}},
		{source: "kql", query: `T | where u == "a" | top 10 by TimeGenerated asc`, want: []string{"\n| head 10"}},
		{source: "kql", query: `T | where u == "a" | sort by TimeGenerated desc | take 3`, want: []string{"\n| tail 3"}},
		{source: "kql", query: `T | where u == "a" | top 10 by Count`, carried: "top"},
		{source: "kql", query: `T | where TargetResources[0] == "x"`, carried: "index"},
		{source: "kql", query: `T | where isnotempty(TargetResources[0])`, carried: "index"},
		{source: "fql", query: `TargetResources[0].userPrincipalName:'x'`, carried: "index"},
		{source: "eql", query: `any where process.args[0] == "a"`, want: []string{`process.args[0] == "a"`}},
		{source: "kql", query: `T | where c matches regex @"\.c(\s|$)"`, want: []string{`c regex ".*\\.c((\\s).*)?"`}},
		{source: "kql", query: `T | where c matches regex @"(?i)\.(vstm|cab)\b"`, want: []string{`c regex~ ".*\\.(vstm|cab)(` + word + `.*)?"`}},
		{source: "kql", query: `T | where c matches regex @"\bfoo\b"`, want: []string{`c regex "(.*` + word + `)?foo(` + word + `.*)?"`}},
		{source: "kql", query: `T | where c matches regex @"(^|&)r=x"`, want: []string{`c regex "(.*(\\&))?r=x.*"`}},
		{source: "kql", query: `T | where c matches regex @"\.ru(\b|/)"`, want: []string{`c regex ".*\\.ru((` + word + `|/).*)?"`}},
		{source: "kql", query: `T | where c matches regex @"Create\b.*\bSystem"`, want: []string{`c regex ".*Create` + word + `(.*` + word + `)?System.*"`}},
		// A brace that opens no "{n,m}" stands for itself, which Lucene says
		// with a backslash, and a "?" after it makes the brace optional.
		{source: "kql", query: `T | where c matches regex @"a\\{?s\\}?x"`, want: []string{`c regex ".*a\\\\\\{?s\\\\\\}?x.*"`}},
		{source: "kql", query: `T | where c matches regex @"a{2,3}?b}?"`, want: []string{`c regex ".*a{2,3}b\\}?.*"`}},
		// "\b.*" before a word needs a character that ends the first word;
		// before anything else the boundary holds with nothing between.
		{source: "kql", query: `T | where c matches regex @"sed\b.*(rc|systemd)"`, want: []string{`c regex ".*sed` + word + `.*(rc|systemd).*"`}},
		{source: "kql", query: `T | where c matches regex @"sed\b.*-i"`, want: []string{`c regex ".*sed(` + word + `.*)?-i.*"`}},
		{source: "kql", query: `T | where c matches regex @"k.*\bfoo"`, want: []string{`c regex ".*k.*` + word + `foo.*"`}},
		{source: "kql", query: `T | where c matches regex @"sed\b.*[-a-z]"`, carried: "regex-syntax"},
		{source: "kql", query: `T | where c matches regex @"u(\?.*)?(#.*)?$"`, want: []string{`c regex ".*u(\\?.*)?(\\#.*)?"`}},
		// A boundary beside a character that is no word character, or beside
		// something that may be empty, says something else.
		{source: "kql", query: `T | where c matches regex @"a-\b.x"`, carried: "regex-syntax"},
		{source: "kql", query: `T | where c matches regex @"ab?\b"`, carried: "regex-syntax"},
		{source: "kql", query: `T | where c matches regex @"a(\s|$)b"`, carried: "regex-syntax"},

		// Nothing of the source vanishes: a sort that only picked the rows of
		// a limit is carried when the limit is.
		{source: "kql", query: `T | where u == "a" | sort by TimeGenerated desc | where b == "2" | take 3000000000`, carried: "sort,after-carried-step", not: "| head"},
		{source: "kql", query: `T | where u == "a" | sort by TimeGenerated desc | where b matches regex @"\Bx" | take 5`, carried: "sort,regex-syntax,after-carried-step", not: "| tail"},

		// Limits: head is the N earliest and tail the N latest events, listed
		// oldest first. A limit of rows in no stated order asks for any N rows, so
		// the N earliest answer it; an order by anything else has no pipe.
		{source: "kql", query: `T | where u == "a" | take 5`, want: []string{"\n| head 5"}, quiet: true},
		{source: "kql", query: `T | where u == "a" | take 100 | take 5`, want: []string{"\n| head 5"}, not: "head 100", quiet: true},
		{source: "kql", query: `T | where u == "a" | sort by b, TimeGenerated asc | take 5`, carried: "sort,after-carried-step", not: "| head"},
		{source: "kql", query: `T | where u == "a" | top 5 by b`, carried: "top"},
		{source: "kql", query: `T | where u == "a" | top 100 by TimeGenerated desc | take 5`, want: []string{"\n| tail 5"}, not: "head", note: "list-order"},
		{source: "kql", query: `T | where u == "a" | sort by TimeGenerated desc | take 100 | take 5`, want: []string{"\n| tail 5"}, not: "head", note: "list-order"},
		{source: "kql", query: `T | where u == "a" | sort by TimeGenerated asc | take 5`, want: []string{"\n| head 5"}},
		{source: "kql", query: `T | where u == "a" | sort by b | take 5`, carried: "sort,after-carried-step", not: "| head"},
		{source: "spl", query: `index=x a=1 | head 5`, want: []string{"\n| tail 5"}, not: "| head", note: "list-order"},
		{source: "spl", query: `index=x a=1 | tail 5`, want: []string{"\n| head 5"}, not: "| tail", quiet: true},
		{source: "spl", query: `index=x a=1 | sort - _time | head 100 | head 5`, want: []string{"\n| tail 5"}, not: "| head", note: "list-order"},
		{source: "spl", query: `index=x a=1 | sort _time | head 5`, want: []string{"\n| head 5"}, not: "tail"},
		{source: "leql", query: `where(a=1) limit(5)`, want: []string{"\n| tail 5"}, not: "| head", note: "list-order"},
		{source: "eql", query: "any where a == 1\n| tail 100\n| head 5", want: []string{"\n| tail 100\n| head 5"}, not: "sort"},
		// "\b.*" at the open end of a search is the boundary alone.
		{source: "kql", query: `T | where c matches regex @"foo\b.*"`, want: []string{`c regex ".*foo(` + word + `.*)?"`}},
		{source: "kql", query: `T | where c matches regex @".*\bfoo"`, want: []string{`c regex "(.*` + word + `)?foo.*"`}},
		{source: "kql", query: `T | where c matches regex @"^.*\bnet\b.*$"`, want: []string{`c regex "(.*` + word + `)?net(` + word + `.*)?"`}},
		// "\r?$" is the end of the value, or a CR that ends it.
		{source: "kql", query: `T | where c matches regex @"a(\r?$)"`, want: []string{`c regex ".*a(\r)?"`}},
		{source: "kql", query: `T | where c matches regex @"a(-|\r?$)"`, want: []string{`c regex ".*a((-).*|\r)?"`}},
		// R44: a member of the JSON text of a field.
		{source: "kql", query: `T | where parse_json(F).a.b == "x"`, want: []string{`F.a.b == "x"`}, note: "stored-json"},
		{source: "kql", query: `T | where isnull(parse_json(F).k)`, want: []string{`?F.k == null`}, note: "stored-json"},
		{source: "kql", query: `T | where parse_json(F)[0].a == "x"`, carried: "index"},
		{source: "kql", query: `T | extend P = strcat(F, "") | where parse_json(P).a == "x"`, carried: "extend,after-carried-step"},
		// "unique" keeps the first event in time, SPL's "dedup" the first in
		// its search order, which is the newest.
		{source: "eql", query: `any where a == 1 | unique b`, want: []string{"| unique b"}, not: "sort"},
		{source: "eql", query: `any where a == 1 | unique_count b`, want: []string{"| unique_count b"}, not: "sort"},
		{source: "eql", query: `any where a == 1 | sort @timestamp | unique_count b`, want: []string{"| sort @timestamp\n| unique_count b"}},

		// length() counts UTF-16 units.
		{source: "kql", query: `T | where strlen(a) > 5`, want: []string{`length(a) > 5`}, note: "function-nuance"},
		{source: "eql", query: `any where length(a) > 5`, want: []string{`length(a) > 5`}, note: "function-nuance"},
	} {
		out := translate.Translate(c.source, plan.EQL, c.query, nil)
		var lost []string
		for _, carried := range out.Carried {
			if carried.Reason.Lossy() {
				lost = append(lost, carried.What)
			}
		}
		var wantLost []string
		if c.carried != "" {
			wantLost = strings.Split(c.carried, ",")
		}
		if c.not != "" && strings.Contains(out.Text, c.not) {
			t.Errorf("%s %s:\n%s\nmust not have %q", c.source, c.query, out.Text, c.not)
		}
		if c.note != "" && !slices.ContainsFunc(out.Notes, func(n plan.Note) bool { return n.Code == c.note }) {
			t.Errorf("%s %s: no note %s", c.source, c.query, c.note)
		}
		if !slices.Equal(lost, wantLost) {
			t.Errorf("%s %s: kept as text %q, want %q\n%s", c.source, c.query, lost, wantLost, out.Text)
		}
		for _, part := range c.want {
			if !strings.Contains(out.Text, part) {
				t.Errorf("%s %s:\n%s\nwants %q", c.source, c.query, out.Text, part)
			}
		}
		for _, note := range out.Notes {
			if c.quiet && (note.Code == plan.NoteRowOrder || note.Code == plan.NoteListOrder) {
				t.Errorf("%s %s: note %s (%s)\n%s", c.source, c.query, note.Code, out.Difference, out.Text)
			}
			if note.Code == plan.NoteNotConfirmed && !notCompared[c.query] {
				t.Errorf("%s %s: not confirmed (%s)\n%s", c.source, c.query, out.Difference, out.Text)
			}
		}
	}
}

// Stacked pipes read by the EQL reader must survive KQL's check of its own
// output.
func TestStackedLimitsIntoKQL(t *testing.T) {
	for _, q := range []string{"any where a == 1 | tail 100 | head 5", "any where a == 1 | tail 100 | tail 5", "any where a == 1 | tail 5"} {
		out := translate.Translate(plan.EQL, plan.KQL, q, nil)
		if out.SelfCheck != "" || out.Native != out.Steps {
			t.Errorf("%s: self-check %q, %d of %d steps\n%s", q, out.SelfCheck, out.Native, out.Steps, out.Text)
		}
	}
}

// A negated conjunction must read back to the text it was written from. The
// reader folds "?x == null or not ..." into a plain negation only where the
// test reads the field itself, so a test through a function, or through a
// stored member, needs a form that is the same both ways.
func TestNegatedConjunctionIsStable(t *testing.T) {
	for _, q := range []string{
		`T | where not(tostring(x) has "google" and tostring(x) has "amd")`,
		`T | where not(tostring(x) == "a" and tostring(x) == "b")`,
		`T | where y == "1" and not(tostring(x) contains "a" and tostring(x) contains "b")`,
		`T | where not(tolower(x) == "a" and tolower(x) == "b")`,
		`T | where not(parse_json(f).a has "google" and parse_json(f).b has "amd")`,
		`T | where not(tostring(parse_json(f).a) has "google" and tostring(parse_json(f).b) has "amd")`,
		`T | where not(x has "google" and x has "amd")`,
	} {
		out := translate.Translate(plan.KQL, plan.EQL, q, nil)
		if out.SelfCheck != "" || out.Native != out.Steps {
			t.Errorf("%s: self-check %q, %d of %d steps\n%s", q, out.SelfCheck, out.Native, out.Steps, out.Text)
		}
	}
}

// SPL's "dedup" keeps the first row in its search order, the newest, so the
// order EQL's pipes work in must be said.
func TestUniqueKeepsTheEarliestInSPL(t *testing.T) {
	for _, q := range []string{"any where a == 1 | unique b", "any where a == 1 | unique_count b"} {
		out := translate.Translate(plan.EQL, plan.SPL, q, nil)
		at, dedup := strings.Index(out.Text, "| sort 0 _time"), strings.Index(out.Text, "| dedup b")
		if at < 0 || dedup < at {
			t.Errorf("%s: no time order before the dedup\n%s", q, out.Text)
		}
	}
}

const twoSteps = "sequence by h [any where a == 1] [any where a == 2]"

// lastEventNote is what the note on a limit of sequences says.
const lastEventNote = "last event"

func sequenceNoted(notes []plan.Note) bool {
	return slices.ContainsFunc(notes, func(n plan.Note) bool {
		return n.Code == plan.NoteSequenceMatching && strings.Contains(n.Message, lastEventNote)
	})
}

// Elastic says "head" starts "with the earliest matches" and "tail" "with the
// most recent matches", and not which event of a sequence places it. The
// reader takes its last event and says so wherever a pipe picks sequences.
func TestSequenceLimitIsNoted(t *testing.T) {
	for query, want := range map[string]bool{
		twoSteps + " | head 2":                 true,
		twoSteps + " | tail 2":                 true,
		twoSteps + " | filter b == 1 | tail 2": true,
		twoSteps + " | unique b | head 2":      true,
		twoSteps + " | head 2 | tail 1":        true,
		twoSteps:                               false,
		twoSteps + " | sort b | head 2":        false,
		twoSteps + " | count b | head 2":       false,
		"any where a == 1 | head 2":            false,
		"any where a == 1 | unique b | tail 2": false,
	} {
		if got := sequenceNoted(eql.Read(query).Notes); got != want {
			t.Errorf("%s: noted %v, want %v", query, got, want)
		}
	}
}

// A limit on sequences keeps its end whatever language the plan came from:
// the plan form takes the first, or the last, sequences by time.
func TestSequenceLimitKeepsItsEnd(t *testing.T) {
	for _, lang := range []string{plan.EQL, plan.KQL, plan.SPL, plan.LEQL} {
		for _, pipes := range []string{"head 2", "tail 2", "head 2\n| tail 1", "tail 5\n| head 2"} {
			q := eql.Read(twoSteps + " | " + strings.ReplaceAll(pipes, "\n", " "))
			q.Lang, q.Notes = lang, nil
			res := eql.Write(q)
			got := res.Text
			if at := strings.Index(got, "]"); at >= 0 {
				got = strings.Join(strings.Fields(got[strings.LastIndex(got, "]")+1:]), " ")
			}
			want := strings.Join(strings.Fields("| "+pipes), " ")
			if got != want || res.Lossy() {
				t.Errorf("%s %q: pipes %q, want %q\n%s", lang, pipes, got, want, res.Text)
			}
			if lang != plan.EQL && !sequenceNoted(res.Notes) {
				t.Errorf("%s %q: the writer does not note the limit", lang, pipes)
			}
		}
	}
}
