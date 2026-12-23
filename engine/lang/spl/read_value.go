package spl

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var (
	intText   = regexp.MustCompile(`^-?[0-9]+$`)
	floatText = regexp.MustCompile(`^-?[0-9]+\.[0-9]+$`)
)

// pattern decodes a search value into wildcard tokens: * is "any
// characters", \* a literal asterisk, \\ and \" the character itself.
func pattern(s string) []plan.GlobTok {
	var out []plan.GlobTok
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, plan.GlobTok{Lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && (s[i+1] == '\\' || s[i+1] == '"' || s[i+1] == '*'):
			i++
			lit.WriteByte(s[i])
		case s[i] == '*':
			flush()
			if n := len(out); n == 0 || !out[n-1].Any {
				out = append(out, plan.GlobTok{Any: true})
			}
		default:
			lit.WriteByte(s[i])
		}
	}
	flush()
	return out
}

// shape classifies a wildcard pattern. text is the literal part for every
// kind but Glob; kind is "" for a value without wildcard.
func shape(toks []plan.GlobTok) (kind plan.MatchKind, text string) {
	n := len(toks)
	switch {
	case n == 0:
		return "", ""
	case n == 1 && !toks[0].Any:
		return "", toks[0].Lit
	case n == 2 && toks[0].Any && !toks[1].Any:
		return plan.Suffix, toks[1].Lit
	case n == 2 && !toks[0].Any && toks[1].Any:
		return plan.Prefix, toks[0].Lit
	case n == 3 && toks[0].Any && !toks[1].Any && toks[2].Any:
		return plan.Contains, toks[1].Lit
	}
	return plan.Glob, ""
}

func literal(text string, quoted bool, span plan.Span) *plan.Lit {
	kind := plan.String
	switch {
	case !quoted && intText.MatchString(text):
		kind = plan.Int
	case !quoted && floatText.MatchString(text):
		kind = plan.Float
	}
	return &plan.Lit{Span: span, Kind: kind, Text: text}
}

// valueTest is the test field=value of the search language, which ignores
// case. It is true only when the field exists.
func valueTest(field plan.Expr, raw string, quoted bool, at, span plan.Span) plan.Expr {
	toks := pattern(raw)
	if len(toks) == 1 && toks[0].Any {
		return &plan.Not{Span: span, X: &plan.IsNull{Span: span, X: field}}
	}
	kind, text := shape(toks)
	switch kind {
	case "":
		if _, err := netip.ParsePrefix(text); err == nil {
			return &plan.Match{Span: span, Kind: plan.CIDR, X: field, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: text}}
		}
		l := literal(text, quoted, at)
		return &plan.Cmp{Span: span, Op: plan.Eq, L: field, R: l, CI: l.Kind == plan.String}
	case plan.Glob:
		return &plan.Match{Span: span, Kind: plan.Glob, X: field, Glob: toks, CI: true}
	}
	return &plan.Match{Span: span, Kind: kind, X: field, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: text}, CI: true}
}

// termTest is a free-text term. SPL matches whole terms, so a wildcard at one
// end matches the start or the end of a term. nil means "every event".
func termTest(raw, written string, span plan.Span) plan.Expr {
	toks := pattern(raw)
	if len(toks) == 1 && toks[0].Any {
		return nil
	}
	kind, text := shape(toks)
	switch kind {
	case "":
		kind = plan.Term
	case plan.Prefix:
		kind = plan.TermPrefix
	case plan.Suffix:
		kind = plan.TermSuffix
	case plan.Glob:
		return &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: written, Reason: plan.NotMapped, What: "term-wildcard"}
	}
	return &plan.Match{Span: span, Kind: kind, X: &plan.AnyField{Span: span}, Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: text}, CI: true}
}
