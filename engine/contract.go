// Package converter translates queries between Sigma, KQL, SPL, EQL, LEQL and
// FQL. Convert answers with the total translation (package translate), so
// that every query gets a result and no part of it is lost: what the target
// cannot say is kept as text at its place, with the reason. The older proven
// subset is still reachable for measuring (ConvertWith with ProvenFirst).
package converter

type Request struct {
	ID     int64  `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Query  string `json:"query"`
}

type Diagnostic struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
}

// Note is one assumption made where the query text cannot settle the meaning.
// Start and End are byte offsets into the source query.
type Note struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
}

// CarriedPart is one part of the source that is kept as text because the
// target language cannot say it. Reason is one of no-equivalent, not-mapped,
// unreadable, external (these make the result partial), metadata, comment,
// source, display, no-effect, time-range (these do not).
//
// Start and End are byte offsets into the source query. Lossy says that the
// part makes the result partial, and Why is the sentence that explains the
// reason. Place says where the part stands in the output, nil when it is not
// in it: the text of LEQL and FQL holds no carried parts (Response.Beside
// has them).
type CarriedPart struct {
	Language string `json:"language"`
	Text     string `json:"text"`
	Reason   string `json:"reason"`
	What     string `json:"what,omitempty"`
	Lossy    bool   `json:"lossy,omitempty"`
	Why      string `json:"why,omitempty"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Place    *Place `json:"place,omitempty"`
}

// Place is a range of the output, in byte offsets.
type Place struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Response statuses: empty, success, warning (translated, with caveats),
// incomplete (the source is still being typed), error (invalid input or no
// complete translation). A partial fidelity is returned as an error without
// target output; Carried lists the untranslated source parts.
//
// Fidelity grades a translation: exact, notes, partial or unread. Tier is 2
// for the total translation, which answers Convert, and 1 where the proven
// subset answered a ConvertWith(request, ProvenFirst).
type Response struct {
	ID          int64             `json:"id"`
	Status      string            `json:"status"`
	Output      string            `json:"output"`
	Diagnostics []Diagnostic      `json:"diagnostics"`
	Reportable  bool              `json:"reportable"`
	Versions    map[string]string `json:"versions"`
	Fidelity    string            `json:"fidelity,omitempty"`
	Notes       []Note            `json:"notes,omitempty"`
	Carried     []CarriedPart     `json:"carried,omitempty"`
	// Beside is the text of the carried parts for a target whose own text
	// cannot hold them (LEQL, FQL): what belongs beside the output.
	Beside string `json:"beside,omitempty"`
	Tier   int    `json:"tier,omitempty"`
}
