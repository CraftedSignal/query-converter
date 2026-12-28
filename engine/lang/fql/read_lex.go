package fql

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokenKind int

const (
	tokWord tokenKind = iota
	tokString
	tokOpenString // a string without its closing quote
	tokOperator   // : !: ~ !~ = != > >= < <=
	tokPunct      // ! + , ( ) [ ] |
	tokStray      // "//" to the end of the line: FQL has no comment syntax
	tokBad        // a character FQL text cannot hold
)

type token struct {
	kind       tokenKind
	start, end int
	text       string // the source bytes
}

const (
	strayMark = "//"
	// boundaries end a bare word, as in fql-parser.
	boundaries = " \t\r\n\f!:~=<>+,()[]|'\""
	nbsp       = '\u00a0'
	bom        = '\ufeff'
)

func isBlank(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\f' || r == nbsp
}

func isBad(r rune) bool { return !isBlank(r) && (unicode.IsSpace(r) || r == bom) }

func lex(src string) []token {
	var out []token
	for i := 0; i < len(src); {
		r, width := utf8.DecodeRuneInString(src[i:])
		if isBlank(r) {
			i += width
			continue
		}
		kind, end := tokWord, i+width
		switch c := src[i]; {
		case isBad(r):
			kind = tokBad
		case c == '\'' || c == '"':
			kind, end = lexString(src, i)
		case strings.HasPrefix(src[i:], strayMark) && atTermPosition(src, i, out):
			kind, end = tokStray, len(src)
			if n := strings.IndexAny(src[i:], "\r\n"); n >= 0 {
				end = i + n
			}
			end = i + len(strings.TrimRight(src[i:end], " \t\f"))
		case c == '!' || c == '>' || c == '<':
			kind = tokOperator
			if i+1 < len(src) && (src[i+1] == '=' || c == '!' && (src[i+1] == ':' || src[i+1] == '~')) {
				end = i + 2
			} else if c == '!' {
				kind = tokPunct
			}
		case c == ':' || c == '~' || c == '=':
			kind = tokOperator
		case strings.IndexByte("+,()[]|", c) >= 0:
			kind = tokPunct
		default:
			end = lexWord(src, i)
		}
		out = append(out, token{kind: kind, start: i, end: end, text: src[i:end]})
		i = end
	}
	return out
}

// atTermPosition reports whether a new term could start here: at the start, or
// after white space that does not follow an operator.
func atTermPosition(src string, i int, before []token) bool {
	if len(before) == 0 {
		return true
	}
	last := before[len(before)-1]
	return last.end < i && last.kind != tokOperator
}

// lexString returns the end of the quoted string that starts at i.
func lexString(src string, i int) (tokenKind, int) {
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case src[i]:
			return tokString, j + 1
		}
	}
	return tokOpenString, len(src)
}

func lexWord(src string, start int) int {
	i := start
	for i < len(src) {
		r, width := utf8.DecodeRuneInString(src[i:])
		// The "+" of an exponent (1e+5) belongs to the number.
		if src[i] == '+' && i > start+1 && (src[i-1] == 'e' || src[i-1] == 'E') && i+1 < len(src) && isDigit(src[i+1]) && intPattern.MatchString(strings.ReplaceAll(src[start:i-1], ".", "")) {
			i++
			continue
		}
		if isBad(r) || isBlank(r) || r < utf8.RuneSelf && strings.ContainsRune(boundaries, r) {
			break
		}
		i += width
	}
	return i
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
