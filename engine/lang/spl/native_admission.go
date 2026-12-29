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

	return plan.RejectWholeSourceSyntax(q, "statistical-option-value", timeField)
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
