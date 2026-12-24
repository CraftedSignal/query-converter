package spl

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func itoa(n int) string { return strconv.Itoa(n) }

var (
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// bareColumn is a field name that a command argument takes without quotes.
	bareColumn = regexp.MustCompile(`^[A-Za-z_@*][A-Za-z0-9_.*@{}]*$`)
	bareSearch = regexp.MustCompile(`^[A-Za-z_@][A-Za-z0-9_.@{}:\-]*$`)
	bareTerm   = regexp.MustCompile(`^\*?[A-Za-z0-9_]+\*?$`)
)

// keywords cannot stand bare where a name or a term is expected.
var keywords = map[string]bool{
	"AND": true, "OR": true, "NOT": true, "XOR": true, "IN": true, "AS": true, "BY": true, "LIKE": true,
	"as": true, "by": true, "search": true, "sortby": true, "where": true, "over": true, "from": true,
}

// quote writes a string of an eval or where expression, and of any argument
// the reader decodes the same way.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// spelledName is how SPL calls a field the plan names.
func spelledName(name string) string {
	if name == plan.TimeName {
		return timeField
	}
	return name
}

// column writes a field name as a command argument.
func column(name string) string {
	name = spelledName(name)
	// The pinned SPL parser does not read a name that starts with the wildcard.
	if bareColumn.MatchString(name) && !keywords[name] && (name == "*" || !strings.HasPrefix(name, "*")) {
		return name
	}
	return quote(name)
}

// word writes an option value.
func word(s string) string {
	if identifier.MatchString(s) && !keywords[s] {
		return s
	}
	return quote(s)
}

// reference writes a field name inside an expression.
func reference(name string) string {
	name = spelledName(name)
	if identifier.MatchString(name) && !keywords[strings.ToUpper(name)] {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", `\'`) + "'"
}

// wildcard escapes literal text of a search value.
var wildcard = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `*`, `\*`)

// searchValue writes the wildcard tokens of a search value, without quotes.
// ok is false for a single-character wildcard, which a search cannot say.
func searchValue(toks []plan.GlobTok) (string, bool) {
	var b strings.Builder
	for _, t := range toks {
		switch {
		case t.One:
			return "", false
		case t.Any:
			if !strings.HasSuffix(b.String(), "*") || strings.HasSuffix(b.String(), `\*`) {
				b.WriteByte('*')
			}
		default:
			b.WriteString(wildcard.Replace(t.Lit))
		}
	}
	return b.String(), true
}

// tokens gives the wildcard form of a string test.
func tokens(m *plan.Match) ([]plan.GlobTok, bool) {
	if m.Kind == plan.Glob {
		return m.Glob, true
	}
	lit, ok := m.Pattern.(*plan.Lit)
	// A test of text for a number looks for its digits.
	if !ok || lit.Kind != plan.String && !number(lit) {
		return nil, false
	}
	any, text := plan.GlobTok{Any: true}, plan.GlobTok{Lit: lit.Text}
	switch m.Kind {
	case plan.Contains:
		return []plan.GlobTok{any, text, any}, true
	case plan.Prefix:
		return []plan.GlobTok{text, any}, true
	case plan.Suffix:
		return []plan.GlobTok{any, text}, true
	}
	return nil, false
}

func number(l *plan.Lit) bool {
	return l.Kind == plan.Int && intText.MatchString(l.Text) || l.Kind == plan.Float && floatText.MatchString(l.Text)
}

var spanParts = regexp.MustCompile(`^[0-9]+(ms|s|m|h|d|w)?$`)

// spanOf writes the size of a time or number bucket.
func spanOf(e plan.Expr) (string, bool) {
	l, ok := e.(*plan.Lit)
	if !ok || l.Kind != plan.Duration && l.Kind != plan.Int || !spanParts.MatchString(l.Text) || strings.Trim(l.Text, "0smhdwy") == "" {
		return "", false
	}
	return l.Text, true
}
