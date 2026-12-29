package sigma

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	if spec.kind == kindRegex {
		out, note = pattern(n, out, note)
	} else if refused, text := spec.refuses(out); refused != "" {
		note = "`" + n.Value + "` " + refused + ": the reference loader rejects the rule. "
		if text {
			out = asText(n)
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

func asText(n *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tagString, Value: n.Value, Style: n.Style}
}

// pattern is the regular expression pySigma makes of a value under "re": it
// takes str() of whatever the loader hands it. out and note are the resolved
// value and the note of its reading.
func pattern(n, out *yaml.Node, note string) (*yaml.Node, string) {
	// Text, and what the loader rejects, is the pattern as written.
	if out.ShortTag() == tagString && !yaml11Date.MatchString(n.Value) {
		return out, note
	}
	text, ok := pythonString(out)
	switch {
	case !ok:
		return out, note
	case text == n.Value && out.ShortTag() != tagNull:
		return asText(n), ""
	}
	made := asText(n)
	made.Value = text
	return made, "`" + n.Value + "` is not text to the Sigma reference loader (YAML 1.1): pySigma uses `" + text + "` as the regular expression. Quoted, it is the text."
}

// pythonString is str() of the value Python holds for a resolved scalar.
func pythonString(n *yaml.Node) (string, bool) {
	switch n.ShortTag() {
	case tagBool:
		if n.Value == "true" {
			return "True", true
		}
		return "False", true
	case tagNull:
		return "None", true
	case tagInt:
		return n.Value, true
	case tagFloat:
		return pythonFloat(n.Value)
	}
	return dateString(n.Value)
}

// pythonFloat is repr() of a float: the shortest digits that give it back,
// with an exponent below 1e-4 and from 1e16.
func pythonFloat(value string) (string, bool) {
	switch strings.TrimLeft(strings.ToLower(value), "+-") {
	case ".nan":
		return "nan", true
	case ".inf":
		if strings.HasPrefix(value, "-") {
			return "-inf", true
		}
		return "inf", true
	}
	f, err := strconv.ParseFloat(value, 64)
	if err != nil && !math.IsInf(f, 0) {
		return "", false
	}
	switch abs := math.Abs(f); {
	case math.IsInf(f, 0):
		return strings.ToLower(strings.TrimPrefix(strconv.FormatFloat(f, 'f', -1, 64), "+")), true
	case abs != 0 && (abs < 1e-4 || abs >= 1e16):
		return strconv.FormatFloat(f, 'e', -1, 64), true
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text, true
}

var dateParts = regexp.MustCompile(`^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})(?:(?:[Tt]|[ \t]+)([0-9]{1,2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]*))?(?:[ \t]*(?:(Z)|([-+])([0-9]{1,2})(?::([0-9]{2}))?))?)?$`)

// dateString is str() of the datetime.date or datetime.datetime PyYAML makes
// of a timestamp. ok is false for a day or a time that does not exist.
func dateString(value string) (string, bool) {
	m := dateParts.FindStringSubmatch(value)
	if m == nil {
		return "", false
	}
	num := func(i int) int {
		v, _ := strconv.Atoi(m[i])
		return v
	}
	day := time.Date(num(1), time.Month(num(2)), num(3), num(4), num(5), num(6), 0, time.UTC)
	if num(1) == 0 || day.Year() != num(1) || int(day.Month()) != num(2) || day.Day() != num(3) || day.Hour() != num(4) || day.Minute() != num(5) || day.Second() != num(6) {
		return "", false
	}
	if m[4] == "" {
		return day.Format(time.DateOnly), true
	}
	out := day.Format(time.DateTime)
	if fraction := (m[7] + "000000")[:6]; fraction != "000000" {
		out += "." + fraction
	}
	switch {
	case m[8] != "":
		out += "+00:00"
	case m[9] != "":
		hours, minutes := num(10), num(11)
		sign := m[9]
		if hours == 0 && minutes == 0 {
			sign = "+"
		}
		total := hours*60 + minutes
		if total >= 24*60 {
			return "", false
		}
		out += fmt.Sprintf("%s%02d:%02d", sign, total/60, total%60)
	}
	return out, true
}

// tagged returns a scalar with a written tag as PyYAML constructs it, and the
// note of a tag it rejects the rule for.
func tagged(n *yaml.Node) (*yaml.Node, string) {
	out := *n
	out.Style = 0
	switch n.ShortTag() {
	case tagString:
		return n, ""
	case tagNull:
		return &out, ""
	case tagBool:
		// bool_values[value.lower()]: any case.
		if word := strings.ToLower(n.Value); yaml11Bool.MatchString(word) {
			out.Value = strconv.FormatBool(yaml11True[word])
			return &out, ""
		}
	case tagInt:
		if value, _, ok := integer11(n.Value); ok {
			out.Value = value
			return &out, ""
		}
	case tagFloat:
		if value, _, ok := float11(n.Value); ok {
			out.Value = value
			return &out, ""
		}
		if _, ok := pythonFloat(n.Value); ok {
			return &out, ""
		}
	}
	return asText(n), "`" + n.Value + "` has the tag " + n.ShortTag() + ", with which the Sigma reference loader rejects the rule. It is read as text."
}

// resolved returns a scalar with the type and value PyYAML gives it, and the
// note of a reading the text does not show.
func resolved(n *yaml.Node) (*yaml.Node, string) {
	// A written tag says what the value is, quotes say it is text, and only a
	// plain scalar is resolved.
	if n.Style&yaml.TaggedStyle != 0 {
		return tagged(n)
	}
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
		// A missing value stands for a field alone; elsewhere the rule is
		// rejected.
		if tag == tagNull && (spec.kind != kindString || len(spec.steps) > 0 || spec.cased || spec.expand || spec.field == "") {
			return "is a missing value, and pySigma takes none here", false
		}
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

// keywordEntry names an entry whose key is null: pySigma reads it as a keyword
// search. No YAML text is this name.
const keywordEntry = "\x00keywords"

// loadedKeys reads each field name of a search as the reference loader does.
// A null key is a keyword search. One that is not text otherwise makes pySigma
// reject the rule, and stays the name as written.
func (d *detector) loadedKeys(entries []entry) []entry {
	for i := range entries {
		switch d.loadedKey(entries[i].key, entries[i].span, "field name") {
		case tagNull:
			entries[i].name = keywordEntry
		}
	}
	return entries
}

// loadedKey notes a key the reference loader does not read as text and returns
// its tag.
func (r *reader) loadedKey(key *yaml.Node, span plan.Span, what string) string {
	if key.ShortTag() == "!!merge" {
		return tagString
	}
	out, _ := resolved(key)
	tag := out.ShortTag()
	switch {
	case tag == tagNull:
		r.assume(span, "`"+key.Value+"` as a "+what+" is null to the Sigma reference loader: what stands under it is searched for in any field.")
	case tag != tagString || key.Style == 0 && (key.Value == "=" || yaml11Date.MatchString(key.Value)):
		r.assume(span, "`"+key.Value+"` as a "+what+" is not text to the Sigma reference loader (YAML 1.1), which rejects the rule. It is read as the name written.")
	}
	return tag
}

// keywords reads the values under a null key.
func (d *detector) keywords(e entry) plan.Truth {
	n := resolve(e.value)
	nodes, spans := []*yaml.Node{n}, []plan.Span{e.span}
	if n.Kind == yaml.SequenceNode {
		if len(n.Content) == 0 {
			return d.kept(e.span, plan.Unreadable, whatEmptyList)
		}
		nodes, spans = n.Content, d.items(n, e.span)
	}
	return d.values(fieldSpec{}, nodes, spans, e.span)
}
