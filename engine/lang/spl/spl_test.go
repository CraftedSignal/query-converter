package spl

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestRead(t *testing.T)       { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T)     { langtest.Corpus(t, plan.SPL, Read) }
func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.SPL, Read, Write) }

// writeKQL writes a KQL query as the driver does, which gives no writer the end
// of an order (lang/README.md, R7a).
func writeKQL(query string) plan.Result { return Write(plan.OrderKept(kql.Read(query))) }

// TestWrite compares the text written for a KQL query, without the lines that
// say where the data comes from.
func TestWrite(t *testing.T) {
	for _, c := range langtest.Cases(t, "testdata/write.txt") {
		t.Run(c.Name, func(t *testing.T) {
			var lines []string
			for _, line := range strings.Split(writeKQL(c.Input).Text, "\n") {
				if strings.HasPrefix(line, "|") {
					lines = append(lines, line)
				}
			}
			if got := strings.Join(lines, "\n"); got != c.Want {
				t.Errorf("testdata/write.txt:%d\n query:\n%s\n got:\n%s\n want:\n%s", c.Line, c.Input, got, c.Want)
			}
		})
	}
}

// TestWriteTruthText checks that the text of a truth value, which no Kusto
// page gives, is not graded exact.
func TestWriteTruthText(t *testing.T) {
	for _, q := range []string{
		`T | extend f = a == "x" | where tostring(f) == "True"`,
		`T | extend f = a == "x" | extend g = strcat("is:", f)`,
		`T | extend g = strcat("is:", true)`,
	} {
		noted := false
		for _, n := range writeKQL(q).Notes {
			noted = noted || n.Code == "assumed-definition"
		}
		if !noted {
			t.Errorf("%s: no note assumed-definition", q)
		}
	}
}

// TestWriteStable checks that a written position in a list reads back to the
// same text (the corpus query that bag_keys and a position came from).
func TestWriteStable(t *testing.T) {
	for _, q := range []string{
		`T | extend k = tostring(bag_keys(x)[0])`,
		`T | extend k = bag_keys(x)[-1], u = parse_json(x)[0], v = parse_json(x)[-1]`,
	} {
		first := writeKQL(q).Text
		if again := Write(Read(first)).Text; again != first {
			t.Errorf("%s:\n first:\n%s\n again:\n%s", q, first, again)
		}
	}
}

// TestReadLimitNote checks that a limit on rows whose order no page states
// says so, and that one on events or sorted rows does not.
func TestReadLimitNote(t *testing.T) {
	for q, want := range map[string]bool{
		`index=a | stats count by host | head 2`: true,
		`index=a | stats count by host | tail 2`: true,
		`| inputlookup l.csv | tail 3`:           true,
		`index=a | head 2`:                       false,
		`index=a | sort 0 x | head 2`:            false,
	} {
		noted := false
		for _, n := range Read(q).Notes {
			noted = noted || n.Code == "assumed-definition"
		}
		if noted != want {
			t.Errorf("%s: note assumed-definition is %v, want %v", q, noted, want)
		}
	}
}

// TestReadTimeSides checks that time ranges under OR beside other tests are
// noted, and two ranges that stand alone are not.
func TestReadTimeSides(t *testing.T) {
	for q, want := range map[string]bool{
		`index=a (earliest=-2d code=1) OR (earliest=-9d code=2)`:          true,
		`index=a ((earliest=-24h latest<@d) OR (earliest>=@d+1h)) code=1`: false,
		`index=a | accum bytes`: true,
	} {
		noted := false
		for _, n := range Read(q).Notes {
			noted = noted || n.Code == "assumed-definition" && strings.Contains(n.Message, "OR") || n.Code == "function-nuance" && strings.Contains(n.Message, "accum")
		}
		if noted != want {
			t.Errorf("%s: noted is %v, want %v", q, noted, want)
		}
	}
}

// TestReadBracketStart checks the note on a subsearch that names no generating
// command first
// (https://help.splunk.com/en/splunk-enterprise/search/search-manual/9.4/subsearches/about-subsearches).
func TestReadBracketStart(t *testing.T) {
	for q, want := range map[string]bool{
		`index=a | append [index=b]`:                          true,
		`index=a | append [search index=b]`:                   false,
		`index=a | append [| inputlookup l.csv]`:              false,
		`index=a | append [inputlookup l.csv]`:                false,
		`index=a [search index=b | fields host]`:              false,
		`index=a | appendpipe [stats count]`:                  false,
		`index=a | union [index=b] [search index=c]`:          true,
		`| multisearch [search index=b] [search index=c]`:     false,
		`index=a | join host [index=b | stats count by host]`: true,
	} {
		noted := false
		for _, n := range Read(q).Notes {
			noted = noted || strings.Contains(n.Message, "generating command")
		}
		if noted != want {
			t.Errorf("%s: noted is %v, want %v", q, noted, want)
		}
	}
}

// TestReadUnorderedHead checks that the first rows of a command that states no
// order are a plain limit with a note, and those after an explicit sort by the
// time too, without one.
func TestReadUnorderedHead(t *testing.T) {
	for q, noted := range map[string]bool{
		`| makeresults count=5 | head 3`:                true,
		`| tstats count where index=a by host | head 3`: true,
		`| rest /services/server/info | head 3`:         true,
		`| inputlookup l.csv | head 3`:                  true,
		`index=a | sort - _time | head 3`:               false,
	} {
		got := Read(q)
		said := false
		for _, n := range got.Notes {
			said = said || n.Code == "assumed-definition" && strings.Contains(n.Message, "order")
		}
		if said != noted {
			t.Errorf("%s: noted is %v, want %v: %v", q, said, noted, got.Notes)
		}
		// sort keeps 10,000 rows, which is a top of its own; head adds no
		// second one.
		tops := 0
		for _, st := range got.Root.Stages {
			if _, top := st.(*plan.Top); top {
				tops++
			}
		}
		if tops > 1 {
			t.Errorf("%s: a second top by time", q)
		}
	}
}

// TestReadBracketSpace checks that a generating command is known by its name
// whatever space follows it.
func TestReadBracketSpace(t *testing.T) {
	for _, q := range []string{
		"index=a | append [inputlookup\nl.csv]",
		"index=a | append [rest\n/services/x]",
		"index=a | append [tstats\tcount where index=b by host]",
		"index=a | append [search\nindex=b]",
		"index=a | append [inputlookup\r\nl.csv]",
	} {
		got := Read(q)
		for _, n := range got.Notes {
			if strings.Contains(n.Message, "generating command") {
				t.Errorf("%q: %s", q, n.Message)
			}
		}
		for _, word := range []string{`"inputlookup"`, `"rest"`, `"tstats"`, `"search"`} {
			if strings.Contains(plan.Dump(got), "has * "+word) {
				t.Errorf("%q: searches for %s", q, word)
			}
		}
	}
}

// TestReadUnnamedLimit checks that a head and a tail behind a step that
// changed the column of the order both say that the order has no name there: a
// reader does not know whether a target writes the step.
func TestReadUnnamedLimit(t *testing.T) {
	for q, want := range map[string]bool{
		`index=a | eval _time=0 | where x=1 | head 3`: true,
		`index=a | eval _time=0 | where x=1 | tail 3`: true,
		// The rows are still sorted: head takes the first of them, but tail
		// counts from an end that no column names any more.
		`index=a | sort 0 bytes | eval bytes=0 | where x=1 | head 3`: false,
		`index=a | sort 0 bytes | eval bytes=0 | where x=1 | tail 3`: true,
	} {
		said := false
		for _, n := range Read(q).Notes {
			said = said || n.Code == "assumed-definition" && strings.Contains(n.Message, "without that order")
		}
		if said != want {
			t.Errorf("%s: said is %v, want %v", q, said, want)
		}
	}
}

// TestReadOrderNotes checks what is said of the order where a step reads one
// that the plan has no name for. "Appends the results of a subsearch to the
// current results": the rows of the search come first
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/append).
// stats has no sentence on the order of its rows.
func TestReadOrderNotes(t *testing.T) {
	const appended = "the rows of the search come first"
	for q, want := range map[string]struct {
		code, part string
	}{
		`index=a | append [search index=b] | head 3`:             {"row-order", appended},
		`index=a | append [search index=b] | dedup host`:         {"row-order", appended},
		`index=a | append [search index=b] | streamstats count`:  {"row-order", appended},
		`index=a | append [search index=b] | eval x=1 | accum x`: {"row-order", appended},
		`index=a | appendpipe [stats count] | head 3`:            {"row-order", appended},
		`index=a | stats count by h | head 3`:                    {"assumed-definition", "is not stated"},
		`index=a | stats count by h | streamstats count as n`:    {"assumed-definition", "is not stated"},
		// One row per key: no first match is taken among several.
		`index=a | join h [search index=b | stats count by h]`:        {},
		`index=a | join h [search index=b | stats count by h, g]`:     {"assumed-definition", "is not stated"},
		`index=a | join h [search index=b | append [search index=c]]`: {"row-order", appended},
		`index=a | join max=0 h [search index=b | stats count by h]`:  {},
		`index=a | stats count by h | where count>1 | tail 3`:         {"assumed-definition", "is not stated"},
		`index=a | append [search index=b] | tail 3`:                  {"row-order", appended},
		`index=a | append [search index=b] | sort 0 - x | head 3`:     {},
	} {
		var said []string
		for _, n := range Read(q).Notes {
			if strings.Contains(n.Message, "order") {
				said = append(said, string(n.Code)+": "+n.Message)
			}
		}
		if want.code == "" && len(said) > 0 || want.code != "" && (len(said) != 1 || !strings.HasPrefix(said[0], want.code+": ") || !strings.Contains(said[0], want.part)) {
			t.Errorf("%s: %q", q, said)
		}
	}
}

// TestReadCarriedLimitNote checks that a limit kept as text has no note that
// it was taken.
func TestReadCarriedLimitNote(t *testing.T) {
	for _, n := range Read(`index=a | transaction h startswith=eval(x="1") endswith=eval(y="2") | head 2`).Notes {
		if n.Code == "assumed-definition" {
			t.Error(n.Message)
		}
	}
}

// TestReadReversedLimitNote checks that a limit behind a carried reverse says
// the order is reversed: reverse "reverses the order of the results"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/reverse).
func TestReadReversedLimitNote(t *testing.T) {
	for q, want := range map[string]string{
		`index=a | mvexpand m | reverse | head 1`:            "The carried step reverse reverses the order of the rows before this limit",
		`index=a | mvexpand m | reverse | tail 1`:            "The carried step reverse reverses the order of the rows before this limit",
		`index=a | mvexpand m | reverse | streamstats count`: "The carried step reverse reverses the order of the rows before this step",
	} {
		said := false
		for _, n := range Read(q).Notes {
			said = said || strings.Contains(n.Message, want)
		}
		if !said {
			t.Errorf("%s: no note %q: %v", q, want, Read(q).Notes)
		}
	}
	// A step that may change the order still leaves it unstated.
	for _, n := range Read(`index=a | mvexpand m | unknowncmd | head 1`).Notes {
		if strings.Contains(n.Message, "reverse") {
			t.Errorf("unknowncmd: %s", n.Message)
		}
	}
}

// TestReadFirstMatchOverwritten checks that the order a join takes its first
// match in is said where a step wrote a column after it got a fixed value: the
// rows of one key then differ. "By default, only the first row of the subsearch
// that matches a row of the main search is returned."
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/join).
func TestReadFirstMatchOverwritten(t *testing.T) {
	const (
		stated = "sort [$@time desc nulls-last]"
		noted  = "is not stated"
	)
	for step, want := range map[string]string{
		"rename x as y":                             stated,
		`rex field=x "(?<y>[0-9]+)"`:                stated,
		"lookup t x OUTPUT y":                       stated,
		"lookup t x":                                stated,
		"spath input=x path=a output=y":             stated,
		"mvexpand y":                                stated,
		"eventstats max(x) as y by h":               stated,
		"stats values(x) as y by k, h":              noted,
		"unknowncommand y":                          noted,
		"append [search index=c]":                   "the rows of the search come first",
		"join max=0 k [search index=c | table k y]": noted,
		"```NOT TRANSLATED (kql, not-mapped, mv-apply): no translation rule for this step yet.\n> mv-apply y```": noted,
		// These leave y as it is, or give it one value again.
		"where x=1":                "",
		"sort 0 x":                 "sort [$x",
		"mvexpand x":               "",
		"rename x as z":            "",
		"rename x as y | eval y=2": "",
		"rename x as k":            "",
		"stats count by k, y":      "",
	} {
		q := "index=a | join k [search index=b | eval y=1 | " + step + " | table k y]"
		if strings.HasPrefix(step, "```") {
			q = "index=a | join k [search index=b | eval y=1 " + step + " | table k y]"
		}
		got := Read(q)
		var join *plan.Join
		for _, st := range got.Root.Stages {
			if x, ok := st.(*plan.Join); ok {
				join = x
			}
		}
		if join == nil {
			t.Errorf("%s: no join\n%s", q, plan.Dump(got))
			continue
		}
		said := plan.Dump(&plan.Query{Lang: plan.SPL, Root: join.Right})
		for _, n := range got.Notes {
			if strings.Contains(n.Message, "order") {
				said += "\n" + n.Message
			}
		}
		if want == "" && (strings.Contains(said, "sort [") || strings.Contains(said, "order")) || !strings.Contains(said, want) {
			t.Errorf("%s: want %q\n%s", q, want, said)
		}
	}
}

// joinSide reads the right side of the one join of a query, and gives what the
// notes say of an order.
func joinSide(t *testing.T, side string) (string, string) {
	t.Helper()
	q := Read("index=a | join k [" + side + "]")
	for _, st := range q.Root.Stages {
		if join, ok := st.(*plan.Join); ok {
			var said []string
			for _, n := range q.Notes {
				if strings.Contains(n.Message, "order") {
					said = append(said, n.Message)
				}
			}
			return plan.Dump(&plan.Query{Lang: plan.SPL, Root: join.Right}), strings.Join(said, "\n")
		}
	}
	t.Fatalf("%s: no join", side)
	return "", ""
}

// TestReadFirstMatchInternal checks the first match behind fields, which keeps
// the internal fields: "By default, the internal fields _raw and _time are
// included in output"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/fields).
// The rows of one key differ in them until they are removed.
func TestReadFirstMatchInternal(t *testing.T) {
	for side, stated := range map[string]bool{
		"search index=b | fields k":                                                     true,
		"search index=b | fields k v":                                                   true,
		"search index=b | fields + k":                                                   true,
		"search index=b | fields k | where k=1":                                         true,
		"search index=b | fields k | eval m=1":                                          true,
		"search index=b | fields k | fields - _raw":                                     true,
		"search index=b | table k | append [search index=c] | fields k | fields - _raw": false, // noted, see below
		"search index=b | fields k | fields - _*":                                       false,
		"search index=b | fields k | fields - _raw, _time":                              false,
		"search index=b | fields - _* | fields k":                                       false,
		"search index=b | fields k | table k":                                           false,
		"search index=b | table k":                                                      false,
		"search index=b | table k | fields k":                                           false,
		"search index=b | dedup x | fields k | fields - _*":                             false,
		"search index=b | fields k | rename _raw as r | fields - _*":                    true,
		"search index=b | rename _raw as r | fields k | fields - _*":                    false,
		"search index=b | table k x | eval _raw=x | fields k":                           true,
		"| inputlookup l.csv | fields k":                                                false,
	} {
		dump, said := joinSide(t, side)
		// dedup states the order it reads itself, in front of it.
		if at := strings.LastIndex(dump, "dedup"); at >= 0 {
			dump = dump[at:]
		}
		if got := strings.Contains(dump, "sort [$@time desc nulls-last]"); got != stated {
			t.Errorf("%s: order stated is %v, want %v\n%s", side, got, stated, dump)
		}
		if noted := strings.Contains(side, "append"); noted != (said != "") {
			t.Errorf("%s: noted %q", side, said)
		}
	}
}

// TestReadFirstMatchSingle checks a side with one row for every join key: "only
// the first row of the subsearch that matches a row of the main search is
// returned" chooses among one row, so nothing is to be said of the order.
func TestReadFirstMatchSingle(t *testing.T) {
	for side, single := range map[string]bool{
		"search index=b | stats count by k":                                                     true,
		"search index=b | stats count":                                                          true,
		"search index=b | stats count, values(x) as v by k":                                     true,
		"search index=b | stats count by j | rename j as k":                                     true,
		"search index=b | stats count by k | where count>1":                                     true,
		"search index=b | stats count by k | eval m=count*2":                                    true,
		"search index=b | stats count by k | lookup t k OUTPUT o":                               true,
		"search index=b | stats count by k | fields k count":                                    true,
		"search index=b | stats count by k | eventstats sum(count) as s":                        true,
		"search index=b | stats count by k, h | stats count by k":                               true,
		"| tstats count where index=b by k":                                                     true,
		"search index=b | stats count by k, h":                                                  false,
		"search index=b | stats count by h":                                                     false,
		"search index=b | stats count by k, h | fields k count":                                 false,
		"search index=b | stats count, values(x) as v by k | mvexpand v":                        false,
		"search index=b | stats count by k | eval k=lower(k)":                                   false,
		"search index=b | stats count by k | rex field=k mode=sed \"s/a/b/g\"":                  false,
		"search index=b | stats count by k | unknowncommand z":                                  false,
		"search index=b | stats count by k | append [search index=c]":                           false,
		"search index=b | stats count, values(v) as v by j | rename j as k | rename count as k": false,
	} {
		if dump, said := joinSide(t, side); (said == "") != single || strings.Contains(dump, "sort [") {
			t.Errorf("%s: one row per key is %v, noted %q\n%s", side, single, said, dump)
		}
	}
}

// TestReadCarriedName checks that the name of a step kept as text behind a
// transaction is its first word, whatever white space follows it.
func TestReadCarriedName(t *testing.T) {
	for step, want := range map[string]string{"head\n2": "head", "sort\t0 _time": "sort", "head 2": "head", "tail\r\n2": "tail"} {
		q := Read(`index=a | transaction h startswith=eval(x="1") endswith=eval(y="2") | ` + step)
		last, ok := q.Root.Stages[len(q.Root.Stages)-1].(*plan.Opaque)
		if !ok || last.What != want || last.Text != step {
			t.Errorf("%q: %+v", step, last)
		}
	}
}

// TestReadBehindExpandedTail checks a step that reads the order behind such a
// tail: "The events are returned in reverse order, starting at the end of the
// result set", an order the plan has no name for, so it is noted.
func TestReadBehindExpandedTail(t *testing.T) {
	for _, step := range []string{"head 1", "tail 1", "dedup h", "streamstats count as n"} {
		noted := false
		q := Read("index=a | sort 0 c | mvexpand m | tail 2 | " + step)
		for _, n := range q.Notes {
			noted = noted || n.Code == "assumed-definition" && strings.Contains(n.Message, "is not stated")
		}
		if !noted {
			t.Errorf("%s: no note\n%s", step, plan.Dump(q))
		}
	}
}
