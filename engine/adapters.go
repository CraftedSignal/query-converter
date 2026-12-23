package converter

import (
	"context"
	"io"
	"strings"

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
