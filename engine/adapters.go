package converter

import (
	"context"
	"io"
	"strings"
	"time"

	eql "github.com/craftedsignal/eql-parser"
	fql "github.com/craftedsignal/fql-parser"
	kql "github.com/craftedsignal/kql-parser"
	leql "github.com/craftedsignal/leql-parser"
	sigma "github.com/craftedsignal/sigma-parser"
	spl "github.com/craftedsignal/spl-parser"
	"gopkg.in/yaml.v3"
)

func unsupported(reason string) *filter { return &filter{op: "unsupported", value: reason} }
func equality(field, kind, value string) *filter {
	return &filter{op: "eq", field: field, kind: kind, value: value}
}

// Every adapter uses the parser-owned authoritative tree, never the flattened
// Conditions slice. Metadata is checked before any filter can be emitted.
func parseSource(ctx context.Context, language, query string) parsedSource {
	switch language {
	case "eql":
		return sourceFromEQL(eql.AnalyzeQueryContext(ctx, query))
	case "fql":
		return sourceFromFQL(fql.AnalyzeQuery(query))
	case "kql":
		return sourceFromKQLContext(ctx, kql.AnalyzeQueryContext(ctx, query), query)
	case "spl":
		return sourceFromSPLContext(ctx, spl.AnalyzeQueryContext(ctx, query))
	case "leql":
		return sourceFromLEQL(leql.AnalyzeQueryContext(ctx, query))
	case "sigma":
		// The legacy rule API intentionally skips correlation documents. Inspect
		// the YAML envelope first so a detection+correlation file can never be
		// mistaken for an ordinary filter. Unknown file envelopes remain local.
		decoder := yaml.NewDecoder(strings.NewReader(query))
		var document, extra yaml.Node
		if err := decoder.Decode(&document); err != nil {
			return result(true, []string{"invalid YAML"}, nil, "")
		}
		if err := decoder.Decode(&extra); err != io.EOF {
			return result(true, []string{"only a single detection document is authoritative here"}, nil, "")
		}
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			return result(true, []string{"expected detection document"}, nil, "")
		}
		root := document.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			switch root.Content[i].Value {
			case "correlation", "filter", "action":
				return result(true, []string{"unsupported file envelope"}, nil, "")
			}
		}
		return sourceFromSigma(sigma.AnalyzeQueryContext(ctx, query))
	}
	return result(true, []string{"unknown language"}, nil, "")
}

// syntaxErrors runs the pinned parser of a language over a text and returns
// the errors it reports. Unlike parseSource it does not ask whether the query
// fits the first tier: a query whose conditions the parser cannot publish as
// one expression is still valid text. resource is set when the parser ran out
// of its budget or its time.
func syntaxErrors(language, text string) (errs []string, resource bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(limits.ParseTimeoutMs)*time.Millisecond)
	defer cancel()
	switch language {
	case "eql":
		errs = eql.AnalyzeQueryContext(ctx, text).Errors
	case "fql":
		errs = fql.AnalyzeQuery(text).Errors
	case "kql":
		errs = kql.AnalyzeQueryContext(ctx, text).Errors
	case "spl":
		errs = spl.AnalyzeQueryContext(ctx, text).Errors
	case "leql":
		errs = leql.AnalyzeQueryContext(ctx, text).Errors
	case "sigma":
		errs = sigmaSyntaxErrors(ctx, text)
	default:
		return []string{"unknown language"}, false
	}
	return errs, ctx.Err() != nil || result(false, errs, nil, "").resource
}

const invalidYAMLDocument = "invalid YAML document"

func sigmaSyntaxErrors(ctx context.Context, text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}

	decoder := yaml.NewDecoder(strings.NewReader(text))
	var errs []string
	decodedAny := false
	for {
		if ctx.Err() != nil {
			break
		}

		var document yaml.Node
		err := decoder.Decode(&document)
		if err == io.EOF {
			if !decodedAny && strings.TrimSpace(text) != "" && ctx.Err() == nil {
				errs = append(errs, invalidYAMLDocument)
			}
			break
		}
		if err != nil {
			errs = append(errs, invalidYAMLDocument)
			break
		}
		decodedAny = true
		if ctx.Err() != nil {
			break
		}
		if isImplicitEmptyYAMLDocument(&document) {
			continue
		}
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			errs = append(errs, invalidYAMLDocument)
			continue
		}

		root := document.Content[0]
		correlation := false
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == "correlation" {
				correlation = true
				if root.Content[i+1].Kind != yaml.MappingNode {
					errs = append(errs, "correlation is not a mapping")
				}
			}
		}
		if correlation {
			continue
		}

		query, err := yaml.Marshal(root)
		if err != nil {
			errs = append(errs, invalidYAMLDocument)
			continue
		}
		errs = append(errs, sigma.AnalyzeQueryContext(ctx, string(query)).Errors...)
	}

	return errs
}

func isImplicitEmptyYAMLDocument(document *yaml.Node) bool {
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return false
	}
	root := document.Content[0]
	return root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" && root.Value == "" && root.Style == 0 && root.Anchor == ""
}
