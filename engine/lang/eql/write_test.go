package eql_test

import (
	"slices"
	"strings"
	"testing"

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
func TestWriteForms(t *testing.T) {
	const word = `[^0-9A-Za-z_]`
	for _, c := range []struct {
		source, query string
		want          []string // parts of the written text
		carried       string   // what is kept as text for a lossy reason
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
			wantLost = []string{c.carried}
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
			// The comparison does not yet take "head" for the earliest events
			// by time, nor "\{" for a brace written bare; both rules belong
			// to plan.
			if note.Code == plan.NoteNotConfirmed && !strings.HasSuffix(c.query, "asc") && !strings.Contains(c.query, "}?") {
				t.Errorf("%s %s: not confirmed (%s)\n%s", c.source, c.query, out.Difference, out.Text)
			}
		}
	}
}
