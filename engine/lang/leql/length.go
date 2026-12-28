package leql

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// LEQL has no length function. A test of the length of a value is a regular
// expression over the whole value: RE2 (Rapid7 components page, regular
// expressions), whose dot is one character and, with s, a line break too.
const (
	// maxRepeat is the most RE2 repeats in one count.
	maxRepeat = 1000
	// maxLength bounds the pattern that a longer count is written as.
	maxLength = 10 * maxRepeat
)

// The written text holds the pattern inside the anchors of a whole value.
var lengthRe = regexp.MustCompile(`^\^\(\?:\(\?s\)((?:\.\{1000\})*)\.\{(\d+)(,(\d*))?\}\)\$$`)

// lengthPattern spells "from min to max characters"; max -1 is no upper bound.
func lengthPattern(min, max int) string {
	out := "(?s)"
	for ; min > maxRepeat && (max < 0 || max == min); min, max = min-maxRepeat, shift(max) {
		out += ".{1000}"
	}
	out += ".{" + strconv.Itoa(min)
	switch {
	case max < 0:
		out += ",}"
	case max == min:
		out += "}"
	default:
		out += "," + strconv.Itoa(max) + "}"
	}
	return out
}

func shift(max int) int {
	if max < 0 {
		return max
	}
	return max - maxRepeat
}

// lengthTest returns the regular expression test that says what c says about
// the length of a field, or nil.
func lengthTest(c *plan.Cmp) *plan.Match {
	call, ok := c.L.(*plan.Call)
	if !ok || call.Fn != plan.FnLen || len(call.Args) != 1 {
		return nil
	}
	value := call.Args[0]
	if text, converted := value.(*plan.Call); converted && text.Fn == plan.FnToString && len(text.Args) == 1 {
		value = text.Args[0]
	}
	field, ok := value.(*plan.Field)
	lit, isLit := c.R.(*plan.Lit)
	if !ok || !isLit || field.Name == plan.RawName || lit.Kind != plan.Int {
		return nil
	}
	n, err := strconv.Atoi(lit.Text)
	if err != nil || n < 0 || n > maxLength {
		return nil
	}
	min, max := 0, -1
	switch c.Op {
	case plan.Eq:
		min, max = n, n
	case plan.Gt:
		min = n + 1
	case plan.Ge:
		min = n
	case plan.Lt:
		max = n - 1
	case plan.Le:
		max = n
	default:
		return nil
	}
	// No value is shorter than nothing, and RE2 cannot count a long range.
	if c.Op == plan.Lt && n == 0 || max > maxRepeat && max != min {
		return nil
	}
	return &plan.Match{Span: c.Span, Kind: plan.Regex, X: field, Full: true,
		Pattern: &plan.Lit{Span: lit.Span, Kind: plan.String, Text: lengthPattern(min, max)}}
}

// lengthOf reads the pattern that lengthTest writes back as the test of the
// length, or returns nil.
func lengthOf(m *plan.Match) *plan.Cmp {
	lit, ok := m.Pattern.(*plan.Lit)
	field, isField := m.X.(*plan.Field)
	if !ok || !isField || m.CI || m.Kind != plan.Regex {
		return nil
	}
	parts := lengthRe.FindStringSubmatch(lit.Text)
	if parts == nil {
		return nil
	}
	chunks := maxRepeat * (len(parts[1]) / len(".{1000}"))
	n, err := strconv.Atoi(parts[2])
	if err != nil || n+chunks > maxLength {
		return nil
	}
	op, bound := plan.Eq, n+chunks
	switch {
	case parts[3] == "":
	case parts[4] == "":
		op = plan.Ge
	default:
		upper, err := strconv.Atoi(parts[4])
		if err != nil || n != 0 || chunks != 0 || strings.HasPrefix(parts[4], "0") && upper != 0 {
			return nil
		}
		op, bound = plan.Le, upper
	}
	at := plan.Span{Start: m.Start, End: m.End}
	return &plan.Cmp{Span: m.Span, Op: op,
		L: &plan.Call{Span: at, Fn: plan.FnLen, Lang: plan.LEQL, Native: clWhere, Args: []plan.Expr{field}},
		R: &plan.Lit{Span: lit.Span, Kind: plan.Int, Text: strconv.Itoa(bound)}}
}
