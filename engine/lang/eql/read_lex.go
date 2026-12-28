package eql

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The lexer finds the byte range of every token. It splits the text the way
// the eql-parser module's lexer does; decoding values stays with the module.

type tokenKind int

const (
	tWord     tokenKind = iota // identifier or keyword, with a trailing ~
	tBacktick                  // `quoted name`
	tString                    // "...", '...', ?"...", """..."""
	tNumber
	tPunct
)

type token struct {
	kind       tokenKind
	text       string // exact text
	start, end int
}

type comment struct {
	span    plan.Span
	content string // without the delimiters
	block   bool
}

type lexed struct {
	toks     []token
	comments []comment
	// unterminated is set when the text ends inside a string, a quoted name
	// or a block comment.
	unterminated bool
}

var twoByte = set("==", "!=", "<=", ">=", "![", "&&", "||")

func lex(s string) lexed {
	var out lexed
	i := 0
	emit := func(kind tokenKind, start int) {
		out.toks = append(out.toks, token{kind: kind, text: s[start:i], start: start, end: i})
	}
	for i < len(s) {
		start := i
		c := s[i]
		switch {
		// A vertical tab is not white space to plan.Coverage, so it is a token
		// that some step has to own.
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f':
			i++
		case strings.HasPrefix(s[i:], "//"):
			if n := strings.IndexAny(s[i:], "\r\n"); n >= 0 {
				i += n
			} else {
				i = len(s)
			}
			out.comments = append(out.comments, comment{span: plan.Span{Start: start, End: i}, content: s[start+2 : i]})
		case strings.HasPrefix(s[i:], "/*"):
			depth := 0
			for i < len(s) {
				switch {
				case strings.HasPrefix(s[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(s[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
				if depth == 0 {
					break
				}
			}
			end := i
			if depth == 0 {
				end -= 2
			} else {
				out.unterminated = true
			}
			out.comments = append(out.comments, comment{span: plan.Span{Start: start, End: i}, content: s[start+2 : end], block: true})
		case strings.HasPrefix(s[i:], `"""`):
			if n := strings.Index(s[i+3:], `"""`); n >= 0 {
				i += 3 + n
				// Up to two further quotes belong to the content.
				for extra := 0; extra < 2 && i+3 < len(s) && s[i+3] == '"'; extra++ {
					i++
				}
				i += 3
			} else {
				i = len(s)
				out.unterminated = true
			}
			emit(tString, start)
		case c == '"' || c == '\'' || (c == '?' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\'')):
			raw := c == '?'
			if raw {
				i++
			}
			end, closed := stringEnd(s, i, raw)
			i = end
			if !closed && i == len(s) {
				out.unterminated = true
			}
			emit(tString, start)
		case c == '`':
			closed := false
			for i++; i < len(s); i++ {
				if s[i] != '`' {
					continue
				}
				if i+1 < len(s) && s[i+1] == '`' {
					i++
					continue
				}
				i++
				closed = true
				break
			}
			if !closed {
				out.unterminated = true
			}
			emit(tBacktick, start)
		case isDigit(c) || (c == '.' && i+1 < len(s) && isDigit(s[i+1])):
			i = numberEnd(s, i)
			emit(tNumber, start)
		case startsWord(s[i:]):
			if c == '@' {
				i++
			}
			for i < len(s) {
				r, size := utf8.DecodeRuneInString(s[i:])
				if !isWordRune(r) {
					break
				}
				i += size
			}
			if i < len(s) && s[i] == '~' {
				i++
			}
			emit(tWord, start)
		default:
			if i+1 < len(s) && twoByte[s[i:i+2]] {
				i += 2
			} else {
				_, size := utf8.DecodeRuneInString(s[i:])
				i += size
			}
			emit(tPunct, start)
		}
	}
	return out
}

// stringEnd returns the end of the single-line string whose quote is at i. A
// legacy raw string closes at the first quote without a backslash before it,
// else at the last escaped quote of its line.
func stringEnd(s string, i int, raw bool) (int, bool) {
	quote := s[i]
	last := -1
	for j := i + 1; j < len(s) && s[j] != '\n' && s[j] != '\r'; j++ {
		switch {
		case s[j] == '\\' && !raw:
			if j+1 < len(s) && s[j+1] != '\n' && s[j+1] != '\r' {
				j++
			}
		case s[j] == quote:
			if !raw || s[j-1] != '\\' {
				return j + 1, true
			}
			last = j
		}
	}
	if last >= 0 {
		return last + 1, true
	}
	if n := strings.IndexAny(s[i:], "\r\n"); n >= 0 {
		return i + n, false
	}
	return len(s), false
}

func numberEnd(s string, i int) int {
	if s[i] == '0' && i+1 < len(s) && strings.IndexByte("xXoObB", s[i+1]) >= 0 {
		for i += 2; i < len(s) && strings.IndexByte("0123456789abcdefABCDEF", s[i]) >= 0; i++ {
		}
		return i
	}
	dot, exp := false, false
	for ; i < len(s); i++ {
		switch c := s[i]; {
		case isDigit(c):
		case c == '.' && !dot && !exp:
			dot = true
		case (c == 'e' || c == 'E') && !exp && i+1 < len(s) && isDigit(s[i+1]):
			exp = true
		case (c == 'e' || c == 'E') && !exp && i+2 < len(s) && (s[i+1] == '+' || s[i+1] == '-') && isDigit(s[i+2]):
			exp = true
			i++
		default:
			return i
		}
	}
	return i
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordRune(r rune) bool { return r == '_' || (r >= '0' && r <= '9') || unicode.IsLetter(r) }

func startsWord(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	if r == '@' {
		next, _ := utf8.DecodeRuneInString(s[size:])
		return isWordRune(next)
	}
	return r == '_' || unicode.IsLetter(r)
}

func opens(t token) bool  { return t.text == "(" || t.text == "[" || t.text == "![" }
func closes(t token) bool { return t.text == ")" || t.text == "]" }

// matchBrackets pairs the brackets; an unpaired one gets -1.
func matchBrackets(toks []token) []int {
	out := make([]int, len(toks))
	var open []int
	for i, t := range toks {
		out[i] = -1
		switch {
		case opens(t):
			open = append(open, i)
		case closes(t) && len(open) > 0:
			from := open[len(open)-1]
			if (toks[from].text == "(") == (t.text == ")") {
				out[from] = i
				open = open[:len(open)-1]
			}
		}
	}
	return out
}

// word reports whether t is the keyword, in any letter case.
func word(t token, keyword string) bool { return t.kind == tWord && strings.EqualFold(t.text, keyword) }
