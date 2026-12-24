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
	tagBool   = "!!bool"
	tagInt    = "!!int"
	tagFloat  = "!!float"
	tagString = "!!str"
	tagNull   = "!!null"
)

var (
	yaml11Bool = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	yaml11True = map[string]bool{"yes": true, "true": true, "on": true}
	// A date, or a date and time.
	yaml11Date = regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?)$`)
)

// loaded returns a value as the reference loader hands it to pySigma, and
// pySigma takes it: an implicit resolver of PyYAML decides what a plain
// scalar is, and each modifier takes values of one type. A number is
// respelled in decimal. A reading the text does not show is noted, and so is a
// value the reference refuses, which stays the text as written.
func (d *detector) loaded(spec fieldSpec, n *yaml.Node, span plan.Span) *yaml.Node {
	out, note := resolved(n)
	if refused, text := spec.refuses(out); refused != "" {
		note = "`" + n.Value + "` " + refused + ": the reference loader rejects the rule. "
		if text {
			out = &yaml.Node{Kind: yaml.ScalarNode, Tag: tagString, Value: n.Value, Style: n.Style}
			note += "It is read as text."
		} else {
			note += "It is kept as text."
		}
	}
	if note != "" {
		d.assume(span, note)
	}
	return out
}

// resolved returns a scalar with the type and value PyYAML gives it, and the
// note of a reading the text does not show.
func resolved(n *yaml.Node) (*yaml.Node, string) {
	// Only a plain scalar is resolved; quotes and written tags say what it is.
	if n.Style != 0 {
		return n, ""
	}
	out := *n
	const loader = " as the Sigma reference loader (YAML 1.1) does"
	text := func(note string) (*yaml.Node, string) {
		out.Tag = tagString
		return &out, note
	}
	switch {
	case yaml11Bool.MatchString(n.Value):
		value := strconv.FormatBool(yaml11True[strings.ToLower(n.Value)])
		out.Tag, out.Value = tagBool, value
		if !strings.EqualFold(n.Value, value) {
			return &out, "`" + n.Value + "` is read as the boolean " + value + "," + loader + "; YAML 1.2 reads text. Quoted, it is text."
		}
		return &out, ""
	case yaml11Int.MatchString(n.Value):
		value, how, ok := integer11(n.Value)
		if !ok {
			return n, ""
		}
		out.Tag, out.Value = tagInt, value
		if how != "" {
			return &out, "`" + n.Value + "` is read as " + how + " number " + value + "," + loader + "; YAML 1.2 may read it differently. Quoted, it is text."
		}
		return &out, ""
	case yaml11Float.MatchString(n.Value):
		value, sixty, ok := float11(n.Value)
		if !ok {
			return n, ""
		}
		out.Tag, out.Value = tagFloat, value
		if sixty {
			return &out, "`" + n.Value + "` is read as the base-60 number " + value + "," + loader + "; YAML 1.2 reads text. Quoted, it is text."
		}
		return &out, ""
	case yaml11Date.MatchString(n.Value):
		return text("`" + n.Value + "` is a date to the Sigma reference loader (YAML 1.1), which rejects the rule: quoted, it is text. It is read as text.")
	case n.Value == "<<" || n.Value == "=":
		return text("`" + n.Value + "` has no value for the Sigma reference loader (YAML 1.1), which rejects the rule: quoted, it is text. It is read as text.")
	case n.ShortTag() == tagInt || n.ShortTag() == tagFloat:
		return text("`" + n.Value + "` is read as text," + loader + "; other YAML versions may read a number.")
	case n.ShortTag() == tagNull:
		return n, ""
	}
	return text("")
}

// refuses says why pySigma does not take a value of this type here, and
// whether the entry then takes the text instead. It follows the types of the
// modify() signatures of pySigma's modifiers.
func (spec fieldSpec) refuses(n *yaml.Node) (why string, text bool) {
	tag := n.ShortTag()
	named := map[string]string{tagBool: "a boolean", tagInt: "a number", tagFloat: "a number", tagString: "text"}[tag]
	number := tag == tagInt || tag == tagFloat
	switch {
	case named == "":
		// A missing value: the tests say what they can do with it.
		return "", false
	case spec.kind == kindExists:
		if tag != tagBool {
			return "is " + named + ", and `exists` takes a boolean", false
		}
	case spec.kind == kindCompare:
		if !number {
			return "is " + named + ", and a comparison takes a number", false
		}
	case spec.kind != kindString || len(spec.steps) > 0 || spec.cased || spec.expand:
		if tag != tagString {
			return "is " + named + " to the Sigma reference loader, and the modifiers here take text", true
		}
	case spec.field == "" && tag == tagBool:
		return "is a boolean to the Sigma reference loader, which takes none without a field", true
	}
	return "", false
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

// loadsFalse says whether the reference loader reads the value of a key of the
// mapping as false.
func loadsFalse(mapping *yaml.Node, key string) bool {
	m := resolve(mapping)
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			value, _ := resolved(resolve(m.Content[i+1]))
			return value.ShortTag() == tagBool && value.Value == "false"
		}
	}
	return false
}
