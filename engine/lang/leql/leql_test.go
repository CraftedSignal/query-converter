package leql

import (
	"slices"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestRead(t *testing.T)       { langtest.Reads(t, "testdata/read.txt", Read) }
func TestCorpus(t *testing.T)     { langtest.Corpus(t, plan.LEQL, Read) }
func TestFixedPoint(t *testing.T) { langtest.FixedPoint(t, plan.LEQL, Read, Write) }

// The notes of a reading, which the plan dumps of testdata/read.txt do not show.
func TestReadNotes(t *testing.T) {
	for _, c := range []struct {
		query string
		notes []string
	}{
		// LEQL counts bytes, the plan characters.
		{`calculate(bytes)`, []string{plan.NoteFunctionNuance}},
		{`where(a=1) groupby(user) calculate(bytes)`, []string{plan.NoteFunctionNuance}},
		// No Rapid7 page shows loose over a list.
		{`where(user IN ["adm", "root"], loose)`, []string{"assumed-definition"}},
		{`where(a="x" AND user IIN ["adm"], loose)`, []string{"assumed-definition"}},
		// Documented forms carry no note.
		{`where(user=admin, loose)`, nil},
		{`where(user IN ["adm", "root"])`, nil},
		{`calculate(count)`, nil},
		// The reading of the maximum says where it comes from.
		{`groupby(a) limit(10000)`, []string{"group-limit"}},
		{`where(a=1) limit(10000)`, nil},
	} {
		var got []string
		for _, n := range Read(c.query).Notes {
			got = append(got, n.Code)
		}
		if !slices.Equal(got, c.notes) {
			t.Errorf("%s: notes %v, want %v", c.query, got, c.notes)
		}
	}
}

// LEQL's own text is written back as it was read.
func TestOwnLimit(t *testing.T) {
	for query, want := range map[string]string{
		`groupby(a) calculate(count) limit(10000)`: `groupby(a) calculate(count) limit(10000)`,
		`groupby(a) calculate(count)`:              `groupby(a) calculate(count)`,
	} {
		if got := Write(Read(query)).Text; got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
}
