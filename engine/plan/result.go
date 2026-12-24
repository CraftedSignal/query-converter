package plan

import "fmt"

// Result is what a writer returns. A writer never fails: what its language
// cannot say comes back in Carried.
type Result struct {
	// Text is the query in the target language, without the partial-result
	// header (the driver adds it). It is "" when nothing can be said natively.
	// For KQL, SPL, EQL and Sigma the carried parts are also inside Text, as
	// carriers at the place they belong (package carry).
	Text string
	// Carried lists every part that is not native target syntax, in source
	// order: steps, metadata, comments, data-source selectors.
	Carried []Carried
	Notes   []Note
}

// Carried is one part of the source kept as text.
type Carried struct {
	Lang   string
	Text   string
	Reason Reason
	What   string
	Span   Span
}

// Holds reports whether the carried text includes the source text of span.
func (c Carried) Holds(span Span) bool {
	return !span.Empty() && c.Span.Start <= span.Start && span.End <= c.Span.End
}

// CarriedOf makes the Carried entry for an opaque node.
func CarriedOf(o *Opaque) Carried {
	return Carried{Lang: o.Lang, Text: o.Text, Reason: o.Reason, What: o.What, Span: o.Span}
}

// Note is one assumption the writer made where the query text cannot settle
// the meaning. Codes in use:
//
//	missing-values      rows in which a field is missing may be kept or dropped differently
//	term-match          a whole-term test was written as a substring test, or the reverse
//	case-sensitivity    the target cannot match the source's letter-case rule here
//	regex-dialect       the regular expression uses syntax the target dialect may read differently
//	row-order           which rows a step keeps depends on an order that the query does not fix or the result does not keep
//	result-limit        the target caps this step (SPL subsearch, sort and list limits)
//	approximate-distinct the distinct count is an estimate in one language and exact in the other
//	assignment-order    values assigned in one step may see each other differently
//	multi-value         a multi-value field is compared differently
//	time-format         a time format or time zone rule differs
//	assumed-definition  a well-known macro or function was read by its published definition
//	function-nuance     a function differs in a named detail (rounding, indexing base, null result)
//	missing-condition   only some conditions of a filter are translated; the whole step is carried beside them
//	not-query-text      text around the query that is not in the query language was kept as a comment
//	not-checked         the result is larger than the independent syntax checker's limit
//	time-range          a test on the time of the event is kept beside the query: set it as the search's time range
//	repaired-input      the reader corrected a character that cannot be meant (typographic quotes)
//	event-text          a value is read from the text of the event, written as the field _raw: replace it with the column that holds that text
type Note struct {
	Code    string
	Message string
	Span    Span
}

// The note codes that shared code itself writes or reads. A difference a
// note declares is left out when a translation is compared with its source
// (Loose).
const (
	NoteMissingValues    = "missing-values"
	NoteTermMatch        = "term-match"
	NoteCaseSensitivity  = "case-sensitivity"
	NoteRowOrder         = "row-order"
	NoteAssignmentOrder  = "assignment-order"
	NoteMissingCondition = "missing-condition"
	NoteRegexDialect     = "regex-dialect"
	NoteColumnName       = "column-name"
	NoteTimeFormat       = "time-format"
	NoteTimeRange        = "time-range"
	NoteNotChecked       = "not-checked"
	NoteEventText        = "event-text"
	NoteFunctionNuance   = "function-nuance"
	NoteFlatLists        = "flat-lists"
	// NoteResultShape: the columns or the order of the result that the source
	// sets at its end are not set in the target, which returns the matching
	// events as they are. The step is kept as text (reason Display).
	NoteResultShape = "result-shape"
	// NoteStoredJSON: a member of a text that holds JSON is written as the
	// field of that name in the stored event (parse_json(f).k as f.k),
	// because the target cannot read JSON in a query. The result is the
	// same where the JSON was read when the event was stored.
	NoteStoredJSON = "stored-json"
	// NoteGroupCount: the result lists the values of the keys of a grouping
	// together with the number of their rows, which the source did not ask
	// for: the target cannot list them without a calculation.
	NoteGroupCount = "group-count"
	// NoteGroupLimit: the target lists no more than MostGroups groups, where
	// the source lists every group or more of them.
	NoteGroupLimit = "group-limit"
	// NoteListOrder: the result holds the rows the source asks for and lists
	// them in another order, because the target lists what it keeps in an
	// order of its own (EQL tail lists the latest events oldest first).
	NoteListOrder = "list-order"
	// NoteNotConfirmed: the result, read back by the target's own reader, did
	// not compare as the same query as the source. It is never graded exact.
	NoteNotConfirmed = "not-confirmed"
	// NoteSequenceMatching: a sequence of events written with the target's
	// own way of matching events in order (Kusto scan, Splunk transaction).
	// The same sequences are found; which of several events that match one
	// step in a row is listed, and the form of a result row, are the target's.
	NoteSequenceMatching = "sequence-matching"
)

// Notef builds a note.
func Notef(span Span, code, format string, args ...any) Note {
	return Note{Code: code, Message: fmt.Sprintf(format, args...), Span: span}
}

// Lossy reports whether any carried part makes the result partial.
func (r Result) Lossy() bool {
	for _, c := range r.Carried {
		if c.Reason.Lossy() {
			return true
		}
	}
	return false
}
