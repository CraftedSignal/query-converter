package converter

import (
	"context"
	"io"
	"regexp"
	"strconv"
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

var plainKQLSource = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*\s*\|`)

// Every adapter uses the parser-owned authoritative tree, never the flattened
// Conditions slice. Metadata is checked before any filter can be emitted.
func parseSource(ctx context.Context, language, query string) parsedSource {
	switch language {
	case "eql":
		q := eql.AnalyzeQueryContext(ctx, query)
		reason := ""
		if q.Sequence != nil || len(q.Pipes) != 0 || (!q.EventCategoryAny && len(q.EventCategories) != 0) {
			reason = "Only unrestricted EQL event filters are supported; categories, sequences and pipes cannot be discarded."
		}
		return result(q.ExpressionIncomplete, q.Errors, fromEQL(q.Expression), reason)
	case "fql":
		// Classic FQL exposes synchronous input/depth budgets rather than a
		// context API. Its own budgets remain active, plus the 16 KiB preflight.
		q := fql.AnalyzeQuery(query)
		reason := ""
		if len(q.Pipes) != 0 || len(q.Searches) != 0 {
			reason = "Only classic FQL field filters are supported; pipes and free-text searches cannot be discarded."
		}
		return result(q.ExpressionIncomplete, q.Errors, fromFQL(q.Expression), reason)
	case "kql":
		q := kql.AnalyzeQueryContext(ctx, query)
		reason := ""
		if !plainKQLSource.MatchString(query) || len(q.LetStatements) != 0 || len(q.LetDeclarations) != 0 || len(q.Joins) != 0 || len(q.Aggregations) != 0 || len(q.ComputedFields) != 0 || len(q.DataSources) != 1 || !fieldName.MatchString(q.DataSources[0]) || q.Dataflow == nil || !q.Dataflow.Complete || len(q.Dataflow.Stages) == 0 {
			reason = "Only a plain KQL table followed by WHERE filters is supported; bindings, computed fields and other stages cannot be discarded."
		}
		for _, c := range q.Commands {
			if c != "where" {
				reason = "Only KQL WHERE stages are supported; pipeline operations cannot be discarded."
			}
		}
		if q.Dataflow != nil {
			for _, s := range q.Dataflow.Stages {
				if s.Command != "where" || s.Pipeline != 0 {
					reason = "Only one KQL table and its WHERE stages are supported."
				}
			}
		}
		return result(q.ExpressionIncomplete, q.Errors, fromKQL(q.Expression), reason)
	case "spl":
		q := spl.AnalyzeQueryContext(ctx, query)
		reason := ""
		if q.Dataflow == nil || !q.Dataflow.Complete || len(q.Joins) != 0 || len(q.Subsearches) != 0 || len(q.Aggregations) != 0 || len(q.ComputedFields) != 0 || len(q.FieldAliases) != 0 || len(q.Commands) == 0 {
			reason = "Only SPL WHERE filters are supported; SEARCH, transforms, subsearches and aggregations cannot be discarded."
		}
		for _, c := range q.Commands {
			if c != "where" {
				reason = "Only SPL WHERE stages are supported; SEARCH and other pipeline stages have different semantics."
			}
		}
		if q.Dataflow != nil {
			for _, s := range q.Dataflow.Stages {
				if s.Command != "where" || s.Pipeline != 0 {
					reason = "Only SPL WHERE stages are supported."
				}
			}
		}
		return result(q.ExpressionIncomplete, q.Errors, fromSPL(q.Expression), reason)
	case "leql":
		q := leql.AnalyzeQueryContext(ctx, query)
		reason := ""
		if q.Loose || q.From != nil || q.Having != nil || q.Timeslice != nil || len(q.GroupByFields) != 0 || len(q.ComputedFields) != 0 || len(q.Projections) != 0 || len(q.Sort) != 0 || len(q.LimitValues) != 0 || len(q.Joins) != 0 {
			reason = "Only strict LEQL WHERE filters are supported; FROM, loose matching, calculations and result clauses cannot be discarded."
		}
		for _, c := range q.Commands {
			if c != "where" {
				reason = "Only LEQL WHERE filters are supported; other clauses cannot be discarded."
			}
		}
		return result(q.ExpressionIncomplete, q.Errors, fromLEQL(q.Expression), reason)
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
		q := sigma.AnalyzeQueryContext(ctx, query)
		reason := ""
		if q.Timeframe != "" || len(q.Aggregations) != 0 || len(q.Commands) != 0 || len(q.GroupByFields) != 0 || len(q.Joins) != 0 || len(q.Scope) != 0 {
			reason = "Only Sigma detection filters are supported; timeframes, applicability scopes and aggregation semantics cannot be discarded."
		}
		return result(q.ExpressionIncomplete, q.Errors, fromSigma(q.Expression), reason)
	}
	return result(true, []string{"unknown language"}, nil, "")
}

func fromEQL(e *eql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.Operator != "==" || c.Negated || c.CaseInsensitive || c.IsOptional || c.Function != "" || c.ValueIsField || len(c.CoFields) != 0 || c.Lineage != "" || c.FromUntil || c.FromMissing || c.PipeStage != 0 {
			return unsupported("EQL modifiers, optional fields, negation, functions and non-equality operators are outside the portable subset.")
		}
		if c.RHS == nil {
			return unsupported("The EQL literal has no authoritative type.")
		}
		return equality(c.Field, string(c.RHS.Kind), c.RHS.Text)
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromEQL(c))
	}
	return group(string(e.Operator), children...)
}

func fromFQL(e *fql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if (c.Operator != ":" && c.Operator != "=" && c.Operator != "==") || c.Negated || c.CaseInsensitive || c.Bracketed || c.PipeStage != 0 {
			return unsupported("Only exact scalar FQL equality is supported; modifiers, lists and negation are excluded.")
		}
		if c.RHS == nil {
			return unsupported("The FQL literal has no authoritative type.")
		}
		if c.RHS.Kind == fql.OperandString && strings.ContainsAny(c.RHS.Value, "*?\\") {
			return unsupported("FQL wildcard/backslash interpretation is outside the portable literal subset.")
		}
		return equality(c.Field, string(c.RHS.Kind), c.RHS.Value)
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromFQL(c))
	}
	return group(e.Operator, children...)
}

func fromKQL(e *kql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.Operator != "==" || c.Negated || c.ValueReference != "" || c.IsComputed || c.Pipeline != 0 {
			return unsupported("Only positive exact KQL equality on original fields is supported; null, computed and case-folded behavior is excluded.")
		}
		if c.RHS == nil {
			return unsupported("The KQL literal has no authoritative type.")
		}
		return equality(c.Field, string(c.RHS.Kind), c.RHS.Value)
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromKQL(c))
	}
	return group(string(e.Operator), children...)
}

func fromSPL(e *spl.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if (c.Operator != "=" && c.Operator != "==") || c.Negated || c.Context != spl.PredicateEval || c.ValueReference != "" || c.IsComputed || c.LHS == nil || c.LHS.Kind != spl.OperandField {
			return unsupported("Only exact SPL WHERE equality is supported; SEARCH, field references and transformed fields are excluded.")
		}
		if c.RHS == nil {
			return unsupported("The SPL literal has no authoritative type.")
		}
		return equality(c.Field, string(c.RHS.Kind), c.RHS.Value)
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromSPL(c))
	}
	return group(string(e.Operator), children...)
}

func fromLEQL(e *leql.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.Operator != "=" || c.Negated || c.CaseInsensitive || c.RegexFlags != "" || c.IsComputed || c.Loose || c.PipeStage != 0 {
			return unsupported("Only strict exact LEQL equality is supported; case folding, regex, loose matching and computed fields are excluded.")
		}
		if c.RHS == nil || c.RHS.Wrapper != "" {
			return unsupported("The LEQL literal has no unwrapped authoritative type.")
		}
		return equality(c.Field, string(c.RHS.Kind), c.RHS.Value)
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromLEQL(c))
	}
	return group(string(e.Operator), children...)
}

func fromSigma(e *sigma.SemanticExpression) *filter {
	if e == nil {
		return nil
	}
	if e.Condition != nil {
		c := e.Condition
		if c.Operator != "=" || c.Negated || c.NullTest || c.ValueReference != "" || c.DatePart != "" || c.RequiresExpansion || c.Multiline || c.DotAll || c.BinaryValue != nil || c.Expansion != nil || c.IsComputed || c.PipeStage != 0 {
			return unsupported("Only exact scalar Sigma equality is supported; null, modifiers, expansion and negation are excluded.")
		}
		if c.NumberText != "" {
			return equality(c.Field, "number", sigmaInteger(c.NumberText))
		}
		if c.BoolValue != "" {
			return equality(c.Field, "bool", c.BoolValue)
		}
		if !c.CaseSensitive {
			return unsupported("Sigma strings are case-insensitive by default. Exact portable string equality requires the |cased modifier.")
		}
		if c.WildcardValue == nil {
			// With numeric/bool/null/reference/modifier leaves excluded above,
			// '=' + CaseSensitive is an exact decoded string. WildcardValue is
			// present only when required to override that scalar representation.
			return equality(c.Field, "string", c.Value)
		}
		var value strings.Builder
		for _, token := range c.WildcardValue.Tokens {
			if token.Kind != "literal" {
				return unsupported("Sigma wildcard matches cannot be translated as literal equality.")
			}
			value.WriteString(token.Value)
		}
		return equality(c.Field, "string", value.String())
	}
	children := make([]*filter, 0, len(e.Children))
	for _, c := range e.Children {
		children = append(children, fromSigma(c))
	}
	return group(string(e.Kind), children...)
}

// The Sigma parser's NumberText is a canonical JSON number that moves trailing
// zeros into an exponent (20 is 2e1). An integer gets back the base-10 text the
// other parsers give; any other form stays as it is and validateFilter refuses it.
func sigmaInteger(text string) string {
	digits, exponent, found := strings.Cut(text, "e")
	zeros, err := strconv.Atoi(exponent)
	if !found || err != nil || zeros < 1 || zeros > 16 {
		return text
	}
	return digits + strings.Repeat("0", zeros)
}
