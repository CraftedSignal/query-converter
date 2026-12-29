package sigma

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// plainText says whether s holds only characters a one-line YAML scalar can
// keep as they are.
func plainText(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\t' || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || r == 0xfeff || r >= 0xfffe && r <= 0xffff {
			return false
		}
	}
	return true
}

// quote spells s as a YAML string: single-quoted, or double-quoted with
// escapes when it holds control characters. s must be valid UTF-8.
func quote(s string) string {
	if plainText(s) && !strings.Contains(s, "\t") {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case !plainText(string(r)):
			if r <= 0xff {
				fmt.Fprintf(&b, `\x%02X`, r)
			} else {
				fmt.Fprintf(&b, `\u%04X`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var (
	plainKey     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.@\-]*(\|[a-z0-9]+)*$`)
	plainItem    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.@\-]*$`)
	reservedWord = regexp.MustCompile(`^(?i:null|true|false|yes|no|on|off|y|n)(\||$)`)
)

func key(s string) string {
	if plainKey.MatchString(s) && !reservedWord.MatchString(s) {
		return s
	}
	return quote(s)
}

func item(s string) string {
	if plainItem.MatchString(s) && !reservedWord.MatchString(s) {
		return s
	}
	return quote(s)
}

// sigmaText writes wildcard pieces as a Sigma string. A backslash is doubled
// only where the next character would otherwise be read as escaped.
func sigmaText(pieces []piece) (string, bool) {
	var raw []byte
	var literal []bool // the byte is literal text, not a wildcard
	for _, p := range pieces {
		if p.wild != 0 {
			raw, literal = append(raw, p.wild), append(literal, false)
			continue
		}
		for i := 0; i < len(p.lit); i++ {
			raw, literal = append(raw, p.lit[i]), append(literal, true)
		}
	}
	var b strings.Builder
	for i, c := range raw {
		switch {
		case !literal[i]:
		case c == '*' || c == '?':
			b.WriteByte('\\')
		case c == '\\':
			if i+1 < len(raw) && strings.IndexByte(`*?\`, raw[i+1]) >= 0 {
				b.WriteByte('\\')
			}
		}
		b.WriteByte(c)
	}
	return b.String(), utf8.ValidString(b.String())
}

var wholeNumber = regexp.MustCompile(`^-?[0-9]+$`)

// withoutZeros drops the zeros in front of a whole number: YAML 1.1 reads
// them as an octal number.
func withoutZeros(text string) string {
	digits := strings.TrimPrefix(text, "-")
	sign := text[:len(text)-len(digits)]
	if digits = strings.TrimLeft(digits, "0"); digits == "" {
		return "0"
	}
	return sign + digits
}

// yamlFloat spells a number so that YAML 1.1 reads a number: with a point, and
// a signed exponent.
func yamlFloat(text string) string {
	if yaml11Float.MatchString(text) {
		return text
	}
	mantissa, exponent := text, ""
	if at := strings.IndexAny(text, "eE"); at >= 0 {
		mantissa, exponent = text[:at], text[at:]
	}
	if !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}
	if len(exponent) > 1 && exponent[1] != '+' && exponent[1] != '-' {
		exponent = exponent[:1] + "+" + exponent[1:]
	}
	return mantissa + exponent
}
