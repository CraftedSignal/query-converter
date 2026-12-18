package converter

import (
	"context"
	"fmt"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	kql "github.com/craftedsignal/kql-parser"
)

// A column name and its selectors remain separate even when native Condition
// metadata publishes both as the same flattened Field string. This is source
// identity, not a guessed target object/flattened-field schema mapping.
type fieldAccess struct {
	root      string
	rootKnown bool
	selectors []fieldSelector
}
type fieldSelector struct {
	kind, value string
	known       bool
}
type accessToken struct {
	kind int
	text string
}
type accessLexerErrors struct {
	*antlr.DefaultErrorListener
	failed bool
}

func (e *accessLexerErrors) SyntaxError(_ antlr.Recognizer, _ interface{}, _, _ int, _ string, _ antlr.RecognitionException) {
	e.failed = true
}

func kqlStageFieldAccesses(ctx context.Context, stage kql.DataflowStage) ([]fieldAccess, error) {
	// These stages own scalar expressions. Column-pattern/rename names and source
	// envelopes use different grammars; their punctuation is not property access.
	switch stage.Command {
	case "where", "sort", "order", "project", "extend", "summarize":
	default:
		return nil, nil
	}
	lexer := kql.NewKQLLexer(antlr.NewInputStream(stage.Source))
	lexer.RemoveErrorListeners()
	errs := &accessLexerErrors{DefaultErrorListener: antlr.NewDefaultErrorListener()}
	lexer.AddErrorListener(errs)
	tokens := []accessToken{}
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		token := lexer.NextToken()
		if token.GetTokenType() == antlr.TokenEOF {
			break
		}
		if token.GetChannel() == antlr.TokenDefaultChannel {
			tokens = append(tokens, accessToken{token.GetTokenType(), token.GetText()})
		}
	}
	if errs.failed {
		return nil, fmt.Errorf("The owned KQL stage's field-access tokens could not be verified.")
	}
	result := []fieldAccess{}
	seenBy := false
	for i := 1; i < len(tokens); {
		if !seenBy && tokens[i].kind == kql.KQLLexerBY && (stage.Command == "sort" || stage.Command == "order" || stage.Command == "summarize") {
			seenBy = true
			i++
			continue
		}
		access, end, ok := readKQLFieldAccess(tokens, i, 0)
		if !ok {
			i++
			continue
		}
		result = append(result, access)
		i = end
	}
	return result, nil
}
func readKQLFieldAccess(tokens []accessToken, start, depth int) (fieldAccess, int, bool) {
	if start >= len(tokens) || depth > 32 {
		return fieldAccess{}, start, false
	}
	t := tokens[start]
	access := fieldAccess{}
	i := start + 1
	switch {
	case t.kind == kql.KQLLexerQUOTED_IDENTIFIER:
		access.root, access.rootKnown = accessQuotedIdentifier(t.text)
	case t.kind == kql.KQLLexerLBRACKET:
		end, ok := accessBracketEnd(tokens, start)
		if !ok {
			return access, start, false
		}
		access.root, access.rootKnown = accessQuotedName(tokens[start+1 : end])
		i = end + 1
	case t.kind == kql.KQLLexerLPAREN:
		inner, end, ok := readKQLFieldAccess(tokens, start+1, depth+1)
		if !ok || end >= len(tokens) || tokens[end].kind != kql.KQLLexerRPAREN {
			return access, start, false
		}
		access, i = inner, end+1
	case accessIdentifier(t):
		access.root, access.rootKnown = t.text, true
	default:
		return access, start, false
	}
	for i < len(tokens) {
		dot := tokens[i].kind == kql.KQLLexerDOT
		if dot {
			i++
			if i == len(tokens) {
				return access, start, false
			}
		}
		if tokens[i].kind == kql.KQLLexerQUOTED_IDENTIFIER {
			selector := fieldSelector{kind: "computed", value: tokens[i].text}
			inner := strings.TrimSpace(tokens[i].text[1 : len(tokens[i].text)-1])
			if value, ok := parseScalar(inner, "kql"); ok {
				switch value.kind {
				case "string":
					selector = fieldSelector{"member", value.text, true}
				case "number":
					selector = fieldSelector{"index", value.text, true}
				}
			}
			access.selectors = append(access.selectors, selector)
			i++
			continue
		}
		if tokens[i].kind == kql.KQLLexerLBRACKET {
			end, ok := accessBracketEnd(tokens, i)
			if !ok {
				return access, start, false
			}
			inside := tokens[i+1 : end]
			value, known := accessQuotedName(inside)
			kind := "member"
			if !known {
				kind = "computed"
				parts := []string{}
				for _, token := range inside {
					parts = append(parts, token.text)
				}
				value = strings.Join(parts, " ")
				if len(inside) == 1 && (inside[0].kind == kql.KQLLexerINT_NUMBER || inside[0].kind == kql.KQLLexerDECIMAL_NUMBER) {
					kind, known = "index", true
				}
			}
			access.selectors = append(access.selectors, fieldSelector{kind, value, known})
			i = end + 1
			continue
		}
		if dot && (accessIdentifier(tokens[i]) || tokens[i].kind == kql.KQLLexerTRUE || tokens[i].kind == kql.KQLLexerFALSE || tokens[i].kind == kql.KQLLexerINT_NUMBER) {
			access.selectors = append(access.selectors, fieldSelector{"member", tokens[i].text, true})
			i++
			continue
		}
		if dot {
			// A source-owned dot is already proof of structured access, even if
			// this selector is outside the vocabulary modeled above. Retaining
			// that fact prevents an unknown member token becoming a flat column.
			access.selectors = append(access.selectors, fieldSelector{kind: "unmodeled", value: tokens[i].text})
			return access, i + 1, true
		}
		break
	}
	return access, i, true
}
func accessIdentifier(t accessToken) bool {
	if !fieldName.MatchString(t.text) || strings.Contains(t.text, ".") {
		return false
	}
	// This is the public native identifier rule's word vocabulary. Operators
	// such as OR/HAS are expression boundaries, not possible accessor roots.
	switch t.kind {
	case kql.KQLLexerIDENTIFIER, kql.KQLLexerWHERE, kql.KQLLexerPROJECT,
		kql.KQLLexerEXTEND, kql.KQLLexerSUMMARIZE, kql.KQLLexerSORT,
		kql.KQLLexerTOP, kql.KQLLexerTAKE, kql.KQLLexerJOIN,
		kql.KQLLexerUNION, kql.KQLLexerLOOKUP, kql.KQLLexerCOUNT,
		kql.KQLLexerDISTINCT, kql.KQLLexerSEARCH, kql.KQLLexerPARSE,
		kql.KQLLexerEVALUATE, kql.KQLLexerRENDER, kql.KQLLexerLET,
		kql.KQLLexerSET, kql.KQLLexerAS, kql.KQLLexerBY,
		kql.KQLLexerON, kql.KQLLexerWITH, kql.KQLLexerOF,
		kql.KQLLexerDEFAULT, kql.KQLLexerSTEP, kql.KQLLexerRANGE,
		kql.KQLLexerPRINT, kql.KQLLexerASC, kql.KQLLexerDESC,
		kql.KQLLexerINNER, kql.KQLLexerOUTER, kql.KQLLexerLEFT,
		kql.KQLLexerRIGHT, kql.KQLLexerTYPE_STRING, kql.KQLLexerTYPE_INT,
		kql.KQLLexerTYPE_LONG, kql.KQLLexerTYPE_BOOL, kql.KQLLexerTYPE_DATETIME,
		kql.KQLLexerTYPE_TIMESPAN, kql.KQLLexerTYPE_DYNAMIC, kql.KQLLexerTYPE_REAL,
		kql.KQLLexerTYPE_DOUBLE, kql.KQLLexerTYPE_DECIMAL, kql.KQLLexerTYPE_GUID,
		kql.KQLLexerKIND, kql.KQLLexerFROM, kql.KQLLexerTO:
		return true
	}
	return false
}
func accessQuotedIdentifier(text string) (string, bool) {
	if len(text) < 2 || text[0] != '[' || text[len(text)-1] != ']' {
		return "", false
	}
	inner := strings.TrimSpace(text[1 : len(text)-1])
	x, ok := parseScalar(inner, "kql")
	if !ok || (x.kind != "string" && x.kind != "field") {
		return "", false
	}
	return x.text, true
}
func accessBracketEnd(tokens []accessToken, start int) (int, bool) {
	depth := 0
	for i := start; i < len(tokens); i++ {
		switch tokens[i].kind {
		case kql.KQLLexerLBRACKET:
			depth++
		case kql.KQLLexerRBRACKET:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return start, false
}
func accessQuotedName(tokens []accessToken) (string, bool) {
	if len(tokens) == 0 {
		return "", false
	}
	parts := []string{}
	for _, t := range tokens {
		if t.kind != kql.KQLLexerSTRING_LITERAL {
			return "", false
		}
		parts = append(parts, t.text)
	}
	x, ok := parseScalar(strings.Join(parts, " "), "kql")
	if !ok || x.kind != "string" {
		return "", false
	}
	return x.text, true
}
func structuredFieldMappingReason(accesses []fieldAccess) string {
	for _, a := range accesses {
		if len(a.selectors) == 0 {
			continue
		}
		name := "a quoted column"
		if a.rootKnown {
			name = a.root
		}
		return fmt.Sprintf("Structured KQL field access rooted at %q requires an explicit target schema mapping.", name)
	}
	return ""
}
