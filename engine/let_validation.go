package converter

import (
	"context"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	kql "github.com/craftedsignal/kql-parser"
)

// Kusto.Language's VisitLetStatement rejects duplicate local declarations.
// Only root statement boundaries count here: function-body locals have their
// own scope, and quoted literals/comments cannot create a statement boundary.
func duplicateRootKQLLet(ctx context.Context, query string) string {
	lexer := kql.NewKQLLexer(antlr.NewInputStream(query))
	lexer.RemoveErrorListeners()
	seen := map[string]bool{}
	depth, statementStart, nameNext := 0, true, false
	for ctx.Err() == nil {
		token := lexer.NextToken()
		if token.GetTokenType() == antlr.TokenEOF {
			break
		}
		if token.GetChannel() != antlr.TokenDefaultChannel {
			continue
		}
		text := token.GetText()
		if nameNext {
			nameNext = false
			name := text
			if decoded, ok := accessQuotedIdentifier(text); ok {
				name = decoded
			}
			if seen[name] {
				return name
			}
			seen[name] = true
		}
		if depth == 0 && statementStart {
			nameNext = strings.EqualFold(text, "let")
			statementStart = false
		}
		switch text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case ";":
			if depth == 0 {
				statementStart = true
			}
		}
	}
	return ""
}
