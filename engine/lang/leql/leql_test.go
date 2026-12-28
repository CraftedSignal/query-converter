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
		{`where(a=1) groupby(user) calculate(bytes) limit(5)`, []string{plan.NoteFunctionNuance, "assumed-definition"}},
		// No Rapid7 page shows loose over a list.
		{`where(user IN ["adm", "root"], loose)`, []string{"assumed-definition"}},
		{`where(a="x" AND user IIN ["adm"], loose)`, []string{"assumed-definition"}},
		// Documented forms carry no note.
		{`where(user=admin, loose)`, nil},
		{`where(user IN ["adm", "root"])`, nil},
		{`calculate(count)`, nil},
		// Without limit() the query asks for no number of groups: the 40 that
		// Rapid7 lists are said in a note, for one key or several.
		{`groupby(a)`, []string{plan.NoteGroupLimit}},
		{`groupby(a) calculate(sum:b)`, []string{plan.NoteGroupLimit}},
		{`groupby(a) calculate(sum:b) sort(desc)`, []string{plan.NoteGroupLimit}},
		{`groupby(a, b)`, []string{plan.NoteGroupLimit}},
		// A written limit() cuts an order, stated for calculate(count) only.
		{`groupby(a) limit(5)`, nil},
		{`groupby(a) calculate(sum:b) limit(5)`, []string{"assumed-definition"}},
		{`groupby(a) calculate(sum:b) sort(desc) limit(5)`, nil},
		// (a time slice has its own note).
		{`calculate(count) timeslice(1h)`, []string{"assumed-definition"}},
		// Over one key the number is one of rows; over several keys it is one
		// per key, and the most of them is all groups.
		{`groupby(a) limit(10000)`, []string{plan.NoteGroupLimit}},
		{`groupby(a, b) limit(10000)`, []string{plan.NoteGroupLimit}},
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
		`where(a=1) limit(5)`:                         `where(a = 1) limit(5)`,
		`groupby(a) calculate(count) limit(10000)`:    `groupby(a) calculate(count) limit(10000)`,
		`groupby(a) calculate(count)`:                 `groupby(a) calculate(count)`,
		`groupby(a, b) calculate(count)`:              `groupby(a, b) calculate(count)`,
		`groupby(a) limit(5)`:                         `groupby(a) calculate(count) limit(5)`,
		`groupby(a) calculate(sum:b) limit(5)`:        `groupby(a) calculate(sum:b) limit(5)`,
		`groupby(a, b) calculate(count) limit(10000)`: `groupby(a, b) calculate(count) limit(10000)`,
	} {
		if got := Write(Read(query)).Text; got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
}
