package eql

import (
	"slices"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestRead(t *testing.T)       { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T)     { langtest.Corpus(t, plan.EQL, Read) }
func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.EQL, Read, Write) }

// Dumps do not show notes, so what the reader assumes is stated here.
func TestNotes(t *testing.T) {
	const (
		member = "A member of a list by its number is read as no value when the list is shorter; Elasticsearch rejects an array index in EQL (\"Array indexes are not supported\")."
		match  = "match() is read as Elastic Endgame's EQL defines it, from the start of the text; Elasticsearch EQL does not have the function."
	)
	for query, want := range map[string][]string{
		`any where a == "x"`:                       nil,
		`any where a[0] == "x" and b[1] == "y"`:    {member},
		`any where match(a, "x") or match(b, "y")`: {match},
	} {
		var got []string
		for _, n := range Read(query).Notes {
			if n.Code != "assumed-definition" {
				t.Errorf("%s: note code %s", query, n.Code)
			}
			got = append(got, n.Message)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: notes %q, want %q", query, got, want)
		}
	}
}
