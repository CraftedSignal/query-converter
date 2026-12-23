package sigma

import "github.com/craftedsignal/query-converter/engine/plan"

// Write renders a plan in this language. Until the writer is written it
// carries the whole query.
func Write(q *plan.Query) plan.Result {
	return plan.Result{Carried: []plan.Carried{{
		Lang: q.Lang, Text: q.Text, Reason: plan.NotMapped, What: "no-writer",
		Span: plan.Span{Start: 0, End: len(q.Text)},
	}}}
}
