package spl

import (
	"github.com/craftedsignal/query-converter/engine/plan"
	native "github.com/craftedsignal/spl-parser"
)

func admitNativeStatisticalOptionFailures(q *plan.Query) *plan.Query {
	if q == nil || q.Draft {
		return q
	}
	result := native.ExtractConditions(q.Text)
	if !hasStaticBooleanOptionFailure(result) {
		return q
	}

	span := plan.Span{Start: 0, End: len(q.Text)}
	failed := &plan.Query{
		Lang: q.Lang,
		Text: q.Text,
		Root: &plan.Pipeline{
			Span:   span,
			Source: &plan.Source{Kind: plan.SourceNone},
			Stages: []plan.Stage{&plan.Opaque{
				Span:          span,
				Lang:          q.Lang,
				Text:          q.Text,
				Reason:        plan.Unreadable,
				What:          "statistical-option-value",
				SyntaxFailure: true,
			}},
		},
	}
	return plan.Finish(failed, timeField)
}

func hasStaticBooleanOptionFailure(result *native.ParseResult) bool {
	if result == nil {
		return false
	}
	for _, diagnostic := range result.StatisticalOptionDiagnostics {
		if diagnostic.Kind != native.StatisticalOptionBooleanValue {
			continue
		}
		switch diagnostic.ValueSyntax {
		case native.StatisticalOptionValueFieldName,
			native.StatisticalOptionValueNumber,
			native.StatisticalOptionValueTimeSpan:
			return true
		}
	}
	for _, child := range result.Subsearches {
		if hasStaticBooleanOptionFailure(child) {
			return true
		}
	}
	return false
}
