package emit

import (
	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// StoredMember returns the field that holds a member of a text with JSON in
// an event that was stored with that text read: parse_json(f).a.b is the
// field f.a.b. A language that cannot read JSON in a query writes that field
// and says so with the note plan.NoteStoredJSON: the test matches where the
// JSON was read when the event was stored, and nowhere else. ok is false for
// any other value (a member of a column, of a computed text, of a column
// that a step of the query at hand makes or renames, an item by its number,
// a key that cannot be part of a dotted name), and nothing is noted.
func (w *Writer) StoredMember(x *plan.Index) (field *plan.Field, ok bool) {
	base, name, optional, ok := storedName(x)
	if !ok || plan.Makes(w.q, base) {
		return nil, false
	}
	said := w.Text(x.Span)
	if said == "" {
		said = "The member"
	}
	w.Note(x.Span, plan.NoteStoredJSON, "%s is written as the field %s: %s cannot read JSON text in a query, so this matches only where the JSON was read when the event was stored.", said, name, carry.Name(w.lang))
	return &plan.Field{Span: x.Span, Name: name, Optional: optional}, true
}

// storedName is the dotted name of a member, by keys that can be part of
// one, of the JSON text of one field; base is the name of that field.
func storedName(x *plan.Index) (base, name string, optional, ok bool) {
	key, isKey := plan.PathKey(x.Key)
	if !isKey {
		return "", "", false, false
	}
	switch of := x.X.(type) {
	case *plan.Index:
		base, name, optional, ok = storedName(of)
	case *plan.Call:
		if of.Fn == plan.FnParseJSON && len(of.Args) == 1 {
			if f, isField := of.Args[0].(*plan.Field); isField {
				base, name, optional, ok = f.Name, f.Name, f.Optional, true
			}
		}
	}
	if !ok {
		return "", "", false, false
	}
	return base, name + "." + key, optional, true
}
