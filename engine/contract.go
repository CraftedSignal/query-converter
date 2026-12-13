// Package converter translates a deliberately bounded, typed filter subset.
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

type Response struct {
	ID          int64             `json:"id"`
	Status      string            `json:"status"`
	Output      string            `json:"output"`
	Diagnostics []Diagnostic      `json:"diagnostics"`
	Reportable  bool              `json:"reportable"`
	Versions    map[string]string `json:"versions"`
}
