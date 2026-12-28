package spl

import "strings"

type tokKind int

const (
	tEOF    tokKind = iota
	tWord           // unquoted text
	tString         // "..."
	tQuoted         // '...' (expressions only)
	tMacro          // `...`
	tSub            // [...]
	tOp             // operator or punctuation
	tNumber         // expressions only
	tBad            // a string, macro or subsearch that does not end
)

type token struct {
	kind       tokKind
	text       string // as written
	start, end int
}

func (t token) is(kind tokKind, text string) bool { return t.kind == kind && t.text == text }
func (t token) op(text string) bool               { return t.is(tOp, text) }

// word reports whether t is the unquoted word w, ignoring case.
func (t token) word(w string) bool { return t.kind == tWord && strings.EqualFold(t.text, w) }

// inner is the content of a string, a quoted name, a macro or a subsearch.
func (t token) inner() string {
	if len(t.text) < 2 {
		return ""
	}
	return t.text[1 : len(t.text)-1]
}

// name is the field name a token spells.
func (t token) name() string {
	switch t.kind {
	case tString:
		return evalString(t.inner())
	case tQuoted:
		return strings.ReplaceAll(t.inner(), `\'`, "'")
	}
	return t.text
}

func isComparison(s string) bool {
	switch s {
	case "=", "==", "!=", "<", "<=", ">", ">=":
		return true
	}
	return false
}

// bracketEnd returns the offset behind the subsearch that starts at i, or to
// when it does not end.
func bracketEnd(t string, i, to int) int {
	depth := 0
	for j := i; j < to; j++ {
		switch t[j] {
		case '"':
			end := stringEnd(t, j)
			if end < 0 {
				return to
			}
			j = end - 1
		case '`':
			end := macroEnd(t, j)
			if end < 0 {
				return to
			}
			j = end - 1
		case '\\':
			j++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return to
}

// quotedToken lexes a string, macro or subsearch at i.
func quotedToken(t string, i, to int) (token, bool) {
	var kind tokKind
	var end int
	switch t[i] {
	case '"':
		kind, end = tString, stringEnd(t[:to], i)
	case '`':
		kind, end = tMacro, macroEnd(t[:to], i)
	case '[':
		kind, end = tSub, bracketEnd(t, i, to)
	default:
		return token{}, false
	}
	if end < 0 || kind == tSub && t[end-1] != ']' {
		kind, end = tBad, to
	}
	return token{kind: kind, text: t[i:end], start: i, end: end}, true
}

// lexSearch splits command arguments in search syntax: words are bounded by
// white space, parentheses, commas, quotes and comparison operators. The word
// after a comparison operator is a value and may hold operator characters.
func lexSearch(t string, from, to int) []token {
	var out []token
	value := false
	for i := from; i < to; {
		c := t[i]
		if isSpace(c) {
			i++
			continue
		}
		if tok, ok := quotedToken(t, i, to); ok {
			out, i, value = append(out, tok), tok.end, false
			continue
		}
		op := ""
		switch {
		case c == '(' || c == ')' || c == ',':
			op = t[i : i+1]
		case !value && i+1 < to && (t[i:i+2] == "!=" || t[i:i+2] == "<=" || t[i:i+2] == ">=" || t[i:i+2] == "=="):
			op = t[i : i+2]
		case !value && (c == '=' || c == '<' || c == '>'):
			op = t[i : i+1]
		}
		if op != "" {
			out = append(out, token{kind: tOp, text: op, start: i, end: i + len(op)})
			i += len(op)
			value = isComparison(op)
			continue
		}
		j := i
	word:
		for j < to {
			d := t[j]
			switch {
			case isSpace(d) || d == '(' || d == ')' || d == ',' || d == '"' || d == '`':
				break word
			case d == '\\' && j+1 < to:
				j += 2
				continue
			case !value && (d == '=' || d == '<' || d == '>'):
				break word
			case !value && d == '!' && j+1 < to && t[j+1] == '=':
				break word
			case value && d == ']':
				break word
			}
			j++
		}
		if j == i { // a lone character no rule takes
			j++
		}
		out = append(out, token{kind: tWord, text: t[i:j], start: i, end: j})
		i, value = j, false
	}
	return out
}

func isNameStart(c byte) bool {
	return c == '_' || c >= 0x80 || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
func isNameByte(c byte) bool { return isNameStart(c) || c >= '0' && c <= '9' }
func isDigit(c byte) bool    { return c >= '0' && c <= '9' }

// lexEval splits an eval or where expression. A dot between two name parts
// without white space belongs to the field name; any other dot joins strings.
func lexEval(t string, from, to int) ([]token, bool) {
	var out []token
	for i := from; i < to; {
		c := t[i]
		if isSpace(c) {
			i++
			continue
		}
		if tok, ok := quotedToken(t, i, to); ok {
			out, i = append(out, tok), tok.end
			continue
		}
		if c == '\'' {
			end := stringEnd(t[:to], i)
			if end < 0 {
				return nil, false
			}
			out, i = append(out, token{kind: tQuoted, text: t[i:end], start: i, end: end}), end
			continue
		}
		j := i + 1
		kind := tOp
		switch {
		case isNameStart(c):
			kind = tWord
			for j < to {
				if isNameByte(t[j]) {
					j++
				} else if t[j] == '.' && j+1 < to && isNameStart(t[j+1]) {
					j += 2
				} else if t[j] == '{' && j+1 < to && t[j+1] == '}' {
					j += 2
				} else {
					break
				}
			}
		case isDigit(c):
			kind = tNumber
			for j < to && (isDigit(t[j]) || t[j] == '.' && j+1 < to && isDigit(t[j+1])) {
				j++
			}
			if j < to && isNameStart(t[j]) {
				return nil, false
			}
		case i+1 < to && (t[i:i+2] == "!=" || t[i:i+2] == "<=" || t[i:i+2] == ">=" || t[i:i+2] == "=="):
			j = i + 2
		case strings.IndexByte("=<>+-*/%.,()", c) >= 0:
		default:
			return nil, false
		}
		out = append(out, token{kind: kind, text: t[i:j], start: i, end: j})
		i = j
	}
	return out, true
}

// closing returns the index of the parenthesis that closes toks[open], or -1.
func closing(toks []token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		switch {
		case toks[i].op("("):
			depth++
		case toks[i].op(")"):
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// evalString decodes the content of a quoted string of an expression: \\ and
// \" are escapes, any other backslash belongs to the value (a regex class).
func evalString(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '\\' || s[i+1] == '"') {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
