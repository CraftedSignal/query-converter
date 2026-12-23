package converter

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/antlr4-go/antlr/v4"
	kql "github.com/craftedsignal/kql-parser"
)

// A physical source is a complete literal entity name, never the final segment
// of a qualified expression. KQL's native pipeline retains that authored
// envelope even when DataSources contains only its last segment.
func kqlPhysicalSourceName(ctx context.Context, source string) (string, bool) {
	source = strings.TrimSpace(source)
	if ctx.Err() != nil || source == "" || len(source) > SourceByteLimit("kql") || !utf8.ValidString(source) {
		return "", false
	}
	lexer := kql.NewKQLLexer(antlr.NewInputStream(source))
	lexer.RemoveErrorListeners()
	errs := &accessLexerErrors{DefaultErrorListener: antlr.NewDefaultErrorListener()}
	lexer.AddErrorListener(errs)
	token := lexer.NextToken()
	if token.GetText() != source || token.GetChannel() != antlr.TokenDefaultChannel {
		return "", false
	}
	name := source
	if token.GetTokenType() == kql.KQLLexerQUOTED_IDENTIFIER {
		var ok bool
		name, ok = accessQuotedIdentifier(source)
		if !ok {
			return "", false
		}
	} else if token.GetTokenType() != kql.KQLLexerIDENTIFIER || !plainTableName.MatchString(source) {
		return "", false
	}
	if lexer.NextToken().GetTokenType() != antlr.TokenEOF || errs.failed || ctx.Err() != nil || name == "" || utf8.RuneCountInString(name) > 1024 {
		return "", false
	}
	for _, r := range name {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == ' ' || r == '.' || r == '-') {
			return "", false
		}
	}
	return name, true
}

func kqlLinearSourceName(ctx context.Context, q *kql.SemanticQuery, query string) (string, bool) {
	prefix, _, _ := strings.Cut(query, "|")
	prefix = strings.TrimSpace(prefix)
	name, ok := kqlPhysicalSourceName(ctx, prefix)
	if !ok || len(q.Pipelines) != 1 || q.Pipelines[0].Parent != -1 || q.Pipelines[0].Operator != "" || strings.TrimSpace(q.Pipelines[0].Source) != prefix || len(q.DataSources) != 1 || q.DataSources[0] != name || len(q.DataSourcePatterns) != 0 {
		return "", false
	}
	return name, true
}

func physicalSourceMapKey(scope selector, name string) string {
	// SPL index lookup is ASCII case-insensitive; KQL table names are sensitive.
	// Source display text remains authored, and ordinary UNION stages remain bags.
	if scope.kind == "spl" && literalIndexName.MatchString(name) {
		name = strings.ToLower(name)
	}
	return scope.kind + "\x00" + name
}

func distinctSPLSourceNames(names []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if !seen[key] {
			seen[key] = true
			result = append(result, name)
		}
	}
	return result
}
