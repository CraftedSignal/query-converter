package sigma

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/leql"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// noteOf says whether a note of the reader names the scalar as written.
func noteOf(q *plan.Query, written string) bool {
	for _, n := range q.Notes {
		if n.Code == noteAssumed && strings.Contains(n.Message, "`"+written+"`") {
			return true
		}
	}
	return false
}

// Every implicit resolver of PyYAML 6.0.4 decides what a plain scalar is, and
// pySigma takes bool, int, float, text and null: a date is "Unsupported type",
// "=" and "<<" have no constructor. Each modifier takes the types of its
// modify() signature.
func TestLoadedKinds(t *testing.T) {
	cases := []struct {
		entry, filter, noted string
	}{
		{"f: yes", "(eq $f true)", "yes"}, {"f: Yes", "(eq $f true)", "Yes"}, {"f: YES", "(eq $f true)", "YES"},
		{"f: on", "(eq $f true)", "on"}, {"f: ON", "(eq $f true)", "ON"},
		{"f: No", "(eq $f false)", "No"}, {"f: off", "(eq $f false)", "off"},
		{"f: true", "(eq $f true)", ""}, {"f: False", "(eq $f false)", ""}, {"f: TRUE", "(eq $f true)", ""},
		{"f: y", `(eq~ $f "y")`, ""}, {"f: n", `(eq~ $f "n")`, ""}, {"f: yEs", `(eq~ $f "yEs")`, ""},
		{"f: 'yes'", `(eq~ $f "yes")`, ""}, {`f: "off"`, `(eq~ $f "off")`, ""}, {"f: !!str on", `(eq~ $f "on")`, ""},
		{"f: null", "(isnull $f)", ""}, {"f: Null", "(isnull $f)", ""}, {"f: ~", "(isnull $f)", ""}, {"f:", "(isnull $f)", ""},
		{"f: 2024-01-01", `(eq~ $f "2024-01-01")`, "2024-01-01"},
		{"f: 2001-12-14 21:59:43", `(eq~ $f "2001-12-14 21:59:43")`, "2001-12-14 21:59:43"},
		{"f: 2024-13-01", `(eq~ $f "2024-13-01")`, "2024-13-01"},
		{"f: 2024-1-1", `(eq~ $f "2024-1-1")`, ""},
		{"f: =", `(eq~ $f "=")`, "="}, {"f: <<", `(eq~ $f "<<")`, "<<"},
		{"f: [yes, No]", "(in $f [true false])", "yes"},
		{"f|neq: off", "(not (eq $f false))", "off"},
		{"f|contains: yes", `(contains~ $f "yes")`, "yes"},
		{"f|startswith: No", `(prefix~ $f "No")`, "No"},
		{"f|endswith: 0777", `(suffix~ $f "0777")`, "0777"},
		{"f|contains: 4444", `(contains~ $f "4444")`, "4444"},
		{"f|cased: yes", `(eq $f "yes")`, "yes"},
		{"f|cased: 5", `(eq $f "5")`, "5"},
		{"f|re: on", `"on"`, "on"},
		{"f|re: 5", `"5"`, "5"},
		{"f|exists: yes", "(not (isnull $f))", "yes"},
		{"f|exists: off", "(isnull $f)", "off"},
		{"f|exists: true", "(not (isnull $f))", ""},
		{"f|exists: 'yes'", "opaque", "yes"},
		{"f|exists: 1", "opaque", "1"},
		{"f|gt: yes", "opaque", "yes"},
		{"f|gt: '5'", "opaque", "5"},
		{"f|gt: 007", "(gt $f 7)", "007"},
		{"f|contains: null", "opaque", ""},
	}
	for _, c := range cases {
		q := Read("detection:\n    s:\n        " + c.entry + "\n    condition: s\n")
		dump := plan.Dump(q)
		if !strings.Contains(dump, c.filter) {
			t.Errorf("%s: want %s, got\n%s", c.entry, c.filter, dump)
		}
		written := c.noted
		if written == "" {
			if len(q.Notes) != 0 {
				t.Errorf("%s: note %v", c.entry, q.Notes)
			}
		} else if !noteOf(q, written) {
			t.Errorf("%s: no note naming %q (%v)", c.entry, written, q.Notes)
		}
	}
}

// pySigma refuses a boolean that stands without a field.
func TestKeywordBoolean(t *testing.T) {
	q := Read("detection:\n    keywords:\n        - yes\n        - 007\n    condition: keywords\n")
	if dump := plan.Dump(q); !strings.Contains(dump, `"yes"`) || !noteOf(q, "yes") {
		t.Errorf("got %s %v", dump, q.Notes)
	}
}

// Text that YAML 1.1 reads as another kind is written so that it stays text,
// as a value and as a field name.
func TestWrittenTextStaysText(t *testing.T) {
	for _, text := range []string{"yes", "No", "on", "off", "true", "y", "null", "Null", "~", "", "2024-01-01", "2001-12-14 21:59:43", "=", "<<", "0777", "1e3", "12:30:00", "+.5", ".inf", "0x1F", "1_000"} {
		for _, field := range []string{"f", text} {
			if field == "" {
				continue
			}
			cond := &plan.Cmp{Op: plan.Eq, L: &plan.Field{Name: field}, R: plan.Str(text), CI: true}
			q := &plan.Query{Lang: plan.EQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{&plan.Filter{Cond: cond}}}}
			res := Write(q)
			back := Read(res.Text)
			want := plan.DumpExpr(cond)
			if text == "" {
				want = `""`
			}
			if dump := plan.Dump(back); !strings.Contains(dump, want) || noteOf(back, text) {
				t.Errorf("%q field %q: written\n%s\nread %s %v", text, field, res.Text, dump, back.Notes)
			}
		}
	}
}

// The note on a length test says what a value with one more line break does to
// the rule: it passes the test, or under a negation it fails the rule.
func TestLengthNoteDirection(t *testing.T) {
	for query, want := range map[string]string{
		"T | where strlen(a) == 4":      "passes",
		"T | where strlen(a) != 4":      "fails",
		"T | where not(strlen(a) <= 4)": "",
		"T | where not(strlen(a) > 4)":  "",
	} {
		var got []string
		for _, n := range Write(kql.Read(query)).Notes {
			if n.Code == noteDialect {
				got = append(got, n.Message)
			}
		}
		if want == "" {
			// Written with "more than 4", negated or not, which is exact.
			if len(got) != 0 {
				t.Errorf("%s: %v", query, got)
			}
		} else if len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: want %q, got %v", query, want, got)
		}
	}
}

var lengthPattern = regexp.MustCompile(`len\(\$a\)`)

// holds evaluates the condition of a rule read back for one value of "a";
// missing says that the event has no such field.
func holds(t *testing.T, e plan.Expr, value string, missing bool) bool {
	switch x := e.(type) {
	case *plan.And:
		for _, it := range x.Items {
			if !holds(t, it, value, missing) {
				return false
			}
		}
		return true
	case *plan.Or:
		for _, it := range x.Items {
			if holds(t, it, value, missing) {
				return true
			}
		}
		return false
	case *plan.Not:
		if x.Strict && missing {
			return false
		}
		return !holds(t, x.X, value, missing)
	case *plan.IsNull:
		return missing
	case *plan.IsEmpty:
		return missing || value == ""
	case *plan.Cmp:
		if missing {
			return false
		}
		n, _ := strconv.Atoi(x.R.(*plan.Lit).Text)
		if _, ok := x.L.(*plan.Call); !ok {
			return value == x.R.(*plan.Lit).Text
		}
		l := utf8.RuneCountInString(value)
		return map[plan.CmpOp]bool{plan.Eq: l == n, plan.Lt: l < n, plan.Le: l <= n, plan.Gt: l > n, plan.Ge: l >= n}[x.Op]
	}
	t.Fatalf("cannot evaluate %s", plan.DumpExpr(e))
	return false
}

// In KQL a text field without a value is empty and has length 0: the rule for
// an event without the field answers as it does for the empty text.
func TestKustoLengthOfMissing(t *testing.T) {
	for cond, want := range map[string]func(n int) bool{
		"strlen(a) == 0":          func(n int) bool { return n == 0 },
		"strlen(a) != 0":          func(n int) bool { return n != 0 },
		"strlen(a) == 4":          func(n int) bool { return n == 4 },
		"strlen(a) != 4":          func(n int) bool { return n != 4 },
		"strlen(a) < 5":           func(n int) bool { return n < 5 },
		"strlen(a) <= 4":          func(n int) bool { return n <= 4 },
		"strlen(a) > 0":           func(n int) bool { return n > 0 },
		"strlen(a) >= 0":          func(n int) bool { return true },
		"not(strlen(a) < 5)":      func(n int) bool { return n >= 5 },
		"not(strlen(a) > 4)":      func(n int) bool { return n <= 4 },
		"not(strlen(a) >= 1)":     func(n int) bool { return n < 1 },
		"not(strlen(a) == 0)":     func(n int) bool { return n != 0 },
		"strlen(a) < 5 or b == 1": func(n int) bool { return n < 5 },
		// Written by hand, not made: the alternative stays.
		"not(isnull(a) or strlen(a) < 5)": func(n int) bool { return n >= 5 },
	} {
		res := Write(kql.Read("T | where " + cond))
		back := Read(res.Text)
		var filter plan.Expr
		for _, st := range back.Root.Stages {
			if f, ok := st.(*plan.Filter); ok {
				filter = f.Cond
			}
		}
		if filter == nil || !lengthPattern.MatchString(plan.DumpExpr(filter)) {
			t.Errorf("%s: no length test in\n%s", cond, res.Text)
			continue
		}
		if or, ok := filter.(*plan.Or); ok && strings.Contains(cond, " or ") {
			// The other alternative is not evaluated.
			var kept []plan.Expr
			for _, it := range or.Items {
				if !strings.Contains(plan.DumpExpr(it), "$b") {
					kept = append(kept, it)
				}
			}
			filter = plan.OrOf(kept...)
		}
		for _, v := range []struct {
			value   string
			missing bool
		}{{"", true}, {"", false}, {"abcd", false}, {"abcdefg", false}} {
			if got := holds(t, filter, v.value, v.missing); got != want(len(v.value)) {
				t.Errorf("%s, value %q missing %v: %v\n%s", cond, v.value, v.missing, got, res.Text)
			}
		}
		if again := Write(back); again.Text != Write(Read(again.Text)).Text {
			t.Errorf("%s: no fixed point", cond)
		}
	}
}

// LEQL compares the text of a number with zeros in front.
func TestLeqlNumberText(t *testing.T) {
	for query, want := range map[string]string{
		"where(service=0365)":         "service: '0365'",
		"where(service!=0365)":        "service: '0365'",
		"where(service=365)":          "service: 365",
		"where(service IN [0365, 7])": "'0365'",
	} {
		if res := Write(leql.Read(query)); !strings.Contains(res.Text, want) {
			t.Errorf("%s: want %s, got\n%s %v", query, want, res.Text, res.Carried)
		}
	}
}

// A correlation key written as a YAML 1.1 boolean is one.
func TestCorrelationBoolean(t *testing.T) {
	text := "title: a\nname: a\ndetection:\n    s:\n        x: 1\n    condition: s\n---\ntitle: c\ncorrelation:\n    type: event_count\n    rules:\n        - a\n    timespan: 5m\n    condition:\n        gt: 3\n    generate: GENERATE\n"
	want := plan.Dump(Read(strings.Replace(text, "GENERATE", "false", 1)))
	for _, spelled := range []string{"no", "off"} {
		if got := plan.Dump(Read(strings.Replace(text, "GENERATE", spelled, 1))); got != want {
			t.Errorf("generate %s:\n%s\nwant\n%s", spelled, got, want)
		}
	}
}

// `cased` takes text only, so numbers of a case-sensitive list stand in an
// entry of their own, and what is written is valid for the reference loader.
func TestWrittenMixedList(t *testing.T) {
	for _, query := range []string{
		`T | where a in (0, "Failure", "Success")`,
		`T | where a !in (0, "Failure", "Success")`,
		`T | where a in (0, 1) or b == 2`,
		`T | where not(a in (0, "Failure")) and b == 2`,
		`T | where b == 1 and a in (5, "x")`,
	} {
		first := Write(kql.Read(query))
		back := Read(first.Text)
		for _, n := range back.Notes {
			t.Errorf("%s: %s\n%s", query, n.Message, first.Text)
		}
		if again := Write(back); again.Text != first.Text {
			t.Errorf("%s:\n%s\nthen\n%s", query, first.Text, again.Text)
		}
	}
}
