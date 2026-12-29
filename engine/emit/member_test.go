package emit

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Ways writing a member of JSON text as a stored field can fail, each pinned
// below:
//
//  1. The member is written as the field and nothing says so: the reader of
//     the result takes a test that may match nothing for an exact one.
//  2. A member of anything but the JSON text of one field of the source is
//     written as a field (a member of a column the query made, of a computed
//     text): the name stands for something else there.
//  3. An item by its number is written as a name with a number in it.
//  4. A key that cannot be part of a dotted name (a period or a space in it)
//     is joined into one, and reads back as another path.
//  5. A value that is refused still leaves a note behind.
//  6. A member of a member loses a part of its path.
//  7. A field that may be missing loses that mark.
//  8. The JSON text is in a column that a step of the query made (computed,
//     counted, renamed, taken out of a text, one item of a list): no stored
//     field of that name holds its members. The writer cannot see this from
//     the value alone; the query at hand says it.
func TestStoredMember(t *testing.T) {
	parsed := func(x plan.Expr) plan.Expr { return &plan.Call{Fn: plan.FnParseJSON, Args: []plan.Expr{x}} }
	at := plan.Span{Start: 10, End: 30}
	member := func(of plan.Expr, key plan.Expr) *plan.Index { return &plan.Index{Span: at, X: of, Key: key} }
	number := &plan.Lit{Kind: plan.Int, Text: "0"}
	cases := []struct {
		name     string
		in       *plan.Index
		field    string
		optional bool
	}{
		{"a member of the JSON text of a field", member(parsed(plan.F("Raw")), plan.Str("b")), "Raw.b", false},
		{"a member of a member", member(member(parsed(plan.F("Raw")), plan.Str("a")), plan.Str("b")), "Raw.a.b", false},
		{"a field that may be missing", member(parsed(&plan.Field{Name: "Raw", Optional: true}), plan.Str("b")), "Raw.b", true},
		{"a member of a column, not parsed", member(plan.F("x"), plan.Str("a")), "", false},
		{"a member of the JSON text of a column the query computed", member(parsed(plan.F("j")), plan.Str("a")), "", false},
		{"a member of the JSON text of a column the query counted", member(parsed(plan.F("n")), plan.Str("a")), "", false},
		{"a member of the JSON text of a column the query renamed", member(parsed(plan.F("r")), plan.Str("a")), "", false},
		{"a member of the JSON text of the column it was renamed from", member(parsed(plan.F("raw")), plan.Str("a")), "", false},
		{"a member of the JSON text of a column taken out of a text", member(parsed(plan.F("p")), plan.Str("a")), "", false},
		{"a member of the JSON text of one item of a list", member(parsed(plan.F("l")), plan.Str("a")), "", false},
		{"a member of a member of a made column", member(member(parsed(plan.F("j")), plan.Str("a")), plan.Str("b")), "", false},
		{"a member of a field under a made column", member(parsed(plan.F("j.inner")), plan.Str("a")), "", false},
		{"a field whose name only starts like a made column", member(parsed(plan.F("jx")), plan.Str("a")), "jx.a", false},
		{"a member of a computed text", member(parsed(&plan.Call{Fn: plan.FnLower, Args: []plan.Expr{plan.F("Raw")}}), plan.Str("a")), "", false},
		{"an item by its number", member(parsed(plan.F("Raw")), number), "", false},
		{"an item of a member", member(member(parsed(plan.F("Raw")), plan.Str("a")), number), "", false},
		{"a member of an item", member(member(parsed(plan.F("Raw")), number), plan.Str("a")), "", false},
		{"a key with a period", member(parsed(plan.F("Raw")), plan.Str("a.b")), "", false},
		{"a key with a space", member(parsed(plan.F("Raw")), plan.Str("a b")), "", false},
		{"an empty key", member(parsed(plan.F("Raw")), plan.Str("")), "", false},
		{"a key that is a value of the row", member(parsed(plan.F("Raw")), plan.F("k")), "", false},
	}
	// The query at hand makes the columns j (computed), n (counted), r
	// (renamed from raw), p (taken out of a text) and l (one item of a
	// list a row); Raw and x are fields of the source.
	steps := []plan.Stage{
		&plan.Extend{Sets: []plan.Assign{{Name: "j", Value: &plan.Call{Fn: plan.FnLower, Args: []plan.Expr{plan.F("Raw")}}}}},
		&plan.Project{Mode: plan.Rename, Cols: []plan.Col{{Name: "r", From: plan.F("raw")}}},
		&plan.Extract{From: plan.F("Raw"), Names: []string{"p"}},
		&plan.Expand{Field: "l"},
		&plan.Aggregate{Keys: []plan.Key{{Name: "x"}}, Aggs: []plan.Agg{{Name: "n", Fn: plan.AggList, Args: []plan.Expr{plan.F("Raw")}}}},
	}
	for _, c := range cases {
		w := &Writer{q: &plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"T"}}, Stages: steps}}, lang: plan.LEQL}
		got, ok := w.StoredMember(c.in)
		if c.field == "" {
			if ok || got != nil || len(w.notes) != 0 {
				t.Errorf("%s: got %v, %v with %d notes, want no field and no note", c.name, got, ok, len(w.notes))
			}
			continue
		}
		if !ok || got == nil || got.Name != c.field || got.Optional != c.optional || got.Span != at {
			t.Errorf("%s: got %+v, %v, want the field %s (optional %v) at %v", c.name, got, ok, c.field, c.optional, at)
			continue
		}
		if len(w.notes) != 1 || w.notes[0].Code != plan.NoteStoredJSON || w.notes[0].Span != at {
			t.Errorf("%s: notes %+v, want one %s at %v", c.name, w.notes, plan.NoteStoredJSON, at)
		}
	}
}
