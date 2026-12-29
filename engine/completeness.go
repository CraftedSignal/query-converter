package converter

import (
	"context"

	sigma "github.com/craftedsignal/sigma-parser"
)

type completenessParse func(context.Context, string, string) parsedSource

// parseCompletenessContext shares the existing parse deadline between the
// first-tier check and the Sigma file check. The first-tier result remains
// authoritative for success, resource refusal and source contradictions.
func parseCompletenessContext(ctx context.Context, language, query string, primary, sigmaFallback completenessParse) parsedSource {
	if ctx.Err() != nil {
		return parsedSource{resource: true}
	}
	parsed := primary(ctx, language, query)
	if ctx.Err() != nil {
		parsed.complete = false
		parsed.resource = true
		return parsed
	}
	if parsed.resource {
		parsed.complete = false
		return parsed
	}
	if parsed.invalid != "" || parsed.complete || language != "sigma" {
		return parsed
	}
	parsed = sigmaFallback(ctx, language, query)
	if ctx.Err() != nil {
		parsed.complete = false
		parsed.resource = true
	}
	if parsed.resource {
		parsed.complete = false
	}
	return parsed
}

// parseSigmaFileCompleteness checks the entire native file without treating
// the reader's ability to translate a correlation as evidence of completeness.
func parseSigmaFileCompleteness(ctx context.Context, _ string, query string) parsedSource {
	file := sigma.ExtractFileContext(ctx, query)
	if file == nil {
		return result(true, []string{"missing Sigma file result"}, nil, "")
	}
	if len(file.Errors) != 0 {
		return result(false, file.Errors, nil, "")
	}
	if len(file.Correlations) == 0 {
		return result(true, nil, nil, "")
	}
	rules := file.DetectionRules()
	if len(rules) == 0 {
		return result(true, nil, nil, "")
	}
	for _, rule := range rules {
		if rule == nil || rule.ExpressionIncomplete {
			return result(true, nil, nil, "")
		}
	}
	return result(false, nil, nil, "")
}
