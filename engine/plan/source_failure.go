package plan

// RejectWholeSourceSyntax returns a fresh plan marking the entire source as an
// unreadable syntax failure. It discards recovered stages, notes and blocks
// from q while preserving the original language and text.
func RejectWholeSourceSyntax(q *Query, what string, timeNames ...string) *Query {
	if q == nil {
		return nil
	}
	span := Span{Start: 0, End: len(q.Text)}
	failed := &Query{
		Lang: q.Lang,
		Text: q.Text,
		Root: &Pipeline{
			Span:   span,
			Source: &Source{Kind: SourceNone},
			Stages: []Stage{&Opaque{
				Span:          span,
				Lang:          q.Lang,
				Text:          q.Text,
				Reason:        Unreadable,
				What:          what,
				SyntaxFailure: true,
			}},
		},
	}
	return Finish(failed, timeNames...)
}
