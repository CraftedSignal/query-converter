// Package converter translates queries between Sigma, KQL, SPL, EQL, LEQL and
// FQL. Convert answers from a proven subset first and from the total
// translation (package translate) for everything else, so that every query
// gets a result and no part of it is lost.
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
// source, display (these do not).
type CarriedPart struct {
	Language string `json:"language"`
	Text     string `json:"text"`
	Reason   string `json:"reason"`
	What     string `json:"what,omitempty"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
}

// Response statuses: empty, success, warning (translated, with caveats),
// partial (translated in part; Carried lists the rest), incomplete (the
// source is still being typed), error.
//
// Fidelity grades a translation: exact, notes, partial or unread. Tier is 1
// when the proven subset answered and 2 for the total translation.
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
	Tier        int               `json:"tier,omitempty"`
}
