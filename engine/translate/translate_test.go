package translate

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Ways the driver's own duties can fail. Those that show in the translated
// text are pinned by hand-written classes in ../testdata/equivalents.txt
// (named here); the others below.
//
//  1. A result without text is graded exact: nothing is translated and
//     nothing is reported as lost.
//  2. The same note is listed more than once.
//  3. A carried data source is put back over a real source
//     (data-source-carried-and-put-back, data-source-not-put-back-over-a-real-source).
//  4. A carried time range is read again as something it was not, or stays a
//     comment where the target has words for it
//     (time-window-read-back-and-written-natively,
//     time-window-that-names-a-binding-stays-carried).
//  5. A time range that was read again but cannot be written is carried as
//     the comment it was read from
//     (time-window-the-target-cannot-write-stays-carried).
//  6. The note that points at a carried time range is missing, or is there
//     without one (the notes= flags of the time-window classes).

func TestNoTextIsNotExact(t *testing.T) {
	cases := []struct{ source, target, query string }{
		{plan.KQL, plan.Sigma, "Source"},
		{plan.KQL, plan.LEQL, "Source"},
		{plan.KQL, plan.FQL, "Source"},
		{plan.SPL, plan.Sigma, "search index=YOUR_INDEX"},
		// Everything the query says is a time range: nothing is left to write.
		{plan.KQL, plan.Sigma, "Source\n| where Timestamp > ago(1d)"},
		{plan.KQL, plan.LEQL, "Source\n| where Timestamp > ago(1d)"},
	}
	for _, c := range cases {
		out := Translate(c.source, c.target, c.query, nil)
		if out.Text != "" {
			continue // the language has words for "every event"
		}
		lossy := 0
		for _, part := range out.Carried {
			if part.Reason.Lossy() && part.Text == c.query {
				lossy++
			}
		}
		if out.Fidelity != Partial || lossy != 1 || out.SelfCheck != "" {
			t.Errorf("%s -> %s of %q: no text, graded %s with %d lossy part(s) that hold the query (self-check %q); want partial with one",
				c.source, c.target, c.query, out.Fidelity, lossy, out.SelfCheck)
		}
	}
}

func TestNotesAreListedOnce(t *testing.T) {
	at := plan.Span{Start: 3, End: 9}
	notes := []plan.Note{
		plan.Notef(at, "missing-values", "Rows without User are kept."),
		plan.Notef(plan.Span{}, "time-range", "Set the time range."),
		plan.Notef(at, "missing-values", "Rows without User are kept."),
		plan.Notef(plan.Span{Start: 20, End: 26}, "missing-values", "Rows without User are kept."),
		plan.Notef(at, "missing-values", "Rows without Host are kept."),
		plan.Notef(plan.Span{}, "time-range", "Set the time range."),
	}
	got := once(notes)
	want := []plan.Note{notes[0], notes[1], notes[3], notes[4]}
	if len(got) != len(want) {
		t.Fatalf("%d notes left, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("note %d is %+v, want %+v", i, got[i], want[i])
		}
	}
}
