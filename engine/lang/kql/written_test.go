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
		look      = "T | sort by k asc, t asc | extend _seq1_1 = row_cumsum(toint(isnotempty(x)), k != prev(k)) - toint(isnotempty(x)) | as hint.materialized=true _stream1 | lookup kind=leftouter (_stream1 | where isnotempty(k) and isnotempty(x) | project k, _seq1_1 = _seq1_1 + 1, _look1_1 = x) on k, _seq1_1 | extend p = _look1_1 | project-away _seq1_1, _look1_1 | sort by k asc, t asc"
		one       = "T | sort by t asc | sort by k asc, t asc | extend _seq1_1 = row_number(1, k != prev(k)) | as hint.materialized=true _stream1 | lookup kind=leftouter (_stream1 | where isnotempty(k) | project k, _seq1_1 = _seq1_1 + 1, _look1_1 = x) on k, _seq1_1 | extend p = _look1_1 | project-away _seq1_1, _look1_1 | sort by t asc"
	)
	for name, text := range map[string]string{
		"rows filed under another field":  "T | extend seq_key = set_union(pack_array(tostring(other)), pack_array(\"zzz\")) " + scanStart + steps + scanEnd,
		"a key with another guard":        "T | extend seq_key = set_union(pack_array(iff(a == 5, tostring(pack_array(h, id)), \"all\")), pack_array(iff(a == 5, tostring(pack_array(h, parent)), \"all\"))) " + scanStart + strings.NewReplacer("tostring(id)", "iff(a == 5, tostring(pack_array(h, id)), \"all\")", "tostring(parent)", "iff(a == 5, tostring(pack_array(h, parent)), \"all\")").Replace(steps) + scanEnd,
		"the key inside an or":            ownKeys + scanStart + strings.Replace(steps, "a == 1 and", "a == 1 or c == 3 and", 1) + scanEnd,
		"the time bound inside an or":     ownKeys + scanStart + strings.Replace(steps, "b == 2 and", "b == 2 or c == 3 and TimeGenerated - s1.TimeGenerated <= 5m and", 1) + scanEnd,
		"another number of rows back":     strings.Replace(look, "_seq1_1 + 1", "_seq1_1 + 5", 1),
		"another cumulation":              strings.Replace(look, "k != prev(k)) - toint(isnotempty(x))", "z != prev(z)) + 7", 1),
		"another filter of the rows":      strings.Replace(look, "where isnotempty(k) and isnotempty(x)", "where level > 3", 1),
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
			want: []string{"| as hint.materialized=true _stream1", "_look1_1 = x) on k, _seq1_1", "| extend y = _look1_1", "| project-away _seq1_1, _look1_1"},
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
