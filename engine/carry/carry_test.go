package carry

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Ways a carrier can fail, each pinned below:
//
//  1. Carried text is not restored byte for byte (trailing spaces, blank
//     lines, a carriage return, characters of the target's comment syntax).
//  2. Carried text ends its comment early and the rest runs as query text.
//  3. A plain comment of the source reads back as part of a carrier.
//  4. The partial-result header is read back as a comment and piles up.
//  5. Text that starts or ends with a backtick joins the three backticks of
//     an SPL comment, which then ends one character early or late.
//  6. A carried time range reads back as a plain comment, so that a second
//     translation no longer knows it is one.

var nasty = []string{
	"transaction host maxspan=5m",
	"where a == 1  ",
	"mv-apply x on (\n\n  where x > 1\n)",
	"eval note=\"*/ // ``` end\"",
	"rex \"(?<u>\\w+)\"\r\n| stats count",
	"> looks like a body line\n NOT TRANSLATED (spl, no-equivalent): fake",
	"emoji \u2028 separator and % percent %41",
	"where `my_filter`",
	"`my_macro` | where a == 1",
	"where x == \"``\" or ``",
	"",
}

// closedBlock reports whether text is one SPL block comment: it opens with
// three backticks and the next three backticks are its last characters.
func closedBlock(text string) bool {
	return strings.HasPrefix(text, "```") && len(text) >= 6 && strings.Index(text[3:], "```") == len(text)-6
}

func lineContents(t *testing.T, encoded string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(encoded, "\n") {
		if !strings.HasPrefix(line, "//") {
			t.Fatalf("a line of a line-comment carrier does not start with the comment marker: %q", line)
		}
		out = append(out, strings.TrimPrefix(line, "//"))
	}
	return out
}

func TestCarriedTextRoundTrips(t *testing.T) {
	for _, text := range nasty {
		c := plan.Carried{Lang: plan.SPL, Text: text, Reason: plan.NoEquivalent, What: "transaction"}
		for _, target := range []string{plan.KQL, plan.EQL} {
			encoded := Encode(target, c)
			if strings.ContainsAny(encoded, "\r\f\v\u2028\u2029") {
				t.Errorf("%s carrier for %q contains a character that can end a line comment", target, text)
			}
			items := Lines(lineContents(t, encoded))
			if len(items) != 1 || items[0].Node == nil || !items[0].Node.Carrier {
				t.Errorf("%s carrier for %q decodes to %d items, want one carrier", target, text, len(items))
				continue
			}
			got := items[0].Node
			if got.Text != text || got.Lang != plan.SPL || got.Reason != plan.NoEquivalent || got.What != "transaction" {
				t.Errorf("%s carrier for %q decodes to %q (%s, %s, %s)", target, text, got.Text, got.Lang, got.Reason, got.What)
			}
		}
		c.Lang = plan.KQL
		encoded := Encode(plan.SPL, c)
		if !closedBlock(encoded) {
			t.Errorf("SPL carrier for %q is not one closed block comment: %q", text, encoded)
			continue
		}
		got := Block(encoded[3 : len(encoded)-3]).Node
		if got == nil || !got.Carrier || got.Text != text || got.Lang != plan.KQL {
			t.Errorf("SPL carrier for %q decodes to %+v", text, got)
		}
	}
}

func TestReasonsAndHeads(t *testing.T) {
	cases := []struct {
		c    plan.Carried
		want string
	}{
		{plan.Carried{Lang: plan.SPL, Text: "index=main", Reason: plan.DataSource}, "// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=main"},
		{plan.Carried{Lang: plan.Sigma, Text: "title: x\nlevel: high", Reason: plan.Metadata}, "// RULE METADATA (sigma)\n// > title: x\n// > level: high"},
		{plan.Carried{Lang: plan.KQL, Text: "render timechart", Reason: plan.Display, What: "render"}, "// DISPLAY ONLY (kql, render): it only changes how results are shown.\n// > render timechart"},
		{plan.Carried{Lang: plan.SPL, Text: "`my_macro`", Reason: plan.External, What: "macro:my_macro"}, "// NOT TRANSLATED (spl, external, macro:my_macro): it needs a definition that is not in the query.\n// > `my_macro`"},
		{plan.Carried{Lang: plan.KQL, Text: "Timestamp > ago(1d)", Reason: plan.TimeRange}, "// TIME RANGE (kql): set this time range on the search.\n// > Timestamp > ago(1d)"},
		{plan.Carried{Lang: plan.SPL, Text: "earliest=-24h", Reason: plan.TimeRange}, "// TIME RANGE (spl): set this time range on the search.\n// > earliest=-24h"},
		{plan.Carried{Lang: plan.KQL, Text: " a note", Reason: plan.Comment}, "// a note"},
	}
	for _, c := range cases {
		got := Encode(plan.KQL, c.c)
		if got != c.want {
			t.Errorf("carrier:\n got  %q\n want %q", got, c.want)
		}
		item := Lines(lineContents(t, got))[0].Node
		if item.Reason != c.c.Reason || item.Text != c.c.Text {
			t.Errorf("decoded %q as (%s, %q)", got, item.Reason, item.Text)
		}
	}
	// A time range is not counted in the header of a partial result.
	if got := Header(plan.EQL, []plan.Carried{{Lang: plan.KQL, Text: "Timestamp > ago(1d)", Reason: plan.TimeRange}}); got != "" {
		t.Errorf("a result that only carries a time range has the header %q", got)
	}
	if Encode(plan.LEQL, cases[0].c) != "" || Encode(plan.FQL, cases[0].c) != "" || InText(plan.LEQL) {
		t.Errorf("LEQL and FQL have no in-text carrier")
	}
}

func TestPlainCommentsStayComments(t *testing.T) {
	// A source comment that looks like carrier syntax, placed right after a carrier.
	carrier := Encode(plan.KQL, plan.Carried{Lang: plan.SPL, Text: "transaction host", Reason: plan.NoEquivalent})
	for _, text := range []string{" > not a body line", "> nor this", " NOT TRANSLATED (spl, no-equivalent): pretend", " PARTIAL TRANSLATION: pretend"} {
		comment := Encode(plan.KQL, plan.Carried{Reason: plan.Comment, Text: text})
		items := Lines(lineContents(t, carrier+"\n"+comment))
		if len(items) != 2 || items[0].Node.Text != "transaction host" || items[1].Node == nil || items[1].Node.Reason != plan.Comment {
			t.Errorf("comment %q after a carrier decodes to %+v", text, items)
		}
	}
}

func TestSPLCommentsWithBackticks(t *testing.T) {
	for _, lang := range []string{plan.KQL, plan.SPL} {
		for _, text := range []string{"`my_macro`", "see `my_macro`", "`my_macro` is defined elsewhere", "a ``` b", "``", "ends with two ``", ""} {
			got := Encode(plan.SPL, plan.Carried{Lang: lang, Reason: plan.Comment, Text: text})
			if !closedBlock(got) {
				t.Errorf("SPL comment for %s text %q is not one closed block comment: %q", lang, text, got)
				continue
			}
			again := Encode(plan.SPL, plan.Carried{Lang: plan.SPL, Reason: plan.Comment, Text: Block(got[3 : len(got)-3]).Node.Text})
			if again != got {
				t.Errorf("SPL comment for %q changes when written again: %q then %q", text, got, again)
			}
		}
	}
}

func TestHeader(t *testing.T) {
	carried := []plan.Carried{
		{Reason: plan.DataSource, Text: "index=main"},
		{Reason: plan.NoEquivalent, What: "transaction"},
		{Reason: plan.NotMapped, What: "fn:geo distance"},
	}
	want := "// PARTIAL TRANSLATION: 2 parts are not translated (fn:geo_distance, transaction). Each is kept below in a NOT TRANSLATED comment at its place.\n"
	if got := Header(plan.KQL, carried); got != want {
		t.Errorf("header:\n got  %q\n want %q", got, want)
	}
	if got := Header(plan.KQL, carried[:1]); got != "" {
		t.Errorf("a result with only a data-source carrier is not partial: got header %q", got)
	}
	if got := Header(plan.FQL, carried); got != "" {
		t.Errorf("FQL has no comments: got header %q", got)
	}
	items := Lines([]string{strings.TrimPrefix(strings.TrimSuffix(want, "\n"), "//")})
	if len(items) != 1 || !items[0].Header {
		t.Errorf("the header line must decode as the header, got %+v", items)
	}
	spl := Header(plan.SPL, carried)
	if !Block(strings.TrimSuffix(strings.TrimPrefix(spl, "```"), "```\n")).Header {
		t.Errorf("the SPL header must decode as the header: %q", spl)
	}
}

func TestNoEffectCarrier(t *testing.T) {
	c := plan.Carried{Lang: plan.SPL, Text: "`windows_x_filter`", Reason: plan.NoEffect, What: "macro:windows_x_filter"}
	want := "// NO EFFECT (spl, macro:windows_x_filter): by its usual definition this step changes nothing.\n// > `windows_x_filter`"
	got := Encode(plan.KQL, c)
	if got != want {
		t.Fatalf("carrier:\n got  %q\n want %q", got, want)
	}
	node := Lines(lineContents(t, got))[0].Node
	if node == nil || !node.Carrier || node.Reason != plan.NoEffect || node.Text != c.Text || node.What != c.What {
		t.Errorf("decoded %+v", node)
	}
	if Header(plan.KQL, []plan.Carried{c}) != "" {
		t.Errorf("a step without effect does not make the result partial")
	}
}

// The header names the kinds of the carried parts by how often they occur,
// then by name, so that it does not depend on the order of the parts.
func TestHeaderOrder(t *testing.T) {
	part := func(what string) plan.Carried {
		return plan.Carried{Lang: plan.SPL, Text: what + " x", Reason: plan.NoEquivalent, What: what}
	}
	const want = "// PARTIAL TRANSLATION: 3 parts are not translated (stats, eval). Each is kept below in a NOT TRANSLATED comment at its place.\n"
	for _, carried := range [][]plan.Carried{
		{part("stats"), part("eval"), part("stats")},
		{part("eval"), part("stats"), part("stats")},
	} {
		if got := Header(plan.KQL, carried); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
	const tie = "// PARTIAL TRANSLATION: 2 parts are not translated (eval, rex). Each is kept below in a NOT TRANSLATED comment at its place.\n"
	if got := Header(plan.KQL, []plan.Carried{part("rex"), part("eval")}); got != tie {
		t.Errorf("got  %q\nwant %q", got, tie)
	}
}

// TestBeside: a target without comments gets its carried parts as one text
// beside the query. The ways it could fail: a part is missing or out of
// order; a line of a part is not marked as verbatim; a comment of the source
// is listed as a part; a target that holds its carriers in the text gets
// them twice.
func TestBeside(t *testing.T) {
	carried := []plan.Carried{
		{Lang: plan.KQL, Text: "SecurityEvent", Reason: plan.DataSource},
		{Lang: plan.KQL, Text: " why this hunt exists", Reason: plan.Comment},
		{Lang: plan.KQL, Text: "join kind=inner (T\n| where b == 1) on a", Reason: plan.NoEquivalent, What: "join"},
		{Lang: plan.KQL, Text: "project a, b", Reason: plan.Display, What: "columns"},
	}
	want := "DATA SOURCE (kql): replace the placeholder with your data source.\n" +
		"> SecurityEvent\n" +
		"NOT TRANSLATED (kql, no-equivalent, join): LEQL has no equivalent for this step.\n" +
		"> join kind=inner (T\n" +
		"> | where b == 1) on a\n" +
		"DISPLAY ONLY (kql, columns): it only changes how results are shown.\n" +
		"> project a, b"
	if got := Beside(plan.LEQL, carried); got != want {
		t.Errorf("beside a LEQL query:\n got  %q\n want %q", got, want)
	}
	if got := Beside(plan.FQL, carried[:2]); got != "DATA SOURCE (kql): replace the placeholder with your data source.\n> SecurityEvent" {
		t.Errorf("beside an FQL query: %q", got)
	}
	for _, target := range []string{plan.KQL, plan.SPL, plan.EQL, plan.Sigma} {
		if got := Beside(target, carried); got != "" {
			t.Errorf("%s holds its carried parts in the text, beside it: %q", target, got)
		}
	}
	if got := Beside(plan.LEQL, nil); got != "" {
		t.Errorf("nothing carried: %q", got)
	}
}
