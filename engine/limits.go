package converter

import (
	"context"
	_ "embed"
	"encoding/json"
	"time"
)

//go:embed limits.json
var limitsJSON []byte

type resourceLimits struct {
	SourceBytes             map[string]int `json:"sourceBytes"`
	ParseTimeoutMs          int            `json:"parseTimeoutMs"`
	ConversionTimeoutMs     int            `json:"conversionTimeoutMs"`
	InitializationTimeoutMs int            `json:"initializationTimeoutMs"`
	MaxSourceBytes          int            `json:"maxSourceBytes"`
	MaxJSONBytes            int            `json:"maxJSONBytes"`
	SemanticProofNodes      int            `json:"semanticProofNodes"`
	DiagnosticMessageBytes  int            `json:"diagnosticMessageBytes"`
}

var limits = func() resourceLimits {
	var result resourceLimits
	if err := json.Unmarshal(limitsJSON, &result); err != nil {
		panic(err)
	}
	return result
}()

// SourceByteLimit exposes the real selected parser's input budget to callers.
func SourceByteLimit(language string) int { return limits.SourceBytes[language] }

// DiagnosticMessageByteLimit exposes the byte limit of a report diagnostic
// message, shared by the server and the page.
func DiagnosticMessageByteLimit() int { return limits.DiagnosticMessageBytes }

func parseWithTimeout(language, query string) parsedSource {
	return withParseTimeout(func(ctx context.Context) parsedSource {
		return parseSource(ctx, language, query)
	})
}

func withParseTimeout(parse func(context.Context) parsedSource) parsedSource {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(limits.ParseTimeoutMs)*time.Millisecond)
	defer cancel()
	parsed := parse(ctx)
	if ctx.Err() != nil {
		parsed.complete = false
		parsed.resource = true
	}
	return parsed
}
