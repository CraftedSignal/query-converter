package sigma

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The readings are those of PyYAML 6.0.4 (yaml/resolver.py, YAML 1.1), which
// pySigma loads rules with. noted: the value depends on the YAML version or on
// reading a zero in front as octal, and the result says so.
func TestPlainScalars(t *testing.T) {
	cases := []struct {
		written, test string
		noted         bool
	}{
		{"777", "(eq $a 777)", false},
		{"0777", "(eq $a 511)", true},
		{"007", "(eq $a 7)", true},
		{"-012", "(eq $a -10)", true},
		{"00", "(eq $a 0)", true},
		{"0104043694", `(eq~ $a "0104043694")`, true},
		{"00000429", `(eq~ $a "00000429")`, true},
		{"08", `(eq~ $a "08")`, true},
		{"0o17", `(eq~ $a "0o17")`, true},
		{"0X1F", `(eq~ $a "0X1F")`, true},
		{"0x1F", "(eq $a 31)", false},
		{"0b101", "(eq $a 5)", true},
		{"1_000", "(eq $a 1000)", true},
		{"+12", "(eq $a 12)", false},
		{"1e3", `(eq~ $a "1e3")`, true},
		{"1.0e3", `(eq~ $a "1.0e3")`, true},
		{"1.0e+3", "(eq $a 1.0e+3)", false},
		{".5", "(eq $a 0.5)", false},
		{"+.5", `(eq~ $a "+.5")`, true},
		{"0.0", "(eq $a 0.0)", false},
		{"08.5", "(eq $a 08.5)", false},
		{"12:30:00", "(eq $a 45000)", true},
		{"09:30", `(eq~ $a "09:30")`, false},
		{"'0777'", `(eq~ $a "0777")`, false},
		{`"08"`, `(eq~ $a "08")`, false},
		{"!!str 0777", `(eq~ $a "0777")`, false},
	}
	for _, c := range cases {
		q := Read("detection:\n    s:\n        a: " + c.written + "\n    condition: s\n")
		if dump := plan.Dump(q); !strings.Contains(dump, "filter "+c.test) {
			t.Errorf("%s: want %s, got\n%s", c.written, c.test, dump)
		}
		noted := false
		for _, n := range q.Notes {
			noted = noted || n.Code == noteAssumed && strings.Contains(n.Message, "`"+c.written+"`")
		}
		if noted != c.noted {
			t.Errorf("%s: noted %v, want %v (%v)", c.written, noted, c.noted, q.Notes)
		}
	}
}

// A number is written so that the reference loader reads the same number.
func TestWrittenNumbers(t *testing.T) {
	for _, c := range []struct {
		kind          plan.LitKind
		text, written string
	}{
		{plan.Int, "0104", "104"}, {plan.Int, "-007", "-7"}, {plan.Int, "00", "0"},
		{plan.Float, "1e3", "1.0e+3"}, {plan.Float, "1.5e3", "1.5e+3"}, {plan.Float, "2E-4", "2.0E-4"}, {plan.Float, "1.5", "1.5"},
	} {
		got, no := scalar(&plan.Lit{Kind: c.kind, Text: c.text})
		if no != nil || got != c.written {
			t.Errorf("%s: want %s, got %q %v", c.text, c.written, got, no)
		}
	}
}

// The place of a carried part starts at its own list item.
func TestCarriedPlace(t *testing.T) {
	for _, list := range []string{
		"x-untranslated:\n    - language: kql\n      reason: source\n      text: 'T'\n",
		"x-untranslated:\n    - language: kql\n      reason: not-mapped\n      text: invoke foo()\n",
		"x-untranslated: [{language: kql, reason: not-mapped, text: a}]\n",
	} {
		text := "detection:\n    s:\n        a: 1\n    condition: s\n" + list
		q := Read(text)
		var parts []*plan.Opaque
		parts = append(parts, q.Blocks...)
		for _, st := range q.Root.Stages {
			if o, ok := st.(*plan.Opaque); ok {
				parts = append(parts, o)
			}
		}
		for _, o := range parts {
			if got := text[o.Span.Start:o.Span.End]; o.Carrier && (strings.Contains(got, "x-untranslated") || !strings.Contains(got, "language")) {
				t.Errorf("place %q", got)
			}
		}
		if len(parts) == 0 {
			t.Errorf("no part read from %q", list)
		}
	}
}

// PCRE and Python let "$" match before a final line break, so a length with an
// upper bound says so. A lower bound counts the line break, as a length does.
func TestLengthNote(t *testing.T) {
	for op, noted := range map[plan.CmpOp]bool{plan.Lt: true, plan.Le: true, plan.Eq: true, plan.Gt: false, plan.Ge: false} {
		q := &plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{
			&plan.Filter{Cond: &plan.Cmp{Op: op, L: &plan.Call{Fn: plan.FnLen, Args: []plan.Expr{&plan.Field{Name: "a"}}}, R: &plan.Lit{Kind: plan.Int, Text: "4"}}},
		}}}
		got := false
		for _, n := range Write(q).Notes {
			got = got || n.Code == noteDialect
		}
		if got != noted {
			t.Errorf("%v: noted %v, want %v", op, got, noted)
		}
	}
}

// Ruling R44: a member of the JSON of a stored field is that stored field.
func TestStoredMember(t *testing.T) {
	member := &plan.Index{X: &plan.Call{Fn: plan.FnParseJSON, Args: []plan.Expr{&plan.Field{Name: "f"}}}, Key: &plan.Lit{Kind: plan.String, Text: "k"}}
	for _, cond := range []plan.Expr{
		&plan.Cmp{Op: plan.Eq, L: member, R: &plan.Lit{Kind: plan.String, Text: "v"}},
		&plan.Cmp{Op: plan.Eq, L: &plan.Field{Name: "g"}, R: member},
	} {
		res := Write(&plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{&plan.Filter{Cond: cond}}}})
		noted := false
		for _, n := range res.Notes {
			noted = noted || n.Code == plan.NoteStoredJSON
		}
		if !strings.Contains(res.Text, "f.k") || !noted {
			t.Errorf("want f.k with a note, got %s %v", res.Text, res.Notes)
		}
	}
}

// What the writer writes must read back to a plan that is written the same.
func TestWrittenOnce(t *testing.T) {
	f, g := plan.F("f"), plan.F("g")
	length := func(x plan.Expr) plan.Expr {
		return &plan.Cmp{Op: plan.Eq, L: &plan.Call{Fn: plan.FnLen, Args: []plan.Expr{x}}, R: &plan.Lit{Kind: plan.Int, Text: "8"}}
	}
	strict := func(x plan.Expr) plan.Expr { return &plan.Not{X: x, Strict: true} }
	eq := &plan.Cmp{Op: plan.Eq, L: f, R: plan.Str("x"), CI: true}
	contains := func(value string) plan.Expr {
		return &plan.Match{X: f, Kind: plan.Contains, Pattern: plan.Str(value), CI: true}
	}
	for name, cond := range map[string]plan.Expr{
		"length beside a test of the field": plan.AndOf(eq, strict(length(f))),
		"not in the empty text":             plan.OrOf(strict(&plan.In{X: f, Items: []plan.Expr{plan.Str("")}}), &plan.Not{X: &plan.IsEmpty{X: g}}),
		"contains the empty text":           plan.OrOf(&plan.Cmp{Op: plan.Eq, L: g, R: plan.Str("y"), CI: true}, plan.AndOf(contains(""), eq)),
		"one value twice":                   plan.AndOf(contains("a"), &plan.Cmp{Op: plan.Eq, L: g, R: plan.Str("y"), CI: true}, &plan.Match{X: f, Kind: plan.Term, Pattern: plan.Str("a"), CI: true}),
	} {
		q := &plan.Query{Lang: plan.EQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{&plan.Filter{Cond: cond}}}}
		first := Write(plan.Finish(q))
		again := Write(Read(first.Text))
		if first.Text != again.Text {
			t.Errorf("%s:\n%s\nthen\n%s", name, first.Text, again.Text)
		}
	}
}

// A guard of a test of a member names the member's field, not the field that
// holds the JSON.
func TestStoredMemberGuard(t *testing.T) {
	member := &plan.Index{X: &plan.Call{Fn: plan.FnParseJSON, Args: []plan.Expr{&plan.Field{Name: "f"}}}, Key: &plan.Lit{Kind: plan.String, Text: "k"}}
	res := Write(&plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{
		&plan.Filter{Cond: &plan.Not{X: &plan.IsEmpty{X: member}}},
	}}})
	if strings.Contains(res.Text, "f: ") || !strings.Contains(res.Text, "f.k: ") {
		t.Errorf("got %s", res.Text)
	}
}
