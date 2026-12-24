package translate

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Ways the driver's own duties can fail. Those that show in the translated
// text are pinned by hand-written classes in ../testdata/equivalents.txt
// (named here); the others below.
//
//  1. A result without text is graded exact: nothing is translated and
//     nothing is reported as lost.
//  2. The same note is listed more than once.
//  3. A carried data source is put back over a real source
//     (data-source-carried-and-put-back, data-source-not-put-back-over-a-real-source).
//  4. A carried time range is read again as something it was not, or stays a
//     comment where the target has words for it
//     (time-window-read-back-and-written-natively,
//     time-window-that-names-a-binding-stays-carried).
//  5. A time range that was read again but cannot be written is carried as
//     the comment it was read from
//     (time-window-the-target-cannot-write-stays-carried).
//  6. The note that points at a carried time range is missing, or is there
//     without one (the notes= flags of the time-window classes).
//  7. A text that means something else than its source counts as agreeing
//     with it: a negation that is gone, another operator, a step that is not
//     in the text and not carried either.
//  8. A faithful translation counts as different because of what it carries:
//     a step kept as text, a time range kept beside the query, one condition
//     of a filter kept as text, the data source, a comment.
//  9. A difference the result declares in a note counts as a difference, or
//     a note hides a difference it does not declare.
// 10. A result that cannot be compared (no text, a filter of which only some
//     conditions are written) counts as agreeing or as different.
// 11. What a language cannot say otherwise counts as a difference: the time
//     of the event under the source's name in a language without a field for
//     it, a place for the rows without a sort key where the source names
//     none, a result column the language names itself (declared in a note).
//     Or it hides one: another field under that name, a place the source
//     does name, another name without the note.
// 12. A text with several queries: a further query is read without the
//     bindings before it, so a name it reads is taken for a field and the
//     steps of a table it starts from are gone. Or it gets more than the
//     bindings: a comment or a step of the query before it comes out twice.
//     Or what it carries points into another text than the whole one. Or a
//     name it binds itself is taken from the query before, or the binding
//     before is kept beside its own.
// 14. The shape of the result (R30). A column list or an order at the end of
//     a query, in a target that cannot set either, counts as a lost step
//     although every matching event is still there. Or more than that is
//     taken for shape: a column that is computed, a step before one that
//     changes the rows (an order before a limit, a list before a test), a
//     step the target can write itself. Or the result says nothing about it.
// 13. A result whose text, read back, is another query than its source is
//     graded exact and says nothing about it. Or a result that reads back as
//     its source gets the caution too.

func TestNoTextIsNotExact(t *testing.T) {
	cases := []struct{ source, target, query string }{
		{plan.KQL, plan.Sigma, "Source"},
		{plan.KQL, plan.LEQL, "Source"},
		{plan.KQL, plan.FQL, "Source"},
		{plan.SPL, plan.Sigma, "search index=YOUR_INDEX"},
		// Everything the query says is a time range: nothing is left to write.
		{plan.KQL, plan.Sigma, "Source\n| where Timestamp > ago(1d)"},
		{plan.KQL, plan.LEQL, "Source\n| where Timestamp > ago(1d)"},
	}
	for _, c := range cases {
		out := Translate(c.source, c.target, c.query, nil)
		if out.Text != "" {
			continue // the language has words for "every event"
		}
		lossy := 0
		for _, part := range out.Carried {
			if part.Reason.Lossy() && part.Text == c.query {
				lossy++
			}
		}
		if out.Fidelity != Partial || lossy != 1 || out.SelfCheck != "" {
			t.Errorf("%s -> %s of %q: no text, graded %s with %d lossy part(s) that hold the query (self-check %q); want partial with one",
				c.source, c.target, c.query, out.Fidelity, lossy, out.SelfCheck)
		}
	}
}

func TestReadBackThatDiffersIsDeclared(t *testing.T) {
	// A language that writes the same text for every query and reads it as
	// the test "a is 1".
	const fake = "zz"
	languages[fake] = Language{
		Read: func(text string) *plan.Query {
			all := plan.Span{Start: 0, End: len(text)}
			return &plan.Query{Lang: fake, Text: text, Root: &plan.Pipeline{Span: all, Source: &plan.Source{Kind: plan.SourceNone},
				Stages: []plan.Stage{&plan.Filter{Span: all, Cond: &plan.Cmp{Span: all, Op: plan.Eq, L: plan.F("a"), R: &plan.Lit{Kind: plan.Int, Text: "1"}}}}}}
		},
		Write: func(*plan.Query) plan.Result { return plan.Result{Text: "a is 1"} },
	}
	t.Cleanup(func() { delete(languages, fake) })
	declared := func(out Outcome) bool {
		for _, note := range out.Notes {
			if note.Code == plan.NoteNotConfirmed {
				return true
			}
		}
		return false
	}
	other := Translate(plan.KQL, fake, "Source\n| where a == 2", nil)
	if other.Text == "" || other.Agreement != Differs {
		t.Fatalf("another query: text %q, agreement %q (self-check %q); want a text that differs", other.Text, other.Agreement, other.SelfCheck)
	}
	if !declared(other) || other.Fidelity == Exact {
		t.Errorf("another query: graded %s, declared %v; want the note %s and a grade below exact", other.Fidelity, declared(other), plan.NoteNotConfirmed)
	}
	same := Translate(plan.KQL, fake, "Source\n| where a == 1", nil)
	if same.Agreement != Same || declared(same) {
		t.Errorf("the same query: agreement %q, declared %v; want same and no note", same.Agreement, declared(same))
	}
}

func TestResultShape(t *testing.T) {
	cases := []struct {
		name, target, query string
		shape               string // the step kept as text with the reason display; "" for none
		lossy               bool   // a lossy part is left
	}{
		{"a column list at the end, in a language without one", plan.EQL,
			"Source\n| where a == \"x\"\n| project a, b", "project a, b", false},
		{"an order at the end, in a language without one", plan.Sigma,
			"Source\n| where a == \"x\"\n| sort by b desc", "sort by b desc", false},
		{"a list and an order at the end", plan.EQL,
			"Source\n| where a == \"x\"\n| project a, b\n| sort by b desc", "project a, b", false},
		{"an order before a limit decides which rows come out", plan.Sigma,
			"Source\n| where a == \"x\"\n| sort by b desc\n| take 5", "", true},
		{"a list the target writes itself", plan.SPL,
			"Source\n| where a == \"x\"\n| project a, b", "", false},
		// R38: a column computed from the row's own fields decides no row,
		// and the target returns the fields it is computed from.
		{"a list with a column computed from the row's own fields", plan.EQL,
			"Source\n| where a == \"x\"\n| project a, c = strcat(a, b)", "project a, c = strcat(a, b)", false},
		{"a computed column that no step reads", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend c = strcat(a, b)", "extend c = strcat(a, b)", false},
		{"a computed column before a limit that the target writes", plan.EQL,
			"Source\n| where a == \"x\"\n| extend c = strcat(a, b)\n| take 5", "extend c = strcat(a, b)", false},
		{"a column list before a limit that the target writes", plan.EQL,
			"Source\n| where a == \"x\"\n| project a, b\n| take 5", "project a, b", false},
		{"a random number is not the row's own", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend r = rand()", "", true},
		{"a column computed from the time the query runs", plan.EQL,
			"Source\n| where a == \"x\"\n| extend age = now() - TimeGenerated", "", true},
		{"a column computed from a time before now", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend since = ago(1h)", "", true},
		{"a function the plan does not know is not known to be the row's own", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend g = geo_info_from_ip_address(b)", "", true},
		{"a computed column that an aggregation reads", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend c = strcat(a, b)\n| summarize count() by c", "", true},
		{"a computed column in a language that computes columns but has no words for this one", plan.SPL,
			"Source\n| where a == \"x\"\n| extend c = reverse(b)", "", true},
		{"a computed column before an aggregation that does not name it", plan.Sigma,
			"Source\n| where a == \"x\"\n| extend c = strcat(a, b)\n| summarize count() by a", "", true},
	}
	for _, c := range cases {
		out := Translate(plan.KQL, c.target, c.query, nil)
		shape, lossy := "", false
		for _, part := range out.Carried {
			if part.Reason == plan.Display && shape == "" {
				shape = part.Text
			}
			lossy = lossy || part.Reason.Lossy()
		}
		if out.SelfCheck != "" || out.Text == "" {
			t.Errorf("%s: self-check %q, text %q", c.name, out.SelfCheck, out.Text)
			continue
		}
		if shape != c.shape || lossy != c.lossy {
			t.Errorf("%s: kept as shape %q (want %q), a lossy part %v (want %v)\n%s", c.name, shape, c.shape, lossy, c.lossy, out.Text)
		}
		if said := noted(out.Notes, plan.NoteResultShape); said != (c.shape != "") {
			t.Errorf("%s: note %s is %v, want %v", c.name, plan.NoteResultShape, said, c.shape != "")
		}
		if c.shape != "" && out.Fidelity != Notes {
			t.Errorf("%s: graded %s, want %s", c.name, out.Fidelity, Notes)
		}
	}
}

// A language without computed columns still tests what a computed column
// holds: the test is written on the computation. The ways this could go
// wrong, each with its case: the test is not written; it reads the wrong
// value when a column is set twice or stands for a field of the same name; it
// moves across a step that changes the rows; it is written for a value that
// is not the row's own, for a search of every column, or for a member of a
// computed value (but for the member of the JSON text of a field, which is
// the stored field of that name, with a note); the result does not read back
// as the source.
func TestTestsOfMadeColumns(t *testing.T) {
	cases := []struct {
		name, query string
		native      string // the EQL query without its comments; "" when not asserted
		lossy       bool   // a lossy part is left
	}{
		{"a test of a computed column", "Source\n| extend c = tolower(a)\n| where c == \"x\"", `any where a : "x"`, false},
		{"a column set again after the test", "Source\n| extend c = a\n| where c == \"x\"\n| extend c = b", `any where a == "x"`, false},
		{"a column set twice before the test", "Source\n| extend c = a\n| extend c = b\n| where c == \"x\"", `any where b == "x"`, false},
		{"a column computed from another computed column", "Source\n| extend c = tolower(a)\n| extend d = c\n| where d == \"x\"", `any where a : "x"`, false},
		{"a column that takes the name of the field it is computed from", "Source\n| extend a = tolower(a)\n| where a == \"x\"", `any where a : "x"`, false},
		{"a list of columns between the column and its test", "Source\n| extend c = tolower(a)\n| project c, b\n| where c == \"x\"", `any where a : "x"`, false},
		{"another name for a field, and a test of the name", "Source\n| project-rename n = a\n| where n == \"x\"", `any where a == "x"`, false},
		{"a test before the column and one after it", "Source\n| where b == \"y\"\n| extend c = tolower(a)\n| where c == \"x\"", `any where b == "y" and a : "x"`, false},
		{"a limit between the column and its test", "Source\n| extend c = a\n| take 5\n| where c == \"x\"", "", true},
		{"a test of a random number", "Source\n| extend r = rand()\n| where r < 0.5", "", true},
		{"a test of a value from a function the plan does not know", "Source\n| extend g = geo_info_from_ip_address(a)\n| where g == \"x\"", "", true},
		{"a search of every column after a computed column", "Source\n| extend c = tolower(a)\n| search \"x\"", "", true},
		{"two columns that take each other's value, and a test of the first", "Source\n| extend a = b, b = a\n| where a == \"x\"", `any where b == "x"`, false},
		{"two columns that take each other's value, and a test of the second", "Source\n| extend a = b, b = a\n| where b == \"x\"", `any where a == "x"`, false},
		{"a test of a field that a list of columns left out", "Source\n| project a\n| where b == \"x\"", "", true},
		{"a test of the old name of a renamed field", "Source\n| project-rename n = a\n| where a == \"x\"", "", true},
		{"a test of a computed column that was dropped", "Source\n| extend c = tolower(a)\n| project-away c\n| where c == \"x\"", "", true},
		{"a test of a field that was dropped", "Source\n| project-away b\n| where b == \"x\"", "", true},
		{"a test of a member of a column that holds the JSON of a field (the stored field, ruling R44)", "Source\n| extend c = parse_json(a)\n| where c.k == \"x\"", `any where a.k == "x"`, false},
		{"a test of a member of a computed text", "Source\n| extend c = strcat(a, b)\n| where c.k == \"x\"", "", true},
		{"a test of a member of the JSON of a computed text", "Source\n| extend c = parse_json(strcat(a, b))\n| where c.k == \"x\"", "", true},
		{"a computed truth value, tested as it is", "Source\n| extend f = a == \"x\"\n| where f", `any where a == "x"`, false},
		{"a computed truth value and another test", "Source\n| extend f = a == \"x\"\n| where f and b == \"y\"", `any where a == "x" and b == "y"`, false},
		{"a computed truth value or another test", "Source\n| extend f = a == \"x\"\n| where f or b == \"y\"", `any where a == "x" or b == "y"`, false},
		{"a computed truth value compared with false", "Source\n| extend f = a == \"x\"\n| where f == false", "", true},
		{"a computed order test compared with false", "Source\n| extend f = a < 5\n| where f == false", "", true},
		{"a computed truth value in a list of truth values", "Source\n| extend f = a == \"x\"\n| where f in (false)", "", true},
		{"a computed truth value as the argument of a function", "Source\n| extend f = a == \"x\"\n| where iff(f, 1, 2) == 2", "", true},
		{"the opposite of a computed truth value", "Source\n| extend f = a == \"x\"\n| where not(f)", "", true},
		{"the opposite of whether a field has a value", "Source\n| extend f = isnotempty(a)\n| where not(f)", "", true},
		{"the opposite of a computed text test", "Source\n| extend f = a contains \"x\"\n| where not(f)", "", true},
		{"the opposite of one computed test or another", "Source\n| extend f = a == \"x\" or b == \"y\"\n| where not(f)", "", true},
		{"the opposite of a computed list test", "Source\n| extend f = a in (\"x\", \"y\")\n| where not(f)", "", true},
		{"the opposite of a computed order test", "Source\n| extend f = a < 5\n| where not(f)", "", true},
		{"the opposite of a truth value computed by a function", "Source\n| extend f = tobool(a)\n| where not(f)", "", true},
	}
	for _, c := range cases {
		for _, target := range []string{plan.Sigma, plan.LEQL, plan.FQL} {
			if other := Translate(plan.KQL, target, c.query, nil); other.SelfCheck != "" || other.Agreement == Differs {
				t.Errorf("%s to %s: self-check %q, agreement %q\n%s", c.name, target, other.SelfCheck, other.Agreement, other.Text)
			}
		}
		out := Translate(plan.KQL, plan.EQL, c.query, nil)
		lossy := false
		for _, part := range out.Carried {
			lossy = lossy || part.Reason.Lossy()
		}
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %q", c.name, out.SelfCheck)
			continue
		}
		if lossy != c.lossy {
			t.Errorf("%s: a lossy part %v, want %v\n%s", c.name, lossy, c.lossy, out.Text)
		}
		if c.native == "" {
			continue
		}
		native := ""
		for _, line := range strings.Split(out.Text, "\n") {
			if !strings.HasPrefix(line, "//") {
				native = line
				break
			}
		}
		if native != c.native {
			t.Errorf("%s: written %q, want %q\n%s", c.name, native, c.native, out.Text)
		}
		if out.Agreement != Same || out.Fidelity != Notes || !noted(out.Notes, plan.NoteResultShape) {
			t.Errorf("%s: agreement %q, graded %s, note %s %v; want same, notes, true", c.name, out.Agreement, out.Fidelity, plan.NoteResultShape, noted(out.Notes, plan.NoteResultShape))
		}
	}
	// Ruling R44: the member is written as the stored field, and the result
	// says that this holds only where the JSON was read when the event was
	// stored. Without that note the test would pass for an exact one.
	stored := Translate(plan.KQL, plan.EQL, "Source\n| extend c = parse_json(a)\n| where c.k == \"x\"", nil)
	said := 0
	for _, n := range stored.Notes {
		if n.Code == plan.NoteStoredJSON {
			said++
		}
	}
	if stored.Fidelity != Notes || said != 1 {
		t.Errorf("a member of the JSON of a field: graded %s with %d %s notes, want %s and 1\n%s", stored.Fidelity, said, plan.NoteStoredJSON, Notes, stored.Text)
	}
}

// A test that is put in place and still cannot be written stays where it
// was. The ways this could go wrong: its text stands before the step it
// follows in the source; the step that makes its column is called display
// only while the test beside it, as the reader sees it, reads that column.
func TestATestThatCannotBeWrittenStays(t *testing.T) {
	const made, test = "extend c = reverse(a)", "where reverse(c) == \"x\""
	for _, target := range []string{plan.SPL, plan.EQL, plan.Sigma, plan.LEQL, plan.FQL} {
		out := Translate(plan.KQL, target, "Source\n| "+made+"\n| "+test, nil)
		var kept []string
		for _, part := range out.Carried {
			if part.Reason == plan.Display {
				t.Errorf("%s: %q is called display only\n%s", target, part.Text, out.Text)
			}
			if part.Reason.Lossy() {
				kept = append(kept, part.Text)
			}
		}
		if len(kept) != 2 || kept[0] != made || kept[1] != test {
			t.Errorf("%s: kept as not translated %q, want the step and then its test\n%s", target, kept, out.Text)
		}
		if first, second := strings.Index(out.Text, made), strings.Index(out.Text, test); out.Text != "" && second < first {
			t.Errorf("%s: the test stands before its step\n%s", target, out.Text)
		}
	}
}

// A made column reads as the query that has the computation in its place. The
// ways this could go wrong, each with its pair: a test of the column is
// written otherwise than the same test of the value (its opposite, a missing
// value, letter case), or is written where the same test of the value is not.
func TestMadeColumnsReadAsTheDirectQuery(t *testing.T) {
	pairs := []struct{ name, made, direct string }{
		{"the opposite of a copy of a truth field", "extend f = b\n| where not(f)", "where not(b)"},
		{"a computed truth value, tested as it is", "extend f = a == \"x\"\n| where f", "where a == \"x\""},
		{"a computed order test, tested as it is", "extend f = a < 5\n| where f", "where a < 5"},
		{"the opposite of a test of a copy", "extend c = a\n| where not(c == \"x\")", "where not(a == \"x\")"},
		{"a copy that is not a text", "extend c = a\n| where c != \"x\"", "where a != \"x\""},
		{"a lower-case value that is not a text", "extend c = tolower(a)\n| where c != \"x\"", "where tolower(a) != \"x\""},
		{"a copy that has a value", "extend c = a\n| where isnotempty(c)", "where isnotempty(a)"},
		{"a copy that has none", "extend c = a\n| where isnull(c)", "where isnull(a)"},
		{"a copy that is less than a number", "extend c = a\n| where not(c < 5)", "where not(a < 5)"},
	}
	native := func(text string) string {
		var lines []string
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(line, "//") {
				lines = append(lines, line)
			}
		}
		return strings.Join(lines, "\n")
	}
	lossy := func(out Outcome) bool {
		for _, part := range out.Carried {
			if part.Reason.Lossy() {
				return true
			}
		}
		return false
	}
	for _, c := range pairs {
		made := Translate(plan.KQL, plan.EQL, "Source\n| "+c.made, nil)
		direct := Translate(plan.KQL, plan.EQL, "Source\n| "+c.direct, nil)
		if lossy(direct) {
			t.Errorf("%s: the direct query is not written, so the pair says nothing\n%s", c.name, direct.Text)
			continue
		}
		if lossy(made) || native(made.Text) != native(direct.Text) {
			t.Errorf("%s: written\n%s\nwant, as the direct query\n%s", c.name, made.Text, direct.Text)
		}
	}
}

// A conversion to text around the value of a text test is the reader's to
// keep and the writer's to say: a language that has the conversion writes it,
// and a language without one tests the value, because a text test reads its
// value as text. The ways this could go wrong, each with its case: a reader
// drops the conversion and a language that has one tests a number as text; a
// language without one loses the test; the conversion goes from a comparison
// of the whole value with a text that could be that of a value that is no
// text (a number, a truth value, a time, a list, an object, no value), so
// that the test asks another question of such a value.
func TestTextOfAValue(t *testing.T) {
	plainly := []struct{ name, test string }{
		{"contains", `tostring(a) contains "x"`},
		{"starts with", `tostring(a) startswith "x"`},
		{"contains the text of a number", `tostring(a) contains "46"`},
		{"equal to a text", `tostring(a) == "abc"`},
		{"equal to a text, without letter case", `tolower(tostring(a)) == "abc"`},
		{"the text of the lower-case value", `tostring(tolower(a)) == "abc"`},
		{"one of a list of texts", `tostring(a) in ("x", "y")`},
		{"has a value", `isnotempty(tostring(a))`},
	}
	another := []struct{ name, test string }{
		{"equal to the text of a number", `tostring(a) == "4624"`},
		{"equal to the text of a number, without letter case", `tolower(tostring(a)) == "4624"`},
		{"equal to the text of a truth value", `tostring(a) == "true"`},
		{"equal to the text of a truth value, in capitals", `tostring(a) == "False"`},
		{"equal to the text of a time", `tostring(a) == "2024-01-01T00:00:00.0000000Z"`},
		{"equal to the text of a day", `tostring(a) == "2024-01-01"`},
		{"equal to the text of a time span", `tostring(a) == "1.00:00:00"`},
		{"equal to the text of an empty list", `tostring(a) == "[]"`},
		{"equal to the text of an object", `tostring(a) == "{}"`},
		{"equal to the word for no value", `tostring(a) == "null"`},
		{"one of a list with the text of a number", `tostring(a) in ("1", "y")`},
	}
	lossy := func(out Outcome) bool {
		for _, part := range out.Carried {
			if part.Reason.Lossy() {
				return true
			}
		}
		return false
	}
	query := func(test string) string { return "Source\n| where " + test }
	for _, c := range append(plainly, another...) {
		if got := plan.Dump(Read(plan.KQL, query(c.test))); !strings.Contains(got, "tostring(") {
			t.Errorf("%s: the reader dropped the conversion\n%s", c.name, got)
		}
	}
	for _, target := range []string{plan.Sigma, plan.LEQL, plan.FQL} {
		for _, c := range plainly {
			out := Translate(plan.KQL, target, query(c.test), nil)
			if lossy(out) || out.SelfCheck != "" || out.Agreement == Differs {
				t.Errorf("%s to %s: a lossy part %v, self-check %q, agreement %q; want the test of the value\n%s", c.name, target, lossy(out), out.SelfCheck, out.Agreement, out.Text)
			}
		}
		for _, c := range another {
			if out := Translate(plan.KQL, target, query(c.test), nil); !lossy(out) {
				t.Errorf("%s to %s: written without the conversion\n%s", c.name, target, out.Text)
			}
		}
	}
	// A language that has the conversion says it.
	for target, conversion := range map[string]string{plan.EQL: "string(a)", plan.SPL: "tostring(a)"} {
		for _, test := range []string{`tostring(a) startswith "46"`, `tostring(a) == "abc"`, `tostring(a) == "4624"`} {
			out := Translate(plan.KQL, target, query(test), nil)
			if lossy(out) || !strings.Contains(out.Text, conversion) {
				t.Errorf("%s to %s: a lossy part %v, want %s in\n%s", test, target, lossy(out), conversion, out.Text)
			}
		}
	}
}

// A step after a carried step is carried too. Its reason is its own where the
// language has no words for it either: only a step the language could write,
// were the step before it there, is kept for the step before it.
func TestAStepAfterACarriedStepHasItsOwnReason(t *testing.T) {
	cases := []struct {
		name, query string
		whats       []string // of the lossy parts, in source order
	}{
		{"an aggregation after a column the language cannot make", "Source\n| extend r = rand()\n| summarize count() by a", []string{"extend", "aggregate"}},
		{"a test of that column", "Source\n| extend r = rand()\n| where r < 0.5", []string{"extend", "after-carried-step"}},
	}
	for _, c := range cases {
		out := Translate(plan.KQL, plan.EQL, c.query, nil)
		var whats []string
		for _, part := range out.Carried {
			if part.Reason.Lossy() {
				whats = append(whats, part.What)
			}
		}
		if strings.Join(whats, ",") != strings.Join(c.whats, ",") {
			t.Errorf("%s: lossy parts %v, want %v", c.name, whats, c.whats)
		}
	}
}

// A step of the source is carried once. Splunk's reader states the order that
// a step reads as a stage of its own, in front of an expansion or of a step
// that drops the time, with the place of that step in the text. A language
// that can say neither gets one part with the text of the step, under the
// step's own reason (not "sort": the source has none there), and on the way
// back the step stands once.
func TestAStepIsCarriedOnce(t *testing.T) {
	cases := []struct {
		query, step string
		what        string // in EQL
	}{
		// EQL has head: it could write the step, were the steps before it there.
		{`index=a a=1 | mvexpand m | head 2`, "head 2", "after-carried-step"},
		{`index=a | table x | streamstats sum(x) as x`, "streamstats sum(x) as x", "aggregate"},
		{`index=a a=1 | mvexpand m | accum x`, "accum x", "aggregate"},
	}
	for _, c := range cases {
		for _, target := range []string{plan.EQL, plan.LEQL, plan.FQL, plan.Sigma} {
			out := Translate(plan.SPL, target, c.query, nil)
			var whats []string
			for _, part := range out.Carried {
				if part.Text == c.step {
					whats = append(whats, part.What)
				}
			}
			if len(whats) != 1 {
				t.Errorf("%s to %s: the step is carried %d times %v, want once", c.query, target, len(whats), whats)
			} else if target == plan.EQL && whats[0] != c.what {
				t.Errorf("%s to %s: carried as %q, want %q", c.query, target, whats[0], c.what)
			}
		}
		out := Translate(plan.SPL, plan.EQL, c.query, nil)
		if out.Text == "" {
			continue // nothing of the query is EQL: no text to read back
		}
		// A way back without a text is another matter (the self-check).
		back := Translate(plan.EQL, plan.SPL, out.Text, nil)
		if n := strings.Count(back.Text, c.step); back.Text != "" && n != 1 {
			t.Errorf("%s through EQL and back: the step stands %d times, want once\n%s", c.query, n, back.Text)
		}
	}
}

func TestNotesAreListedOnce(t *testing.T) {
	at := plan.Span{Start: 3, End: 9}
	notes := []plan.Note{
		plan.Notef(at, "missing-values", "Rows without User are kept."),
		plan.Notef(plan.Span{}, "time-range", "Set the time range."),
		plan.Notef(at, "missing-values", "Rows without User are kept."),
		plan.Notef(plan.Span{Start: 20, End: 26}, "missing-values", "Rows without User are kept."),
		plan.Notef(at, "missing-values", "Rows without Host are kept."),
		plan.Notef(plan.Span{}, "time-range", "Set the time range."),
	}
	got := once(notes)
	want := []plan.Note{notes[0], notes[1], notes[3], notes[4]}
	if len(got) != len(want) {
		t.Fatalf("%d notes left, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("note %d is %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCompare(t *testing.T) {
	at := func(start, end int) plan.Span { return plan.Span{Start: start, End: end} }
	eq := func(span plan.Span, field, value string) plan.Expr {
		return &plan.Cmp{Span: span, Op: plan.Eq, L: plan.F(field), R: plan.Str(value)}
	}
	text := func(kind plan.MatchKind, ci bool) plan.Expr {
		return &plan.Match{Kind: kind, X: plan.F("a"), Pattern: plan.Str("adm"), CI: ci}
	}
	keep := func(span plan.Span, cond plan.Expr) plan.Stage { return &plan.Filter{Span: span, Cond: cond} }
	query := func(stages ...plan.Stage) *plan.Query {
		return &plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
	}
	read := func(stages ...plan.Stage) *plan.Query {
		q := query(stages...)
		q.Lang = plan.SPL
		return q
	}
	carrier := func(c plan.Carried) plan.Stage {
		return &plan.Opaque{Lang: c.Lang, Text: c.Text, Reason: c.Reason, What: c.What, Carrier: true}
	}
	note := func(code string) []plan.Note { return []plan.Note{{Code: code}} }

	a := eq(at(6, 14), "a", "x")
	step := plan.Carried{Lang: plan.KQL, Text: "transaction host", Reason: plan.NotMapped, What: "transaction", Span: at(17, 33)}
	opaque := &plan.Opaque{Span: step.Span, Lang: step.Lang, Text: step.Text, Reason: step.Reason, What: step.What}
	limit := &plan.Limit{Span: at(36, 43), N: "5"}
	limitCarried := plan.Carried{Lang: plan.KQL, Text: "take 5", Reason: plan.NoEquivalent, What: "limit", Span: limit.Span}

	recent := &plan.Cmp{Span: at(6, 25), Op: plan.Gt, L: &plan.EventTime{}, R: &plan.Call{Fn: plan.FnAgo, Args: []plan.Expr{&plan.Lit{Kind: plan.Duration, Text: "1d"}}}}
	other := eq(at(30, 38), "a", "x")
	window := plan.Carried{Lang: plan.KQL, Text: "Timestamp > ago(1d)", Reason: plan.TimeRange, Span: recent.Span}

	unread := &plan.OpaqueExpr{Span: at(19, 30), Lang: plan.KQL, Text: "geo(a) == 1", Reason: plan.NotMapped, What: "fn:geo"}
	unreadCarried := plan.Carried{Lang: plan.KQL, Text: unread.Text, Reason: unread.Reason, What: unread.What, Span: unread.Span}

	named := query(keep(at(6, 14), a))
	origin := &plan.Opaque{Span: at(0, 5), Lang: plan.KQL, Text: "Table", Reason: plan.DataSource}
	named.Root.Source = &plan.Source{Span: at(0, 5), Kind: plan.SourceNamed, Names: []string{"Table"}, Origin: origin}
	named.Blocks = []*plan.Opaque{{Span: at(50, 60), Lang: plan.KQL, Text: "a comment", Reason: plan.Comment}}
	placeholder := read(keep(plan.Span{}, a))
	placeholder.Blocks = []*plan.Opaque{{Lang: plan.KQL, Text: "Table", Reason: plan.DataSource, Carrier: true}}

	// SPL tstats: the data source is named inside the step that filters, so
	// the carried source has the place of the whole step.
	inStep := query(keep(at(0, 40), a))
	inStep.Root.Source = &plan.Source{Span: at(0, 40), Kind: plan.SourceNamed, Names: []string{"datamodel=x"},
		Origin: &plan.Opaque{Span: at(0, 40), Lang: plan.KQL, Text: "datamodel=x", Reason: plan.DataSource}}

	// A KQL query that names the time of the event, and its translation into
	// a language that has no field for it and so uses the source's name.
	columns := func(first string) plan.Stage {
		return &plan.Project{Mode: plan.Keep, Cols: []plan.Col{{Name: first}, {Name: "a"}}}
	}
	timed := query(columns(plan.TimeName))
	timed.TimeField = "Timestamp"
	renamed := func(name string) *plan.Query {
		q := read(columns(name))
		q.Lang = plan.LEQL
		return q
	}
	sortBy := func(nulls plan.NullOrder) plan.Stage {
		return &plan.Sort{Keys: []plan.SortKey{{Value: plan.F("a"), Desc: true, Nulls: nulls}}}
	}
	counted := func(name string) plan.Stage {
		return &plan.Aggregate{Keys: []plan.Key{{Name: "a"}}, Aggs: []plan.Agg{{Name: name, Fn: plan.AggCount, Native: "count"}}}
	}
	written := func(format string) plan.Stage {
		return &plan.Extend{Sets: []plan.Assign{{Name: "d", Value: &plan.Call{Fn: plan.FnFormatTime, Args: []plan.Expr{plan.F("a"), plan.Str(format)}}}}}
	}
	whole := &plan.Match{Kind: plan.Regex, X: plan.F("a"), Pattern: plan.Str("a.+b"), Full: true}
	part := &plan.Match{Kind: plan.Regex, X: plan.F("a"), Pattern: plan.Str("^a.+b$")}

	// A query that reads a binding whose steps the reader could read. A
	// language without bindings gets those steps written into the place that
	// reads them, also when the binding stays as text for another kept part
	// that names it.
	bound := func() *plan.Query {
		q := query(keep(at(40, 48), eq(at(40, 48), "a", "x")))
		q.Root.Source = &plan.Source{Span: at(33, 37), Kind: plan.SourceLet, Names: []string{"Base"}}
		q.Lets = []*plan.Let{{Span: at(0, 30), Name: "Base", Table: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone},
			Stages: []plan.Stage{keep(at(15, 29), eq(at(15, 29), "b", "y"))}}}}
		return q
	}
	binding := plan.Carried{Lang: plan.KQL, Text: "let Base = T | where b == 'y'", Reason: plan.NotMapped, What: "let", Span: at(0, 30)}
	// A query that reads a binding nobody could read. Carried, the binding is
	// the data the query starts from, which the result names with its
	// placeholder.
	unreadable := func() *plan.Query {
		q := bound()
		q.Lets = []*plan.Let{{Span: at(0, 30), Name: "Base",
			Opaque: &plan.Opaque{Span: at(0, 30), Lang: plan.KQL, Text: binding.Text, Reason: plan.NotMapped, What: "let"}}}
		return q
	}
	// The same binding with its step in the query that reads it: a language
	// without bindings gets them written into the place that reads them, and
	// the binding stays as text only for another kept part that names it. A
	// step of the query is then written or carried by itself.
	inPlace := func() *plan.Query {
		q := query(keep(at(15, 29), eq(at(15, 29), "b", "y")), keep(at(40, 48), eq(at(40, 48), "a", "x")))
		q.Lets = bound().Lets
		return q
	}
	b := eq(plan.Span{}, "b", "y")
	// A query that starts from the rows of two bindings, for a target that
	// has no words for that: the start is kept as text, and with it the steps
	// of the bindings it names, which stand elsewhere in the text.
	both := func() *plan.Query {
		q := query(keep(at(64, 72), eq(at(64, 72), "a", "x")))
		side := func(name string, start, end int) (*plan.Let, *plan.Pipeline) {
			table := &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{keep(at(start+8, end), eq(at(start+8, end), "b", "y"))}}
			return &plan.Let{Span: at(start, end), Name: name, Table: table}, &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceLet, Names: []string{name}}}
		}
		first, one := side("A", 0, 20)
		second, two := side("B", 22, 42)
		q.Lets = []*plan.Let{first, second}
		q.Root.Source = &plan.Source{Span: at(44, 60), Kind: plan.SourceUnion, Sub: []*plan.Pipeline{one, two}}
		return q
	}
	union := plan.Carried{Lang: plan.KQL, Text: "union A, B", Reason: plan.NoEquivalent, What: "union", Span: at(44, 60)}
	// Text taken from the text of the event, and from the field a language
	// without one for it is written with.
	taken0 := func(from plan.Expr) plan.Stage {
		return &plan.Extend{Sets: []plan.Assign{{Name: "d", Value: &plan.Call{Fn: plan.FnExtract, Args: []plan.Expr{from, plan.Str("ab+c"), &plan.Lit{Kind: plan.Int, Text: "0"}}}}}}
	}
	// The whole row with the greatest value of every group, and the rows by
	// that value with the first of every group: the rows without the value
	// are never the ones, wherever a sort puts them.
	greatest := &plan.Aggregate{Keys: []plan.Key{{Name: "a"}}, Aggs: []plan.Agg{{Name: "b", Fn: plan.AggArgMax, Native: "arg_max", Args: []plan.Expr{plan.F("b"), &plan.Star{}}}}}
	firstOf := func(nulls plan.NullOrder) []plan.Stage {
		return []plan.Stage{&plan.Sort{Keys: []plan.SortKey{{Value: plan.F("b"), Desc: true, Nulls: nulls}}}, &plan.Dedup{Keys: []plan.Expr{plan.F("a")}}}
	}
	// The value of one row of every group: of any row, or of the first.
	taken := func(fn string) plan.Stage {
		return &plan.Aggregate{Keys: []plan.Key{{Name: "a"}}, Aggs: []plan.Agg{{Name: "v", Fn: fn, Native: fn, Args: []plan.Expr{plan.F("b")}}}}
	}

	cases := []struct {
		name    string
		q, back *plan.Query
		carried []plan.Carried
		notes   []plan.Note
		want    string
	}{
		// 7.
		{"the same test", query(keep(at(0, 14), a)), read(keep(plan.Span{}, a)), nil, nil, Same},
		{"a binding nobody could read, kept as text, is the data the query starts from",
			unreadable(), read(keep(plan.Span{}, a), carrier(binding)), []plan.Carried{binding}, nil, Same},
		{"a binding nobody could read that is in no text", unreadable(), read(keep(plan.Span{}, a)), nil, nil, Differs},
		{"a binding kept as text and read by the query, its step written where the query reads it",
			bound(), read(keep(plan.Span{}, b), keep(plan.Span{}, a), carrier(binding)), []plan.Carried{binding}, nil, Same},
		{"a binding kept as text and read by the query, its step gone",
			bound(), read(keep(plan.Span{}, a), carrier(binding)), []plan.Carried{binding}, nil, Differs},
		{"the rows of two queries as the start, kept as text", both(), read(keep(plan.Span{}, a), carrier(union)), []plan.Carried{union}, nil, Same},
		{"the rows of two queries as the start, in no text", both(), read(keep(plan.Span{}, a)), nil, nil, Differs},
		{"a binding in no text, its step written where the query reads it",
			bound(), read(keep(plan.Span{}, b), keep(plan.Span{}, a)), nil, nil, Same},
		{"a binding kept as text, its step written where the query reads it",
			inPlace(), read(keep(plan.Span{}, b), keep(plan.Span{}, a), carrier(binding)), []plan.Carried{binding}, nil, Same},
		{"a binding kept as text, its step in the query gone",
			inPlace(), read(keep(plan.Span{}, a), carrier(binding)), []plan.Carried{binding}, nil, Differs},
		{"the row with the greatest value, as the first of the rows with those without the value last", query(greatest), read(firstOf(plan.NullsLast)...), nil, nil, Same},
		{"the row with the greatest value, as the first of the rows with those without the value anywhere", query(greatest), read(firstOf(plan.NullsDefault)...), nil, nil, Differs},
		{"the text of the event as a declared field", query(taken0(&plan.AnyField{})), read(taken0(plan.F(plan.RawName))), nil, note(plan.NoteEventText), Same},
		{"the text of the event as a field nobody declared", query(taken0(&plan.AnyField{})), read(taken0(plan.F(plan.RawName))), nil, nil, Differs},
		{"the value of any row asked for, that of the first row taken", query(taken(plan.AggAny)), read(taken(plan.AggFirst)), nil, nil, Same},
		{"the value of the first row asked for, that of any row taken", query(taken(plan.AggFirst)), read(taken(plan.AggAny)), nil, nil, Differs},
		{"a negation that is gone", query(keep(at(0, 14), &plan.Not{X: a})), read(keep(plan.Span{}, a)), nil, nil, Differs},
		{"another operator", query(keep(at(0, 14), &plan.Cmp{Op: plan.Lt, L: plan.F("n"), R: &plan.Lit{Kind: plan.Int, Text: "5"}})),
			read(keep(plan.Span{}, &plan.Cmp{Op: plan.Le, L: plan.F("n"), R: &plan.Lit{Kind: plan.Int, Text: "5"}})), nil, nil, Differs},
		{"a step that is in no text", query(keep(at(0, 14), a), limit), read(keep(plan.Span{}, a)), nil, nil, Differs},
		{"a step that is written and carried", query(keep(at(0, 14), a), limit),
			read(keep(plan.Span{}, a), &plan.Limit{N: "5"}, carrier(limitCarried)), []plan.Carried{limitCarried}, nil, Differs},
		// 8.
		{"a step kept as text", query(keep(at(0, 14), a), opaque, limit),
			read(keep(plan.Span{}, a), carrier(step), &plan.Limit{N: "5"}), []plan.Carried{step}, nil, Same},
		{"a step kept as text, the next one gone", query(keep(at(0, 14), a), opaque, limit),
			read(keep(plan.Span{}, a), carrier(step)), []plan.Carried{step}, nil, Differs},
		{"a step the target has no words for", query(keep(at(0, 14), a), limit),
			read(keep(plan.Span{}, a), carrier(limitCarried)), []plan.Carried{limitCarried}, nil, Same},
		{"a time range kept beside", query(keep(at(0, 38), plan.AndOf(recent, other))),
			read(keep(plan.Span{}, a), carrier(window)), []plan.Carried{window}, note(plan.NoteTimeRange), Same},
		{"a time range that is only gone", query(keep(at(0, 38), plan.AndOf(recent, other))),
			read(keep(plan.Span{}, a)), nil, nil, Differs},
		{"one condition kept as text", query(keep(at(0, 30), plan.AndOf(a, unread))),
			read(keep(plan.Span{}, a), carrier(unreadCarried)), []plan.Carried{unreadCarried}, nil, Same},
		{"data source and comment", named, placeholder, []plan.Carried{plan.CarriedOf(origin), plan.CarriedOf(named.Blocks[0])}, nil, Same},
		{"a data source named inside the step that also tests", inStep, placeholder, []plan.Carried{plan.CarriedOf(inStep.Root.Source.Origin)}, nil, Same},
		// 11.
		{"the time of the event under the source's name", timed, renamed("Timestamp"), nil, nil, Same},
		{"another field in the place of the time of the event", timed, renamed("Created"), nil, nil, Differs},
		{"a place for the rows without a sort key, where the source names none", query(sortBy(plan.NullsDefault)), read(sortBy(plan.NullsLast)), nil, nil, Same},
		{"another place than the source names", query(sortBy(plan.NullsFirst)), read(sortBy(plan.NullsLast)), nil, nil, Differs},
		{"a dot that may stand for a line break, declared", query(keep(at(0, 14), whole)), read(keep(plan.Span{}, part)), nil, note(plan.NoteRegexDialect), Same},
		{"a result under the name the language gives it, declared", query(counted("Hits")), read(counted("count")), nil, note(plan.NoteColumnName), Same},
		{"a result under another name, not declared", query(counted("Hits")), read(counted("count")), nil, nil, Differs},
		{"a time written with other letters, declared", query(written("%H:%M %Z")), read(written("%H:%M UTC")), nil, note(plan.NoteTimeFormat), Same},
		{"a time written with other letters, not declared", query(written("%H:%M %Z")), read(written("%H:%M UTC")), nil, nil, Differs},
		{"a dot that may stand for a line break, not declared", query(keep(at(0, 14), whole)), read(keep(plan.Span{}, part)), nil, nil, Differs},
		// 9.
		{"whole term written as any place, declared", query(keep(at(0, 14), text(plan.Term, true))),
			read(keep(plan.Span{}, text(plan.Contains, true))), nil, note(plan.NoteTermMatch), Same},
		{"whole term written as any place, not declared", query(keep(at(0, 14), text(plan.Term, true))),
			read(keep(plan.Span{}, text(plan.Contains, true))), nil, nil, Differs},
		{"the note does not cover letter case", query(keep(at(0, 14), text(plan.Term, true))),
			read(keep(plan.Span{}, text(plan.Contains, false))), nil, note(plan.NoteTermMatch), Differs},
		{"rows without the field, declared", query(keep(at(0, 14), &plan.Not{X: a, Strict: true})),
			read(keep(plan.Span{}, &plan.Not{X: a})), nil, note(plan.NoteMissingValues), Same},
		{"rows without the field, not declared", query(keep(at(0, 14), &plan.Not{X: a, Strict: true})),
			read(keep(plan.Span{}, &plan.Not{X: a})), nil, nil, Differs},
		// 10.
		{"only some conditions are written", query(keep(at(0, 30), plan.AndOf(a, unread))),
			read(keep(plan.Span{}, a), carrier(unreadCarried)), []plan.Carried{unreadCarried}, note(plan.NoteMissingCondition), ""},
	}
	for _, c := range cases {
		before := plan.Dump(c.q)
		got, difference := compare(c.q, c.back, c.carried, c.notes)
		if got != c.want {
			t.Errorf("%s: %q, want %q\n%s", c.name, got, c.want, difference)
		}
		if (got == Differs) != (difference != "") {
			t.Errorf("%s: agreement %q with difference %q", c.name, got, difference)
		}
		if after := plan.Dump(c.q); after != before {
			t.Errorf("%s: the comparison changed the plan it compares", c.name)
		}
	}
}

// 12. A further query means what it means as a text of its own with the
// bindings before it: that text is written here by hand.
func TestFurtherQuerySeesBindings(t *testing.T) {
	bindings := "let Bad = dynamic([\"a.example\", \"b.example\"]);\nlet Recent = T | where n > 1;\n"
	first := "// one\n" + bindings + "Events\n| where Url has_any (Bad)\n| take 3"
	second := "// two\nRecent\n| where Url has_any (Bad)\n| take 5"
	text := first + "\n\n" + second
	for _, target := range []string{plan.SPL, plan.LEQL} {
		alone := Translate(plan.KQL, target, first, nil)
		own := Translate(plan.KQL, target, bindings+second, nil)
		out := Translate(plan.KQL, target, text, nil)
		if want := alone.Text + "\n\n" + own.Text; out.Text != want {
			t.Errorf("%s:\n got\n%s\n want\n%s", target, out.Text, want)
		}
		if out.Agreement != Same || own.Agreement != Same {
			t.Errorf("%s: agreement %q (%s), of the second query alone %q", target, out.Agreement, out.Difference, own.Agreement)
		}
		if len(out.Carried) != len(alone.Carried)+len(own.Carried) {
			t.Errorf("%s: %d parts carried, want %d and %d", target, len(out.Carried), len(alone.Carried), len(own.Carried))
		}
		for _, c := range out.Carried {
			if c.Span.Empty() {
				continue
			}
			if c.Span.End > len(text) || !strings.Contains(text[c.Span.Start:c.Span.End], strings.TrimSpace(c.Text)) {
				t.Errorf("%s: carried %q is not at %d-%d of the whole text", target, c.Text, c.Span.Start, c.Span.End)
			}
		}
	}
}

// 12. A further query that binds a name itself reads its own binding, and the
// one of the query before is no part of it.
func TestFurtherQueryBindsAgain(t *testing.T) {
	first := "let Bad = dynamic([\"a.example\"]);\nEvents\n| where Url has_any (Bad)"
	second := "let Bad = dynamic([\"b.example\"]);\nEvents\n| where Url has_any (Bad)\n| take 5"
	for _, target := range []string{plan.SPL, plan.LEQL} {
		alone := Translate(plan.KQL, target, first, nil)
		own := Translate(plan.KQL, target, second, nil)
		out := Translate(plan.KQL, target, first+"\n\n"+second, nil)
		if want := alone.Text + "\n\n" + own.Text; out.Text != want || out.SelfCheck != "" {
			t.Errorf("%s: self-check %q\n got\n%s\n want\n%s", target, out.SelfCheck, out.Text, want)
		}
		if len(out.Carried) != len(alone.Carried)+len(own.Carried) {
			t.Errorf("%s: %d parts carried, want %d and %d", target, len(out.Carried), len(alone.Carried), len(own.Carried))
		}
	}
}

func TestAgreementOfARealTranslation(t *testing.T) {
	out := Translate(plan.KQL, plan.SPL, "Source\n| where a == 1\n| take 5", nil)
	if out.Agreement != Same {
		t.Errorf("agreement %q (%s), want %q for\n%s", out.Agreement, out.Difference, Same, out.Text)
	}
	if out := Translate(plan.KQL, plan.Sigma, "Source", nil); out.Text == "" && out.Agreement != "" {
		t.Errorf("no text, but agreement %q", out.Agreement)
	}
}

// TestAgree: Agree compares a translation made elsewhere with its source.
// The ways it could fail: it calls two different queries the same; it calls
// two forms of one query different; it compares a text of which a part was
// not read; it ignores an assumption the translation declares; it takes an
// assumption about what the result adds for leave to drop the same thing
// from the source.
func TestAgree(t *testing.T) {
	cases := []struct {
		name                        string
		source, query, target, text string
		declared                    []string
		want                        string
	}{
		{name: "one test in two languages", source: plan.SPL, query: `search EventCode=4624`, target: plan.KQL, text: `T | where EventCode == 4624`, want: Same},
		{name: "another value", source: plan.SPL, query: `search EventCode=4624`, target: plan.KQL, text: `T | where EventCode == 4625`, want: Differs},
		{name: "a step is missing", source: plan.KQL, query: `T | where a == 1 | summarize n = count() by b`, target: plan.SPL, text: `search a=1`, want: Differs},
		{name: "a condition is missing", source: plan.KQL, query: `T | where a == 1 and b == 2`, target: plan.EQL, text: `any where a == 1`, want: Differs},
		{name: "the order of an and", source: plan.KQL, query: `T | where a == 1 and b == 2`, target: plan.EQL, text: `any where b == 2 and a == 1`, want: Same},
		{name: "a source that is not read whole", source: plan.KQL, query: `T | evaluate bag_unpack(d) | where a == 1`, target: plan.EQL, text: `any where a == 1`, want: ""},
		{name: "a text that is not read whole", source: plan.KQL, query: `T | where a == 1`, target: plan.SPL, text: `search a=1 | nosuchcommand x`, want: ""},
		{name: "letter case, not declared", source: plan.KQL, query: `T | where a == "x"`, target: plan.SPL, text: `search a="x"`, want: Differs},
		{name: "letter case, declared", source: plan.KQL, query: `T | where a == "x"`, target: plan.SPL, text: `search a="x"`, declared: []string{plan.NoteCaseSensitivity}, want: Same},
		{name: "a count the result adds, declared", source: plan.KQL, query: `T | summarize by x`, target: plan.KQL, text: `T | summarize count() by x`, declared: []string{plan.NoteGroupCount}, want: Same},
		{name: "a count the result adds, not declared", source: plan.KQL, query: `T | summarize by x`, target: plan.KQL, text: `T | summarize count() by x`, want: Differs},
		{name: "a count the source asked for and the result lacks", source: plan.KQL, query: `T | summarize n = count() by x`, target: plan.KQL, text: `T | summarize by x`, declared: []string{plan.NoteGroupCount}, want: Differs},
		{name: "any five rows, or the five earliest", source: plan.KQL, query: `T | where a == 1 | take 5`, target: plan.EQL, text: "any where a == 1\n| head 5", want: Same},
		{name: "a result may list its rows in an order of its own where the source states none", source: plan.SPL, query: `search a=1`, target: plan.KQL, text: "T\n| where a == 1\n| sort by b asc", want: Same},
		{name: "a result may not list its rows in another order than the source states", source: plan.KQL, query: "T | where a == 1 | sort by b asc", target: plan.KQL, text: "T\n| where a == 1\n| sort by b desc", want: Differs},
		{name: "a result that sorts before it limits keeps other rows than a source that only limits", source: plan.SPL, query: `search a=1 | head 5`, target: plan.KQL, text: "T\n| where a == 1\n| sort by b asc\n| take 5", want: Differs},
		// A count beside every row keeps the rows in the order of x: the
		// result lists them by y.
		{name: "an order holds through a value every row gets, and a second sort replaces it", source: plan.SPL, query: `index=a | sort 0 x | eventstats count by k`, target: plan.SPL, text: `index=a | sort 0 x | eventstats count by k | sort 0 y`, want: Differs},
		{name: "an order holds through a running count, and a second sort replaces it", source: plan.SPL, query: `index=a | sort 0 x | streamstats count as n`, target: plan.SPL, text: `index=a | sort 0 x | streamstats count as n | sort 0 y`, want: Differs},
		// Splunk on append: the rows of the subsearch come after the rows
		// of the search, here in the order of x. The result lists every
		// row by y.
		{name: "the order of appended rows is not replaced by a sort of all rows", source: plan.SPL, query: `index=a | append [search index=b | sort 0 x]`, target: plan.SPL, text: `index=a | append [search index=b | sort 0 x] | sort 0 y`, want: Differs},
		// With no event in a and six in b, the source keeps the first five
		// that the subsearch returns and the result the five with the
		// smallest x.
		{name: "five rows after appended rows, and after appended rows that are sorted", source: plan.SPL, query: `index=a | append [search index=b] | head 5`, target: plan.SPL, text: `index=a | append [search index=b | sort 0 x] | head 5`, want: Differs},
		// Splunk on join: "only the first row from the subsearch that
		// matches" is joined. Two rows of b with one k: the subsearch as it
		// is returns one of them first, sorted by x descending it returns
		// the one with the greater x first.
		{name: "the first match of a subsearch, and of a subsearch that is sorted", source: plan.SPL, query: `index=a | join k [search index=b]`, target: plan.SPL, text: `index=a | join k [search index=b | sort 0 - x]`, want: Differs},
		// Groups (a, 2) and (b, 2): the source keeps the one stats returns
		// first, the result the one with the greater k.
		{name: "one row per count as stats returns them, and after a sort", source: plan.SPL, query: `index=a | stats count by k | dedup count`, target: plan.SPL, text: `index=a | stats count by k | sort 0 - k | dedup count`, want: Differs},
		{name: "one row per count and five of them, and the same after a sort", source: plan.SPL, query: `index=a | stats count by k | dedup count | head 5`, target: plan.SPL, text: `index=a | stats count by k | sort 0 - k | dedup count | head 5`, want: Differs},
		{name: "groups numbered as stats returns them, and after a sort", source: plan.SPL, query: `index=a | stats count by k | streamstats count as n`, target: plan.SPL, text: `index=a | stats count by k | sort 0 count | streamstats count as n`, want: Differs},
		{name: "one row per key of appended rows, and after a sort", source: plan.SPL, query: `index=a | append [search index=b] | dedup k`, target: plan.SPL, text: `index=a | append [search index=b] | sort 0 x | dedup k`, want: Differs},
		// Nothing reads the order of the groups but the list of them.
		{name: "groups in no stated order, and listed by their count", source: plan.SPL, query: `index=a | stats count by k`, target: plan.SPL, text: `index=a | stats count by k | sort 0 - count`, want: Same},
		// Kusto: the output of summarize is in no order, whatever order
		// arg_max looked for its row in. Listing the groups by x is one
		// order of them.
		{name: "the latest row of every key, and those rows listed by a field", source: plan.KQL, query: `T | summarize arg_max(t, *) by k`, target: plan.KQL, text: `T | summarize arg_max(t, *) by k | sort by x`, want: Same},
		// row_cumsum adds up in the order of x and keeps the rows in it.
		{name: "a running sum in a stated order, and a second sort", source: plan.KQL, query: `T | sort by x | extend r = row_cumsum(y)`, target: plan.KQL, text: `T | sort by x | extend r = row_cumsum(y) | sort by z`, want: Differs},
		// Kusto on take_any: "Arbitrarily chooses one record for each
		// group"; on take: no guarantee which records are returned. A text
		// that says which is one of the answers.
		{name: "any row of every key and any five of them, and the same after a sort", source: plan.KQL, query: `T | summarize take_any(*) by k | take 5`, target: plan.KQL, text: `T | sort by x | summarize take_any(*) by k | take 5`, want: Same},
		// Kusto: "The output row set of the following operators is marked as
		// nonserialized. … summarize" (serialize operator). The row with the
		// greatest t of every k is the row Splunk's dedup keeps after sort
		// 0 - t, but Splunk lists those rows by t and Kusto in no order.
		{name: "the first row per key of a sort, and the rows of a summarize in no order", source: plan.SPL, query: `index=a | sort 0 - t | dedup k`, target: plan.KQL, text: `T | sort by t desc | where isnotempty(k) | summarize arg_max(t, *) by k`, want: Differs},
		{name: "the first row per key of a sort, and the rows of a summarize sorted again", source: plan.SPL, query: `index=a | sort 0 - t | dedup k`, target: plan.KQL, text: `T | sort by t desc | where isnotempty(k) | summarize arg_max(t, *) by k | sort by t desc`, want: Same},
		// A sort by another column lists them by that column: not the order
		// the source lists them in.
		{name: "the first row per key of a sort, and the rows of a summarize sorted by another column", source: plan.SPL, query: `index=a | sort 0 - t | dedup k`, target: plan.KQL, text: `T | sort by t desc | where isnotempty(k) | summarize arg_max(t, *) by k | sort by x asc`, want: Differs},
		// take: "There is no guarantee which records are returned, unless
		// the source data is sorted."
		{name: "the first two of the first rows per key, and any two rows of a summarize", source: plan.SPL, query: `index=a | sort 0 - t | dedup k | head 2`, target: plan.KQL, text: `T | sort by t desc | where isnotempty(k) | summarize arg_max(t, *) by k | take 2`, want: Differs},
		{name: "the first two of the first rows per key, and the top two rows of a summarize", source: plan.SPL, query: `index=a | sort 0 - t | dedup k | head 2`, target: plan.KQL, text: `T | sort by t desc | where isnotempty(k) | summarize arg_max(t, *) by k | top 2 by t desc`, want: Same},
		// A count reads no order.
		{name: "the first rows per key counted, and the rows of a summarize counted", source: plan.SPL, query: `index=a | sort 0 - t | dedup k | stats count by y`, target: plan.KQL, text: `T | where isnotempty(k) | summarize arg_max(t, *) by k | where isnotempty(y) | summarize count = count() by y`, want: Same},
		// The other way round the result keeps an order where its source
		// has none: the two rows with the greatest t are two of the rows.
		{name: "any two rows of a summarize, and the first two of the first rows per key", source: plan.KQL, query: `T | summarize arg_max(t, *) by k | take 2`, target: plan.SPL, text: `search index=a | fillnull value="" k | sort 0 -t | dedup k | head 2`, want: Same},
		// A limit before a list of columns or behind it keeps the same rows.
		// The rows of a summarize come in no order (Kusto: "marked as
		// nonserialized"), so each takes any five.
		{name: "five rows of a summarize with three columns, and three columns of five rows", source: plan.KQL, query: `T | summarize arg_max(t, *) by k | project k, t, a | take 5`, target: plan.KQL, text: `T | summarize arg_max(t, *) by k | take 5 | project k, t, a`, want: Same},
		{name: "five rows of a summarize with a value assigned, and a value assigned to five rows", source: plan.KQL, query: `T | summarize arg_max(t, *) by k | extend z = 1 | take 5`, target: plan.KQL, text: `T | summarize arg_max(t, *) by k | take 5 | extend z = 1`, want: Same},
		// Kusto on arg_max: "Finds a row in the table that maximizes the
		// specified expression." On take: "There is no guarantee which
		// records are returned, unless the source data is sorted."
		{name: "the row with the greatest value is not any row", source: plan.KQL, query: `T | summarize arg_max(t, *) | take 1`, target: plan.KQL, text: `T | take 1`, want: Differs},
		{name: "the row with the greatest value is not the row with the smallest", source: plan.KQL, query: `T | summarize arg_max(t, *) | take 5`, target: plan.KQL, text: `T | summarize arg_min(t, *) | take 5`, want: Differs},
		// A query is the same query as itself: the order in which arg_max
		// finds its row is one that the source states.
		{name: "the row with the greatest value and one row of it, twice", source: plan.KQL, query: `T | summarize arg_max(t, *) | take 1`, target: plan.KQL, text: `T | summarize arg_max(t, *) | take 1`, want: Same},
		{name: "the row with the smallest value and three rows of it, twice", source: plan.KQL, query: `T | summarize arg_min(t, a) | take 3`, target: plan.KQL, text: `T | summarize arg_min(t, a) | take 3`, want: Same},
		{name: "the row with the greatest value, tested and limited, twice", source: plan.KQL, query: `T | summarize arg_max(t, *) | where a == 1 | take 1`, target: plan.KQL, text: `T | summarize arg_max(t, *) | where a == 1 | take 1`, want: Same},
		{name: "the row with the greatest value of any five rows, twice", source: plan.KQL, query: `T | take 5 | summarize arg_max(t, *)`, target: plan.KQL, text: `T | take 5 | summarize arg_max(t, *)`, want: Same},
		{name: "the row with the greatest value in a union, twice", source: plan.KQL, query: `T | union (U | summarize arg_max(t, *)) | take 3`, target: plan.KQL, text: `T | union (U | summarize arg_max(t, *)) | take 3`, want: Same},
		{name: "the row with the greatest value in a list of values, twice", source: plan.KQL, query: `T | where a in ((U | summarize arg_max(t, a) | project a)) | take 1`, target: plan.KQL, text: `T | where a in ((U | summarize arg_max(t, a) | project a)) | take 1`, want: Same},
		{name: "the row with the greatest value under a name, twice", source: plan.KQL, query: `let m = U | summarize arg_max(t, *); T | join kind=inner (m) on k | take 10`, target: plan.KQL, text: `let m = U | summarize arg_max(t, *); T | join kind=inner (m) on k | take 10`, want: Same},
		// The latest row of every key is found in an order that ends with
		// the groups: one of those rows is any of them.
		{name: "any one of the latest rows per key, or the one of them with the greatest value", source: plan.KQL, query: `T | summarize arg_max(t, *) by k | take 1`, target: plan.KQL, text: `T | summarize arg_max(t, *) by k | summarize arg_max(x, *)`, want: Same},
		{name: "the one of the latest rows per key with the greatest value is not any one of them", source: plan.KQL, query: `T | summarize arg_max(t, *) by k | summarize arg_max(x, *)`, target: plan.KQL, text: `T | summarize arg_max(t, *) by k | take 1`, want: Differs},
		// Splunk on sort: a minus sign before a field sorts in descending
		// order, and head keeps the first results: the first row of such a
		// sort is the row with the greatest value.
		{name: "the row with the greatest value, as the first row of a sort", source: plan.KQL, query: `T | summarize arg_max(t, *) | take 5`, target: plan.SPL, text: `search index=a | sort 0 -t | head 1 | head 5`, want: Same},
		{name: "the row with the greatest value of any five rows, as the first row of a sort of the first five", source: plan.KQL, query: `T | take 5 | summarize arg_max(t, *)`, target: plan.SPL, text: `search index=a | head 5 | sort 0 -t | head 1`, want: Same},
		// Splunk on join: "By default, only the first row of the subsearch
		// that matches a row of the main search is returned." A subsearch
		// with one row for every k has one row to return for a k, with a
		// list of its fields behind the dedup as without.
		{name: "the first match of a side with one row per key and a list of fields, and every match of such a side", source: plan.SPL, query: `index=a | join k [search index=b | sort 0 - t | dedup k | fields k t x]`, target: plan.KQL, text: `T | join kind=inner (U | where isnotempty(k) | summarize arg_max(t, x) by k | project k, t, x) on k`, want: Same},
		// Kusto on join: "All columns from both tables, including the
		// matching keys"; the key of the other side is listed with a 1
		// behind its name (the leftouter page: Key, Value1, Key1, Value2).
		{name: "the key of the other side that a Kusto join lists by itself, stated in the result", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v) on k`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k]`, want: Same},
		{name: "a copy of the key under another name is another column", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v) on k`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k2=k]`, want: Differs},
		// The column is one that the Kusto query lists by itself: a query
		// of another language may state it. A Kusto query that states the
		// copy itself has a step more, and a column more.
		{name: "a copy of the key that one of two Kusto queries states itself", source: plan.KQL, query: `T | join kind=inner (U | extend k1 = k) on k`, target: plan.KQL, text: `T | join kind=inner (U) on k`, want: Differs},
		{name: "a copy of the key that the other of two Kusto queries states itself", source: plan.KQL, query: `T | join kind=inner (U) on k`, target: plan.KQL, text: `T | join kind=inner (U | extend k1 = k) on k`, want: Differs},
		{name: "a copy of the key that the Kusto source states itself, stated in the result", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v | extend k1 = k) on k`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k]`, want: Same},
		{name: "a copy of the key that the Kusto source states itself, missing in the result", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v | extend k1 = k) on k`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v]`, want: Differs},
		{name: "a copy of the key stated in the source, listed by the Kusto result by itself", source: plan.SPL, query: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k]`, target: plan.KQL, text: `T | project k, a | join kind=inner (U | project k, v) on k`, want: Same},
		{name: "a copy of the key stated in the source and in the Kusto result", source: plan.SPL, query: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k]`, target: plan.KQL, text: `T | project k, a | join kind=inner (U | project k, v | extend k1 = k) on k`, want: Same},
		// Splunk on join, overwrite: fields that "have the same name,
		// indicates whether fields from the subsearch results overwrite the
		// fields from the main search results", "Default: true". The copy
		// replaces the value the search gave k1; the Kusto query keeps it.
		{name: "a copy of the key over a column made before the join is another value under that name", source: plan.SPL, query: `index=a | eval k1="x" | join type=inner max=0 k [search index=b | eval k1=k]`, target: plan.KQL, text: `T | extend k1 = "x" | join kind=inner (U) on k`, want: Differs},
		// Kusto on the join flavours: rightouter "Returns all the records
		// from the right side and only matching records from the left
		// side", fullouter all records of both sides, rightanti the records
		// of the right side that match none of the left. The group of the
		// rows without a key is such a record.
		{name: "the group without a key in a right outer join, and no such group", source: plan.KQL, query: `T | join kind=rightouter (U | summarize arg_max(t, *) by k) on k`, target: plan.KQL, text: `T | join kind=rightouter (U | where isnotempty(k) | summarize arg_max(t, *) by k) on k`, want: Differs},
		{name: "the group without a key in a full outer join, and no such group", source: plan.KQL, query: `T | join kind=fullouter (U | summarize arg_max(t, *) by k) on k`, target: plan.KQL, text: `T | join kind=fullouter (U | where isnotempty(k) | summarize arg_max(t, *) by k) on k`, want: Differs},
		{name: "the group without a key in a right anti join, and no such group", source: plan.KQL, query: `T | join kind=rightanti (U | summarize arg_max(t, *) by k) on k`, target: plan.KQL, text: `T | join kind=rightanti (U | where isnotempty(k) | summarize arg_max(t, *) by k) on k`, want: Differs},
		{name: "five events in search order are not any five", source: plan.SPL, query: `search a=1 | head 5`, target: plan.EQL, text: "any where a == 1\n| head 5", want: Differs},
		{name: "five entries in the log's order are not any five", source: plan.LEQL, query: `where(a = 1) limit(5)`, target: plan.EQL, text: "any where a == 1\n| head 5", want: Differs},
		{name: "any five rows are not any four", source: plan.KQL, query: `T | where a == 1 | take 5`, target: plan.EQL, text: "any where a == 1\n| head 4", want: Differs},
		// Kusto on take: "There is no guarantee which records are returned,
		// unless the source data is sorted." The five latest are five such.
		{name: "the five latest are five rows of a source that asks for any five", source: plan.KQL, query: `T | where a == 1 | take 5`, target: plan.EQL, text: "any where a == 1\n| tail 5", want: Same},
		{name: "the five latest are not the five rows of a source that asks for the five earliest", source: plan.EQL, query: "any where a == 1\n| head 5", target: plan.EQL, text: "any where a == 1\n| tail 5", want: Differs},
		{name: "the five first by a field are not the five earliest", source: plan.KQL, query: `T | where a == 1 | top 5 by x asc`, target: plan.EQL, text: "any where a == 1\n| head 5", want: Differs},
		{name: "the five latest, listed oldest first, declared", source: plan.KQL, query: `T | where a == 1 | top 5 by TimeGenerated desc`, target: plan.EQL, text: "any where a == 1\n| tail 5", declared: []string{plan.NoteListOrder}, want: Same},
		{name: "the five latest, listed oldest first, declared as where rows without a key go", source: plan.KQL, query: `T | where a == 1 | top 5 by TimeGenerated desc`, target: plan.EQL, text: "any where a == 1\n| tail 5", declared: []string{plan.NoteRowOrder}, want: Differs},
		{name: "the five latest, listed oldest first, not declared", source: plan.KQL, query: `T | where a == 1 | top 5 by TimeGenerated desc`, target: plan.EQL, text: "any where a == 1\n| tail 5", want: Differs},
		{name: "the five latest are not the five earliest, whatever is declared", source: plan.KQL, query: `T | where a == 1 | top 5 by TimeGenerated desc`, target: plan.EQL, text: "any where a == 1\n| head 5", declared: []string{plan.NoteListOrder}, want: Differs},
		// The row with the greatest value is the first row of that order,
		// not of an order that the result states behind it.
		{name: "the row with the greatest value, and the first row of another sort behind that sort", source: plan.KQL, query: `T | summarize arg_max(t, *)`, target: plan.KQL, text: `T | sort by t desc | top 1 by u desc`, want: Differs},
		{name: "the row with the greatest value, and the first row of a second sort", source: plan.KQL, query: `T | summarize arg_max(t, *)`, target: plan.SPL, text: `search index=a | sort 0 -t | sort 0 -u | head 1`, want: Differs},
		{name: "the row with the greatest value in a join, and the first row of another sort there", source: plan.KQL, query: `U | join kind=inner (T | summarize arg_max(t, *)) on k`, target: plan.KQL, text: `U | join kind=inner (T | sort by t desc | top 1 by u) on k`, want: Differs},
		{name: "the row with the greatest value per key, and the first row per key of a second sort", source: plan.KQL, query: `T | summarize arg_max(t, *) by k`, target: plan.SPL, text: `search index=a | fillnull value="" k | sort 0 -t | sort 0 -u | dedup k`, want: Differs},
		{name: "the row with the greatest value per key, and the first row per key of that sort", source: plan.KQL, query: `T | summarize arg_max(t, *) by k`, target: plan.SPL, text: `search index=a | fillnull value="" k | sort 0 -t | dedup k`, want: Same},
		{name: "the row with the greatest value, and the first row of that sort", source: plan.KQL, query: `T | summarize arg_max(t, *)`, target: plan.SPL, text: `search index=a | sort 0 -t | head 1`, want: Same},
		// Two joins that share no rows: each lists its key again, as each
		// join of Kusto does.
		{name: "a copy of the key in each of two branches", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v) on k | union (V | project k, a | join kind=inner (U | project k, v) on k)`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k] | append [search index=c | table k a | join max=0 k [search index=b | table k v | eval k1=k]]`, want: Same},
		{name: "a copy of the key that a later step replaces", source: plan.KQL, query: `T | project k, a | join kind=inner (U | project k, v) on k | extend k1 = a`, target: plan.SPL, text: `search index=a | table k a | join max=0 k [search index=b | table k v | eval k1=k] | eval k1=a`, want: Same},
	}
	for _, c := range cases {
		got, difference := Agree(c.source, c.query, c.target, c.text, c.declared...)
		if got != c.want {
			t.Errorf("%s: got %q, want %q\n%s", c.name, got, c.want, difference)
		}
	}
}

// A binding that the target keeps as text is not its steps where they are
// written at a use of it (plan.InlineLets): what the reader assumed about one
// of them is said of the result. Where no use of the binding is written, its
// steps are text alone. The reader's note is the one of take_any(), which
// "Arbitrarily chooses one record for each group in a summarize operator".
// ipv4_is_in_any_range is read with a list of ranges, not with a binding: the
// step that calls it is kept as text, and the binding with it.
func TestNoteOfStepInBinding(t *testing.T) {
	const binding = "let L = U | summarize take_any(*) by k;\n"
	cases := []struct {
		name, query string
		shown       bool
	}{
		{"the binding is also the other side of a join", binding + "T | join kind=inner (L) on k | where ipv4_is_in_any_range(ip, L)", true},
		{"the binding is read by the kept step alone", binding + "T | where ipv4_is_in_any_range(ip, L)", false},
	}
	at := strings.Index(binding, "summarize")
	for _, c := range cases {
		var stated []plan.Note
		for _, n := range Read(plan.KQL, c.query).Notes {
			if n.Span.Start == at && !n.Span.Empty() {
				stated = append(stated, n)
			}
		}
		if len(stated) == 0 {
			t.Errorf("%s: the reader states no note on the summarize of the binding", c.name)
			continue
		}
		out := Translate(plan.KQL, plan.SPL, c.query, nil)
		kept, shown := false, false
		for _, part := range out.Carried {
			kept = kept || part.Span.Start == 0 && part.Reason.Lossy()
		}
		for _, n := range out.Notes {
			shown = shown || slices.Contains(stated, n)
		}
		if !kept || shown != c.shown {
			t.Errorf("%s: binding kept as text = %v, note shown = %v; want kept and shown = %v\n%s", c.name, kept, shown, c.shown, out.Text)
		}
	}
}

// A reader states what it assumed about a step. Where the target carries
// the step for a lossy reason, the step is not part of the result and the
// assumption says nothing about it: the note is not shown. The three notes
// of a Splunk limit (head: "the first N number of specified results in
// search order"): no order is stated before it (stats states none of its
// results), the rows come from an append, or a step changed the column the
// rows are ordered by. Sigma has no step that limits the rows.
func TestNoteOfCarriedStep(t *testing.T) {
	cases := []struct {
		query, step string
		written     string // a target that writes the step
	}{
		{`index=a | stats count by k | head 2`, "head 2", plan.KQL},
		{`index=a | append [search index=b] | head 2`, "head 2", plan.KQL},
		{`index=a | eval _time=0 | where x=1 | tail 3`, "tail 3", plan.EQL},
	}
	for _, c := range cases {
		at := strings.Index(c.query, c.step)
		var stated []plan.Note
		for _, n := range Read(plan.SPL, c.query).Notes {
			if n.Span.Start == at && !n.Span.Empty() {
				stated = append(stated, n)
			}
		}
		if len(stated) == 0 {
			t.Errorf("%s: the reader states no note on %q", c.query, c.step)
			continue
		}
		about := func(target string) (shown, carried bool) {
			out := Translate(plan.SPL, target, c.query, nil)
			for _, part := range out.Carried {
				carried = carried || part.Span.Start == at
			}
			for _, n := range out.Notes {
				shown = shown || slices.Contains(stated, n)
			}
			return shown, carried
		}
		if shown, carried := about(c.written); carried || !shown {
			t.Errorf("%s -> %s: step carried = %v, note shown = %v; want written and shown", c.query, c.written, carried, shown)
		}
		if shown, carried := about(plan.Sigma); !carried || shown {
			t.Errorf("%s -> sigma: step carried = %v, note shown = %v; want carried and no note", c.query, carried, shown)
		}
	}
}

// A query asks what it asks: every real query, compared with its own text,
// is the same query. A difference here is a fault of the comparison, a rule
// that reads the one side another way than the other; three real Kusto
// queries with bindings once differed from themselves.
func TestRealQueriesAgreeWithThemselves(t *testing.T) {
	const shown = 3
	for _, lang := range []string{plan.Sigma, plan.KQL, plan.SPL, plan.EQL, plan.FQL, plan.LEQL} {
		t.Run(lang, func(t *testing.T) {
			queries := langtest.Queries(t, lang)
			differ := 0
			for _, query := range queries {
				agreement, difference := Agree(lang, query, lang, query)
				if agreement != Differs {
					continue
				}
				if differ++; differ <= shown {
					t.Errorf("differs from itself (%s):\n%s", difference, query)
				}
			}
			if differ > shown {
				t.Errorf("%d of %d queries differ from themselves", differ, len(queries))
			}
		})
	}
}
