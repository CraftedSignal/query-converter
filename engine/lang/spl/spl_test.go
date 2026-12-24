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
