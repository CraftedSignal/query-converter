package sigma

import (
	"regexp"
	"strconv"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// A rule has no length test. A regular expression that is a count of any
// characters between the two anchors, with the "s" modifier, says one.

// maxLength is the largest count a regular expression is written with: common
// engines refuse a repetition above it.
const maxLength = 1000

// Each operator has a spelling of its own, so that it reads back as it was:
//
//	>  n   ^.{n}.+$
//	>= n   ^.{n,}$
//	<  n   ^(?:.{0,n-1})$
//	<= n   ^.{0,n}$
//	=  n   ^.{n}$
var lengthSpellings = []struct {
	op            plan.CmpOp
	before, after string
	// offset is what the written count is below the number compared with.
	offset  int
	pattern *regexp.Regexp
}{
	{op: plan.Gt, before: "^.{", after: "}.+$"},
	{op: plan.Ge, before: "^.{", after: ",}$"},
	{op: plan.Lt, before: "^(?:.{0,", after: "})$", offset: 1},
	{op: plan.Le, before: "^.{0,", after: "}$"},
	{op: plan.Eq, before: "^.{", after: "}$"},
}

func init() {
	for i := range lengthSpellings {
		s := &lengthSpellings[i]
		s.pattern = regexp.MustCompile("^" + regexp.QuoteMeta(s.before) + `(\d+)` + regexp.QuoteMeta(s.after) + "$")
	}
}

// lengthRegex spells "the length of the value compares with n" as a regular
// expression, when it can.
func lengthRegex(op plan.CmpOp, n int) (string, bool) {
	for _, s := range lengthSpellings {
		if count := n - s.offset; s.op == op && count >= 0 && count <= maxLength {
			return s.before + strconv.Itoa(count) + s.after, true
		}
	}
	return "", false
}

// lengthTest reads such a regular expression back.
func lengthTest(pattern string, subject plan.Expr, span plan.Span) (plan.Expr, bool) {
	if _, field := subject.(*plan.Field); !field {
		return nil, false
	}
	for _, s := range lengthSpellings {
		m := s.pattern.FindStringSubmatch(pattern)
		if m == nil {
			continue
		}
		count, err := strconv.Atoi(m[1])
		if err != nil || count > maxLength {
			return nil, false
		}
		return &plan.Cmp{Span: span, Op: s.op,
			L: &plan.Call{Span: span, Fn: plan.FnLen, Native: "re", Lang: plan.Sigma, Args: []plan.Expr{subject}},
			R: &plan.Lit{Span: span, Kind: plan.Int, Text: strconv.Itoa(count + s.offset)}}, true
	}
	return nil, false
}
