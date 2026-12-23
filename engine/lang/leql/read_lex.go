package leql

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind int

const (
	tWord   tokKind = iota // bare word; text has bare escapes decoded
	tString                // quoted; text is the content, verbatim
	tTriple                // triple quoted; text is the content, verbatim
	tRegex                 // text is the pattern as written, flags beside it
	tVar                   // ${name}
	tExists                // key/ ; text is the key
	tOp                    // = == != !== =~ !~ < <= > >= !
	tPunct                 // ( ) [ ] , :
	tBad                   // a character LEQL does not have here
	tOpen                  // a string, regex or variable the text ends inside
)

type token struct {
	kind       tokKind
	text       string
	flags      string // regex flags
	start, end int
	space      bool // white space before the token
}

func (t token) is(punct string) bool { return t.kind == tPunct && t.text == punct }

// word reports whether t is the bare word w, in any letter case.
func (t token) word(w string) bool { return t.kind == tWord && strings.EqualFold(t.text, w) }

var (
	ipv4Word = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)
	maskTail = regexp.MustCompile(`^/\d+`)
)

const (
	spaces      = " \t\r\n\f"
	tripleDq    = `"""`
	tripleSq    = `'''`
	regexFlags  = "imsxU"
	wordSymbols = "_-.*+#@"
)

func lex(s string) []token {
	var out []token
	space := false
	for i := 0; i < len(s); {
		c := s[i]
		if strings.IndexByte(spaces, c) >= 0 {
			space = true
			i++
			continue
		}
		t := token{start: i, space: space}
		space = false
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, tripleDq), strings.HasPrefix(rest, tripleSq):
			if n := strings.Index(rest[3:], rest[:3]); n >= 0 {
				t.kind, t.text, t.end = tTriple, rest[3:3+n], i+n+6
			} else {
				t.kind, t.text, t.end = tOpen, rest, len(s)
			}
		case c == '"' || c == '\'':
			t.kind, t.end = tOpen, len(s)
			j := 1
			for j < len(rest) && rest[j] != c && rest[j] != '\n' && rest[j] != '\r' {
				if rest[j] == '\\' {
					j++
				}
				j++
			}
			switch {
			case j >= len(rest):
			case rest[j] == c:
				t.kind, t.text, t.end = tString, rest[1:j], i+j+1
			default: // a line break inside a string
				t.kind, t.end = tBad, i+j
			}
		case strings.HasPrefix(rest, "//"):
			t.kind, t.end = tBad, i+2
		case c == '/':
			t.kind, t.end = tOpen, len(s)
			j := 1
			for j < len(rest) && rest[j] != '/' {
				if rest[j] == '\\' {
					j++
				}
				j++
			}
			if j < len(rest) {
				t.kind, t.text = tRegex, rest[1:j]
				k := j + 1
				for k < len(rest) && strings.IndexByte(regexFlags, rest[k]) >= 0 {
					k++
				}
				t.flags, t.end = rest[j+1:k], i+k
			}
		case strings.HasPrefix(rest, "${"):
			if n := strings.IndexByte(rest, '}'); n >= 0 {
				t.kind, t.end = tVar, i+n+1
			} else {
				t.kind, t.end = tOpen, len(s)
			}
		case strings.IndexByte("()[],:", c) >= 0:
			t.kind, t.end = tPunct, i+1
		case strings.IndexByte("=!<>", c) >= 0:
			t.kind, t.end = tOp, i+1
			for _, op := range []string{"!==", "==", "=~", "!=", "!~", "<=", ">="} {
				if strings.HasPrefix(rest, op) {
					t.end = i + len(op)
					break
				}
			}
		default:
			t = lexWord(s, i, t)
		}
		if t.text == "" && (t.kind == tOp || t.kind == tPunct || t.kind == tVar || t.kind == tBad || t.kind == tOpen) {
			t.text = s[t.start:t.end]
		}
		out = append(out, t)
		i = t.end
	}
	return out
}

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune(wordSymbols, r)
}

// lexWord reads a bare word. A word with a bare escape (C\:\\x) may also hold
// colons; otherwise a colon separates a calculation from its key.
func lexWord(s string, i int, t token) token {
	var b strings.Builder
	escaped, colon, colonAt := false, -1, 0
	j := i
	for j < len(s) {
		r, size := utf8.DecodeRuneInString(s[j:])
		if r == '\\' && j+1 < len(s) {
			next, n := utf8.DecodeRuneInString(s[j+1:])
			if !unicode.IsLetter(next) && !unicode.IsDigit(next) && next != '\r' && next != '\n' {
				escaped = true
				b.WriteRune(next)
				j += 1 + n
				continue
			}
		}
		if r == ':' {
			if colon < 0 {
				colon, colonAt = j, b.Len()
			}
		} else if !wordRune(r) || r == '#' && j > i && !escaped {
			break
		}
		b.WriteString(s[j : j+size])
		j += size
	}
	text := b.String()
	if colon >= 0 && !escaped {
		j, text = colon, text[:colonAt]
	}
	if j == i {
		_, size := utf8.DecodeRuneInString(s[i:])
		t.kind, t.end = tBad, i+size
		return t
	}
	t.kind, t.text, t.end = tWord, text, j
	if j < len(s) && s[j] == '/' {
		if ipv4Word.MatchString(text) {
			if mask := maskTail.FindString(s[j:]); mask != "" {
				t.text, t.end = text+mask, j+len(mask)
				return t
			}
		}
		if keyBoundary(s[j+1:]) {
			t.kind, t.end = tExists, j+1
		}
	}
	return t
}

// keyBoundary reports whether "key/" just before rest is a presence test and
// not the start of a regular expression.
func keyBoundary(rest string) bool {
	rest = strings.TrimLeft(rest, spaces)
	if rest == "" || rest[0] == ')' || rest[0] == ',' {
		return true
	}
	for _, w := range []string{"and", "or"} {
		if len(rest) > len(w) && strings.EqualFold(rest[:len(w)], w) && strings.IndexByte(spaces+"(", rest[len(w)]) >= 0 {
			return true
		}
	}
	return false
}
