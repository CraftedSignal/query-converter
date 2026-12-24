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

// TestWrite compares the text written for a KQL query, without the lines that
// say where the data comes from.
func TestWrite(t *testing.T) {
	for _, c := range langtest.Cases(t, "testdata/write.txt") {
		t.Run(c.Name, func(t *testing.T) {
			var lines []string
			for _, line := range strings.Split(Write(kql.Read(c.Input)).Text, "\n") {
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
		for _, n := range Write(kql.Read(q)).Notes {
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
		first := Write(kql.Read(q)).Text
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
