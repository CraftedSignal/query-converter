package sigma

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

// pySigma, the reference implementation, loads rules with PyYAML, which reads
// plain scalars by YAML 1.1. The patterns are the implicit resolvers of its
// yaml/resolver.py (6.0.4). Our parser reads some of them differently.
var (
	yaml11Int   = regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)
	yaml11Float = regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
)

const (
	tagInt    = "!!int"
	tagFloat  = "!!float"
	tagString = "!!str"
)

// loaded returns a value as the reference loader reads it. A number is
// respelled in decimal. The reading is noted where the text does not show it:
// a zero in front, another base, or a form that depends on the YAML version.
func (d *detector) loaded(n *yaml.Node, span plan.Span) *yaml.Node {
	// Only a plain scalar is resolved; quotes and written tags say what it is.
	if n.Style != 0 {
		return n
	}
	tag := n.ShortTag()
	if tag != tagInt && tag != tagFloat && tag != tagString {
		return n
	}
	out := *n
	note := ""
	switch {
	case yaml11Int.MatchString(n.Value):
		value, how, ok := integer11(n.Value)
		if !ok {
			return n
		}
		out.Tag, out.Value = tagInt, value
		if how != "" {
			note = "`" + n.Value + "` is read as " + how + " number " + value + ", as the Sigma reference loader (YAML 1.1) does; YAML 1.2 may read it differently. Quoted, it is text."
		}
	case yaml11Float.MatchString(n.Value):
		value, sixty, ok := float11(n.Value)
		if !ok {
			return n
		}
		out.Tag, out.Value = tagFloat, value
		if sixty {
			note = "`" + n.Value + "` is read as the base-60 number " + value + ", as the Sigma reference loader (YAML 1.1) does; YAML 1.2 reads text. Quoted, it is text."
		}
	default:
		out.Tag = tagString
		if tag != tagString {
			note = "`" + n.Value + "` is read as text, as the Sigma reference loader (YAML 1.1) does; other YAML versions may read a number."
		}
	}
	if note != "" {
		d.assume(span, note)
	}
	return &out
}

// integer11 is the value of a YAML 1.1 integer in decimal. how names the
// reading when the text does not show it.
func integer11(text string) (value, how string, ok bool) {
	digits := strings.ReplaceAll(text, "_", "")
	sign := ""
	if digits != "" && (digits[0] == '-' || digits[0] == '+') {
		if digits[0] == '-' {
			sign = "-"
		}
		digits = digits[1:]
	}
	base := 10
	switch {
	case strings.Contains(digits, ":"):
		total := int64(0)
		for _, part := range strings.Split(digits, ":") {
			v, err := strconv.ParseInt(part, 10, 64)
			if err != nil || total > (math.MaxInt64-v)/60 {
				return "", "", false
			}
			total = total*60 + v
		}
		return sign + strconv.FormatInt(total, 10), "the base-60", true
	case strings.HasPrefix(digits, "0b"):
		digits, base, how = digits[2:], 2, "the binary"
	case strings.HasPrefix(digits, "0x"):
		digits, base = digits[2:], 16
	case len(digits) > 1 && digits[0] == '0':
		base, how = 8, "the octal"
	}
	if how == "" && strings.Contains(text, "_") {
		how = "the"
	}
	v, err := strconv.ParseUint(digits, base, 64)
	if err != nil {
		return "", "", false
	}
	value = strconv.FormatUint(v, 10)
	if v != 0 {
		value = sign + value
	}
	return value, how, true
}

// float11 is the value of a YAML 1.1 float; a decimal one stays as written.
// ok is false for infinity and not-a-number.
func float11(text string) (value string, sixty, ok bool) {
	if decimalFloat.MatchString(text) {
		return text, false, true
	}
	digits := strings.ReplaceAll(text, "_", "")
	negative := strings.HasPrefix(digits, "-")
	digits = strings.TrimLeft(digits, "+-")
	total := 0.0
	for _, part := range strings.Split(digits, ":") {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
			return "", false, false
		}
		total = total*60 + v
	}
	if negative {
		total = -total
	}
	value = strconv.FormatFloat(total, 'f', -1, 64)
	if !strings.Contains(value, ".") {
		value += ".0"
	}
	return value, strings.Contains(digits, ":"), true
}
