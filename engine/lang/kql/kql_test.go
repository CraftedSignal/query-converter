package kql

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestRead(t *testing.T)   { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T) { langtest.Corpus(t, plan.KQL, Read) }

func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.KQL, plainProse(Read), Write) }

// plainProse reads text around a query as the writer writes it: one line
// comment per line. A comment cannot say that it once was bare text.
func plainProse(read func(string) *plan.Query) func(string) *plan.Query {
	return func(text string) *plan.Query {
		q := read(text)
		var blocks []*plan.Opaque
		for _, block := range q.Blocks {
			if block.Reason != plan.Comment || block.What != "prose" {
				blocks = append(blocks, block)
				continue
			}
			for _, line := range strings.Split(strings.ReplaceAll(block.Text, "\r\n", "\n"), "\n") {
				c := *block
				c.Text, c.What = line, ""
				blocks = append(blocks, &c)
			}
		}
		q.Blocks = blocks
		return q
	}
}
