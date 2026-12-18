package converter

import (
	"fmt"
	"slices"
)

// A WHERE retains true, not unknown. Keep both true and false formulas: taking
// NOT of the true formula alone would incorrectly turn unknown into true.
// Policies describe scalar nulls; Sigma and SEARCH predicates are event matches.
func withTruthPolicy(f *filter, policy string) *filter {
	if f == nil {
		return nil
	}
	if len(f.children) == 0 {
		if f.truthPolicy == "" {
			f.truthPolicy = policy
		}
		return f
	}
	for _, child := range f.children {
		withTruthPolicy(child, policy)
	}
	return f
}

func nullFields(f *filter) []string {
	fields := []string{f.field}
	if f.kind == "field" && f.value != f.field {
		fields = append(fields, f.value)
	}
	slices.Sort(fields)
	return fields
}

// -1 is unknown. A mask records which referenced scalar fields are null.
func nullTruth(f *filter, policy string, mask int) int {
	if f.op == "isnull" {
		if mask != 0 {
			return 1
		}
		return 0
	}
	if policy == "" {
		policy = f.truthPolicy
	}
	if policy == "sigma" && f.op == "ne" {
		return 1
	} // neq is a negated event match.
	if policy == "search" || policy == "sigma" {
		return 0
	}
	if policy == "kql" && (f.op == "eq" || f.op == "ne") {
		if f.kind == "field" && mask == (1<<len(nullFields(f)))-1 {
			return -1
		}
		if f.op == "ne" {
			return 1
		}
		return 0
	}
	return -1
}

func acceptsNull(f *filter, policy string, mask int, negative bool) bool {
	v := nullTruth(f, policy, mask)
	return !negative && v == 1 || negative && v == 0
}

func nativeTruthPolicy(target string) string {
	if target == "kql" || target == "spl" || target == "sigma" {
		return target
	}
	return "scalar"
}

func nullMaskFilter(fields []string, mask int) *filter {
	parts := []*filter{}
	for i, field := range fields {
		p := &filter{op: "isnull", field: field}
		if mask&(1<<i) == 0 {
			p = group("not", p)
		}
		parts = append(parts, p)
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return group("and", parts...)
}

func lowerFilterTruth(f *filter, target string) *filter {
	if sameTruthFunction(f, f, "", nativeTruthPolicy(target)) {
		return f
	}
	return lowerTruthPolarity(f, target, false)
}

func lowerTruthPolarity(f *filter, target string, negative bool) *filter {
	if f.op == "not" {
		return lowerTruthPolarity(f.children[0], target, !negative)
	}
	if f.op == "and" || f.op == "or" {
		op := f.op
		if negative {
			if op == "and" {
				op = "or"
			} else {
				op = "and"
			}
		}
		children := make([]*filter, len(f.children))
		for i, c := range f.children {
			children[i] = lowerTruthPolarity(c, target, negative)
		}
		return group(op, children...)
	}
	base := f
	if negative {
		base = group("not", f)
	}
	if f.op == "constant" || f.op == "isnull" || f.op == "unsupported" {
		return base
	}
	fields := nullFields(f)
	for mask := 1; mask < 1<<len(fields); mask++ {
		want, native := acceptsNull(f, "", mask, negative), acceptsNull(f, nativeTruthPolicy(target), mask, negative)
		if want == native {
			continue
		}
		guard := nullMaskFilter(fields, mask)
		if want {
			base = group("or", guard, base)
		} else {
			base = group("and", group("not", guard), base)
		}
	}
	return base
}

func emitFilter(f *filter, language string) string {
	return emitPlainFilter(lowerFilterTruth(f, language), language)
}

// Reduced ordered decision diagrams compare acceptance functions, including
// explicit null guards, without assuming independent null checks are values.
// The bound is proof work, not a query leaf/depth cap; exhausting it is a local
// resource failure. Variable order groups each field's null and value tests.
type truthNode struct {
	variable  string
	low, high int
}
type truthKey struct {
	op          byte
	left, right int
}
type truthBDD struct {
	nodes  []truthNode
	unique map[truthNode]int
	memo   map[truthKey]int
	neg    map[int]int
}

func newTruthBDD() *truthBDD {
	return &truthBDD{nodes: make([]truthNode, 2), unique: map[truthNode]int{}, memo: map[truthKey]int{}, neg: map[int]int{0: 1, 1: 0}}
}
func (b *truthBDD) node(v string, low, high int) int {
	if low == high {
		return low
	}
	n := truthNode{v, low, high}
	if id, ok := b.unique[n]; ok {
		return id
	}
	if len(b.nodes) >= limits.SemanticProofNodes {
		panic(&conversionResourceError{"Null-semantics proof exceeded its bounded work budget."})
	}
	id := len(b.nodes)
	b.nodes = append(b.nodes, n)
	b.unique[n] = id
	return id
}
func (b *truthBDD) variable(v string) int { return b.node(v, 0, 1) }
func (b *truthBDD) not(x int) int {
	if n, ok := b.neg[x]; ok {
		return n
	}
	n := b.nodes[x]
	r := b.node(n.variable, b.not(n.low), b.not(n.high))
	b.neg[x] = r
	return r
}
func (b *truthBDD) apply(op byte, x, y int) int {
	if x > y {
		x, y = y, x
	}
	if op == '&' {
		if x == 0 {
			return 0
		}
		if x == 1 {
			return y
		}
		if x == y {
			return x
		}
	} else {
		if y == 1 || x == 1 {
			return 1
		}
		if x == 0 {
			return y
		}
		if x == y {
			return x
		}
	}
	k := truthKey{op, x, y}
	if r, ok := b.memo[k]; ok {
		return r
	}
	if len(b.memo) >= limits.SemanticProofNodes*8 {
		panic(&conversionResourceError{"Null-semantics proof exceeded its bounded work budget."})
	}
	xn, yn := b.nodes[x], b.nodes[y]
	v := xn.variable
	if yn.variable < v {
		v = yn.variable
	}
	xl, xh, yl, yh := x, x, y, y
	if xn.variable == v {
		xl, xh = xn.low, xn.high
	}
	if yn.variable == v {
		yl, yh = yn.low, yn.high
	}
	r := b.node(v, b.apply(op, xl, yl), b.apply(op, xh, yh))
	b.memo[k] = r
	return r
}
func (b *truthBDD) mask(fields []string, mask int) int {
	r := 1
	for i, field := range fields {
		p := b.variable(field + "\x00null")
		if mask&(1<<i) == 0 {
			p = b.not(p)
		}
		r = b.apply('&', r, p)
	}
	return r
}
func truthAtom(f *filter) (string, bool) {
	op, invert := f.op, false
	if op == "ne" {
		op, invert = "eq", true
	}
	value := f.value
	if f.kind == "number" {
		if n, ok := decimalKey(value); ok {
			value = fmt.Sprintf("%t:%s:%s", n.negative, n.coefficient, n.exponent)
		}
	}
	pattern := normalizePattern(f.pattern)
	return fmt.Sprintf("%s\x01%q:%q:%q:%q:%t:%q", f.field, op, f.kind, value, f.valueIfField(), f.ci, pattern), invert
}
func (f *filter) valueIfField() string {
	if f.kind == "field" {
		return f.value
	}
	return ""
}
func (b *truthBDD) formula(f *filter, policy string, negative bool) int {
	if f == nil {
		return 0
	}
	if f.op == "not" {
		return b.formula(f.children[0], policy, !negative)
	}
	if f.op == "and" || f.op == "or" {
		op := byte('&')
		if (f.op == "or") != negative {
			op = '|'
		}
		terms := make([]int, len(f.children))
		for i, c := range f.children {
			terms[i] = b.formula(c, policy, negative)
		}
		// A balanced reduction avoids quadratic prefix construction for a
		// long conjunction/disjunction of independently named fields.
		for len(terms) > 1 {
			next := terms[:0]
			for i := 0; i < len(terms); i += 2 {
				if i+1 == len(terms) {
					next = append(next, terms[i])
				} else {
					next = append(next, b.apply(op, terms[i], terms[i+1]))
				}
			}
			terms = next
		}
		if len(terms) == 0 {
			if op == '&' {
				return 1
			}
			return 0
		}
		return terms[0]
	}
	if f.op == "constant" {
		if (f.value == "true") != negative {
			return 1
		}
		return 0
	}
	if f.op == "isnull" {
		r := b.variable(f.field + "\x00null")
		if negative {
			return b.not(r)
		}
		return r
	}
	if f.op == "unsupported" {
		key, _ := truthAtom(f)
		r := b.variable(key)
		if negative {
			return b.not(r)
		}
		return r
	}
	f = canonicalTruthPattern(f)
	key, invert := truthAtom(f)
	value := b.variable(key)
	if invert != negative {
		value = b.not(value)
	}
	fields := nullFields(f)
	r := b.apply('&', b.mask(fields, 0), value)
	for mask := 1; mask < 1<<len(fields); mask++ {
		if acceptsNull(f, policy, mask, negative) {
			r = b.apply('|', r, b.mask(fields, mask))
		}
	}
	return r
}
func canonicalTruthPattern(f *filter) *filter {
	if f.op == "glob" {
		copy := *canonicalPattern(f.field, f.pattern, f.ci, f.stage)
		copy.truthPolicy = f.truthPolicy
		return &copy
	}
	return f
}
func sameTruthFunction(a, b *filter, ap, bp string) bool {
	// Identical typed shapes need only a linear comparison of the leaf
	// truth tables. Reserve decision-diagram work for emitted guard rewrites.
	an, bn := negationNormal(a, false), negationNormal(b, false)
	if equalFilter(an, bn) && sameTruthPolicies(an, bn, ap, bp, false) {
		return true
	}
	bdd := newTruthBDD()
	return bdd.formula(a, ap, false) == bdd.formula(b, bp, false)
}

func sameTruthPolicies(a, b *filter, ap, bp string, negative bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.op == "not" {
		return sameTruthPolicies(a.children[0], b.children[0], ap, bp, !negative)
	}
	if len(a.children) > 0 {
		for i, c := range a.children {
			if !sameTruthPolicies(c, b.children[i], ap, bp, negative) {
				return false
			}
		}
		return true
	}
	if a.op == "constant" || a.op == "isnull" || a.op == "unsupported" {
		return true
	}
	for mask := 1; mask < 1<<len(nullFields(a)); mask++ {
		if acceptsNull(a, ap, mask, negative) != acceptsNull(b, bp, mask, negative) {
			return false
		}
	}
	return true
}

// Kept local for tests and diagnostics, never transmitted or persisted.
func truthHasPolicy(f *filter) bool {
	if f == nil {
		return false
	}
	if f.truthPolicy != "" {
		return true
	}
	return slices.ContainsFunc(f.children, truthHasPolicy)
}
