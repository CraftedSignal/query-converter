package sigma

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestRead(t *testing.T)       { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T)     { langtest.Corpus(t, plan.Sigma, Read) }
func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.Sigma, Read, Write) }
