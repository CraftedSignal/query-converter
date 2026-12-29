package kql

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The forms only our writer makes are read as such when the text is exactly
// what the writer writes. Each text here differs from it in a way that changes
// what it computes, so it must not read as a sequence or as a lookback.
func TestLookalikesArePlainKQL(t *testing.T) {
	const (
		scanStart = "| mv-expand seq_key to typeof(string) | where isnotempty(seq_key) | partition hint.strategy=native by seq_key (sort by TimeGenerated asc | scan with_match_id=seq_id declare (seq_step: long) with ("
		scanEnd   = ")) | summarize seq_step = max(seq_step), seq_events = make_list(pack_all()) by seq_key, seq_id | where seq_step == 2"
		ownKeys   = "T | extend seq_key = set_union(pack_array(tostring(id)), pack_array(tostring(parent))) "
		steps     = "step s1: a == 1 and seq_key == tostring(id) => seq_step = 1; step s2: b == 2 and seq_key == tostring(parent) => seq_step = 2;"
		look      = "T | sort by k asc, t asc | extend _seq1_0 = row_number() | sort by k asc, _seq1_0 asc | extend _seq1_1 = row_cumsum(toint(isnotempty(x)), k != prev(k)) - toint(isnotempty(x)) | as hint.materialized=true _stream1 | lookup kind=leftouter (_stream1 | where isnotempty(k) and isnotempty(x) | project k, _seq1_1 = _seq1_1 + 1, _look1_1 = x) on k, _seq1_1 | extend p = _look1_1 | sort by _seq1_0 asc | project-away _seq1_0, _seq1_1, _look1_1"
		one       = "T | sort by t asc | extend _seq1_0 = row_number() | sort by k asc, _seq1_0 asc | extend _seq1_1 = row_number(1, k != prev(k)) | as hint.materialized=true _stream1 | lookup kind=leftouter (_stream1 | where isnotempty(k) | project k, _seq1_1 = _seq1_1 + 1, _look1_1 = x) on k, _seq1_1 | extend p = _look1_1 | sort by _seq1_0 asc | project-away _seq1_0, _seq1_1, _look1_1"
	)
	for name, text := range map[string]string{
		"rows filed under another field":  "T | extend seq_key = set_union(pack_array(tostring(other)), pack_array(\"zzz\")) " + scanStart + steps + scanEnd,
		"a key with another guard":        "T | extend seq_key = set_union(pack_array(iff(a == 5, tostring(pack_array(h, id)), \"all\")), pack_array(iff(a == 5, tostring(pack_array(h, parent)), \"all\"))) " + scanStart + strings.NewReplacer("tostring(id)", "iff(a == 5, tostring(pack_array(h, id)), \"all\")", "tostring(parent)", "iff(a == 5, tostring(pack_array(h, parent)), \"all\")").Replace(steps) + scanEnd,
		"the key inside an or":            ownKeys + scanStart + strings.Replace(steps, "a == 1 and", "a == 1 or c == 3 and", 1) + scanEnd,
		"the time bound inside an or":     ownKeys + scanStart + strings.Replace(steps, "b == 2 and", "b == 2 or c == 3 and TimeGenerated - s1.TimeGenerated <= 5m and", 1) + scanEnd,
		"another number of rows back":     strings.Replace(look, "_seq1_1 + 1", "_seq1_1 + 5", 1),
		"another cumulation":              strings.Replace(look, "k != prev(k)) - toint(isnotempty(x))", "z != prev(z)) + 7", 1),
		"another filter of the rows":      strings.Replace(look, "where isnotempty(k) and isnotempty(x)", "where level > 3", 1),
		"another order after":             strings.Replace(look, "sort by _seq1_0 asc | project-away", "sort by p asc | project-away", 1),
		"another table":                   strings.Replace(one, "(_stream1 | where isnotempty(k)", "(other | where 1 == 0", 1),
		"another first row number":        strings.Replace(one, "row_number(1,", "row_number(100,", 1),
		"the rows are numbered each time": strings.Replace(one, "hint.materialized=true ", "", 1),
	} {
		q := Read(text)
		for _, st := range q.Root.Stages {
			if special(st) {
				t.Errorf("%s: read as %s", name, plan.DumpStage(st))
			}
		}
	}
	for _, text := range []string{ownKeys + scanStart + steps + scanEnd, look, one} {
		q := Read(text)
		if !slices.ContainsFunc(q.Root.Stages, special) {
			t.Errorf("the written form is not read: %s", text)
		}
	}
}

// special reports whether st is what one of the written forms is read as.
func special(st plan.Stage) bool {
	switch x := st.(type) {
	case *plan.Sequence:
		return true
	case *plan.Aggregate:
		return x.Scope == plan.Running && len(x.Keys) > 0
	}
	return false
}

// The lookback block is right whether or not a column of the output name is
// there already (the lookup operator renames right-side columns on a name
// conflict), and numbers the rows once (as operator, hint.materialized).
func TestLookbackWritten(t *testing.T) {
	for _, c := range []struct {
		spl       string
		want, not []string
	}{
		{
			spl:  `index=a | eval y="old" | sort 0 t | streamstats current=f last(x) as y by k`,
			want: []string{"| as hint.materialized=true _stream1", "_look1_1 = x) on k, _seq1_1", "| extend y = _look1_1", "| project-away _seq1_0, _seq1_1, _look1_1"},
		},
		// The rows keep the order they had, although the output takes the name
		// of the field they were sorted by.
		{
			spl:  `index=a | sort 0 t | streamstats current=f last(x) as t by k | head 1`,
			want: []string{"| sort by t asc nulls last\n| extend _seq1_0 = row_number()\n| sort by k asc, _seq1_0 asc\n", "| extend t = _look1_1\n| sort by _seq1_0 asc\n| project-away _seq1_0, _seq1_1, _look1_1\n| take 1"},
		},
		{
			spl:  `index=a | sort 0 -t | streamstats current=f window=1 last(x) as t by k`,
			want: []string{"| extend t = _look1_1\n| sort by _seq1_0 asc\n| project-away _seq1_0, _seq1_1, _look1_1"},
		},
		// Whether one aggregation of a command reads the output of another is
		// not said by the streamstats page: not written.
		{
			spl:  `index=a | sort 0 k t | streamstats current=f last(x) as p, last(p) as q by k`,
			want: []string{"NOT TRANSLATED (spl, not-mapped, streamstats-by)"},
			not:  []string{"_stream1"},
		},
		// A column of a name the block makes itself.
		{
			spl:  `index=a | sort 0 t | where _look1_1="z" | streamstats current=f last(x) as y by k`,
			want: []string{"NOT TRANSLATED (spl, not-mapped, streamstats-by)"},
			not:  []string{"_stream1"},
		},
	} {
		text := Write(spl.Read(c.spl)).Text
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s\nwant %q in\n%s", c.spl, want, text)
			}
		}
		for _, not := range c.not {
			if strings.Contains(text, not) {
				t.Errorf("%s\nwant no %q in\n%s", c.spl, not, text)
			}
		}
	}
}

// What streamstats current=f leaves in a field that already has a value, where
// no row is before, is not said by its documentation: a column the query made
// is named in a note.
func TestLookbackKeptValueNote(t *testing.T) {
	for query, noted := range map[string]bool{
		`index=a | eval y="old" | sort 0 t | streamstats current=f last(x) as y by k | where y="old"`:          true,
		`index=a | eval y="old" | sort 0 t | streamstats current=f window=1 last(x) as y by k | where y="old"`: true,
		`index=a | sort 0 t | streamstats current=f last(x) as y by k`:                                         false,
		`index=a | eval z="old" | sort 0 t | streamstats current=f last(x) as y by k`:                          false,
	} {
		notes := Write(spl.Read(query)).Notes
		got := slices.ContainsFunc(notes, func(n plan.Note) bool {
			return n.Code == "assumed-definition" && strings.Contains(n.Message, "current=f")
		})
		if got != noted {
			t.Errorf("%s: noted %v, want %v: %v", query, got, noted, notes)
		}
	}
}

// Dotted member access keeps its segment across local and bound pipelines.
func TestMadeUnderAName(t *testing.T) {
	for query, want := range map[string]string{
		`T | extend d = parse_json(x) | as A | join (A | where d.k == 1) on h`:                        `(index $d "k")`,
		`T | extend d = parse_json(x) | as hint.materialized=true A | join (A | where d.k == 1) on h`: `(index $d "k")`,
		`T | extend d = parse_json(x) | as A | union (A | where d.k == 1)`:                            `(index $d "k")`,
		`T | extend d = parse_json(x) | as A | where h == 1 | join (A | where d.k == 1) on h`:         `(index $d "k")`,
		`T | as A | extend d = parse_json(x) | join (A | where d.k == 1) on h`:                        `(index $d "k")`,
		`T | extend d = parse_json(x) | as A | join (B | where d.k == 1) on h`:                        `(index $d "k")`,
	} {
		var filters []string
		var walk func(p *plan.Pipeline)
		walk = func(p *plan.Pipeline) {
			for _, st := range p.Stages {
				for _, sub := range plan.SubPipelines(st) {
					walk(sub)
				}
				if f, ok := st.(*plan.Filter); ok && len(filters) == 0 {
					if d := plan.DumpStage(f); strings.Contains(d, "d") && strings.Contains(d, "k") {
						filters = append(filters, d)
					}
				}
			}
		}
		walk(Read(query).Root)
		if len(filters) != 1 || !strings.Contains(filters[0], want) {
			t.Errorf("%s: want %s in %v", query, want, filters)
		}
	}
}

// The first N rows of each key are those of the order the rows had: no block
// reads it from the sort's fields, which a step between may have given new
// values, and the rows stay in that order.
func TestDedupWritten(t *testing.T) {
	for _, query := range []string{
		`index=a | sort 0 t | eval t=x | dedup 2 h`,
		`index=a | sort 0 t | streamstats current=f last(x) as t by k | dedup 2 h`,
		`index=a | sort 0 -t | dedup 2 h | head 1`,
	} {
		text := Write(spl.Read(query)).Text
		row := "_row1"
		for _, want := range []string{"| extend " + row + " = row_number()", "(sort by " + row + " asc | take 2)", "| sort by " + row + " asc\n| project-away " + row} {
			if !strings.Contains(text, want) {
				t.Errorf("%s\nwant %q in\n%s", query, want, text)
			}
		}
		if strings.Contains(text, "(sort by t ") {
			t.Errorf("%s\nsorted by the field again:\n%s", query, text)
		}
		if back := Read(text); !slices.ContainsFunc(back.Root.Stages, func(st plan.Stage) bool {
			d, ok := st.(*plan.Dedup)
			return ok && d.N == "2"
		}) {
			t.Errorf("%s: not read back:\n%s", query, text)
		}
	}
	for name, text := range map[string]string{
		"the last rows of the order": "T | sort by t asc | extend _row1 = row_number() | partition hint.strategy=native by h (sort by _row1 desc | take 2) | sort by _row1 asc | project-away _row1",
		"another order after":        "T | sort by t asc | extend _row1 = row_number() | partition hint.strategy=native by h (sort by _row1 asc | take 2) | sort by _row1 desc | project-away _row1",
		"another numbering":          "T | sort by t asc | extend _row1 = row_number(5, h != prev(h)) | partition hint.strategy=native by h (sort by _row1 asc | take 2) | sort by _row1 asc | project-away _row1",
	} {
		if q := Read(text); slices.ContainsFunc(q.Root.Stages, func(st plan.Stage) bool { _, ok := st.(*plan.Dedup); return ok }) {
			t.Errorf("%s: read as a dedup: %s", name, text)
		}
	}
}

// The note on a value kept where no row is before is for a column that exists
// before the step: after a step that replaces the columns, only those it
// lists.
func TestKeptValueNoteAfterReplacedColumns(t *testing.T) {
	for query, noted := range map[string]bool{
		`index=a | stats count by h t | sort 0 t | streamstats current=f last(t) as y by h`:                false,
		`index=a | eval y="old" | stats count by h t | sort 0 t | streamstats current=f last(t) as y by h`: false,
		`index=a | stats count by h t | sort 0 t | streamstats current=f last(t) as count by h`:            true,
		`index=a | table t h y | sort 0 t | streamstats current=f last(t) as y by h`:                       true,
		`index=a | eval y="old" | fields - y | sort 0 t | streamstats current=f last(x) as y by k`:         false,
	} {
		notes := Write(spl.Read(query)).Notes
		got := slices.ContainsFunc(notes, func(n plan.Note) bool {
			return n.Code == "assumed-definition" && strings.Contains(n.Message, "current=f")
		})
		if got != noted {
			t.Errorf("%s: noted %v, want %v: %v", query, got, noted, notes)
		}
	}
}

// A bare "null" is a name in KQL, not the missing value
// (learn.microsoft.com/kusto/query/scalar-data-types/null-values: the null
// value of a type T is written T(null)).
func TestBareNullNote(t *testing.T) {
	for query, noted := range map[string]bool{
		`T | where score == null`:       true,
		`T | where score == ['null']`:   false,
		`T | where score == long(null)`: false,
		`T | where isnull(score)`:       false,
	} {
		q := Read(query)
		got := slices.ContainsFunc(q.Notes, func(n plan.Note) bool {
			return strings.Contains(n.Message, "isnull()") && strings.Contains(n.Message, "T(null)")
		})
		if got != noted {
			t.Errorf("%s: noted %v, want %v: %v", query, got, noted, q.Notes)
		}
	}
}

// An order a query states stays stated: the five latest events, put back in
// summarize keeps the rows without a key as one group (summarize operator),
// which a dedup does not say: a note says so, where the key can be missing.
func TestOneRowOfEachKeyNote(t *testing.T) {
	for query, noted := range map[string]bool{
		`T | summarize take_any(*) by k`:                                       true,
		`T | summarize any(*) by k, j`:                                         true,
		`T | where isnotempty(k) | summarize take_any(*) by k, j`:              true,
		`T | where isnotempty(k) | summarize take_any(*) by k`:                 false,
		`T | where isnotempty(k) and isnotempty(j) | summarize any(*) by k, j`: false,
		`T | summarize arg_max(t, *) by k`:                                     false,
		`T | distinct k`:                                                       false,
	} {
		q := Read(query)
		got := slices.ContainsFunc(q.Notes, func(n plan.Note) bool { return n.Code == "missing-values" })
		if got != noted {
			t.Errorf("%s: noted %v, want %v: %v", query, got, noted, q.Notes)
		}
	}
}

// "isnotnull(x)" goes only where it stands alone beside "isnotempty(x)".
func TestOnlyTheImpliedTestGoes(t *testing.T) {
	text := Write(Read(`T | where isnotnull(x) < true and isnotempty(x) < true`)).Text
	if !strings.Contains(text, "isnotnull(x) < true") {
		t.Errorf("a condition is gone: %s", text)
	}
}

// A column a step before reads or sorts by exists.
func TestKeptValueNoteForAReadColumn(t *testing.T) {
	for query, noted := range map[string]bool{
		`index=a | sort 0 t | streamstats current=f last(x) as t by k | dedup 2 h`:   true,
		`index=a | where y="1" | sort 0 t | streamstats current=f last(x) as y by k`: true,
		`index=a | sort 0 t | streamstats current=f last(x) as y by k`:               false,
	} {
		notes := Write(spl.Read(query)).Notes
		got := slices.ContainsFunc(notes, func(n plan.Note) bool {
			return n.Code == "assumed-definition" && strings.Contains(n.Message, "current=f")
		})
		if got != noted {
			t.Errorf("%s: noted %v, want %v: %v", query, got, noted, notes)
		}
	}
}

// EQL "head" returns the earliest matches and "tail" the most recent ones
// (the EQL pipe reference): of sequences, those completed first and last.
