package plan

import "strings"

// PresenceContext describes the source row before one real pipeline stage.
// Visible is a borrowed, already emitted prefix of that stage's sequential
// assignments. Every input, including Unfaithful, is read-only.
type PresenceContext struct {
	Pipeline   *Pipeline
	Before     int
	Visible    []Assign
	Unfaithful map[Stage]bool
}

// ValueFacts deliberately distinguishes source null-only presence from text
// being nonempty. The zero value means unknown, not absent.
type ValueFacts struct{ NonNull, String bool }

type valueEvidence struct {
	facts ValueFacts
	open  bool // an unconstrained scalar input, not a failed/typed computation
	// Literal origin is copied metadata for the named-fillnull proof only.
	literal      string
	literalKnown bool
}

func validPresence(at PresenceContext) bool {
	if at.Pipeline == nil || at.Before < 0 || at.Before > len(at.Pipeline.Stages) {
		return false
	}
	if len(at.Visible) == 0 {
		return true
	}
	if at.Before == len(at.Pipeline.Stages) {
		return false
	}
	x, ok := at.Pipeline.Stages[at.Before].(*Extend)
	if !ok || !x.Sequential || len(at.Visible) > len(x.Sets) {
		return false
	}
	for i, a := range at.Visible {
		if a.Name != x.Sets[i].Name || a.Span != x.Sets[i].Span || a.Value != x.Sets[i].Value {
			return false
		}
	}
	return true
}

func ValueFactsAt(at PresenceContext, value Expr) ValueFacts {
	return valueEvidenceAt(at, value).facts
}

// StringLiteralAt resolves only string literals and their assignment aliases.
// Computations may retain ValueFacts without retaining this literal origin.
func StringLiteralAt(at PresenceContext, value Expr) (string, bool) {
	ev := valueEvidenceAt(at, value)
	return ev.literal, ev.literalKnown
}

func valueEvidenceAt(at PresenceContext, value Expr) valueEvidence {
	if !validPresence(at) {
		return valueEvidence{}
	}
	switch x := value.(type) {
	case *Lit:
		if x.Kind == String {
			return valueEvidence{facts: ValueFacts{NonNull: true, String: true}, literal: x.Text, literalKnown: true}
		}
	case *Field:
		for i := len(at.Visible) - 1; i >= 0; i-- {
			a := at.Visible[i]
			if a.Name == x.Name {
				at.Visible = at.Visible[:i]
				return valueEvidenceAt(at, a.Value)
			}
			if Under(x.Name, a.Name) {
				return valueEvidence{}
			}
		}
		return scanPresence(at.Pipeline.Source, at.Pipeline.Stages, at.Before, x.Name, &at)
	case *Call:
		if x.Fn == FnLower && len(x.Args) == 1 {
			ev := valueEvidenceAt(at, x.Args[0])
			ev.literal, ev.literalKnown = "", false
			return ev
		}
	}
	return valueEvidence{}
}

type StringCollapse uint8

const (
	StringCollapseUnknown StringCollapse = iota
	StringCollapseInvariant
	StringCollapseAmbiguous
	WhatStringPresence = "string-presence"
)

// ordinaryPresencePattern reuses the already proved common ASCII grammar.
// It admits no new regex syntax and does not restrict input string data.
func ordinaryPresencePattern(pattern string) bool {
	if pattern == "^$" {
		return true
	}
	body, ok := strings.CutPrefix(pattern, "^")
	if !ok {
		body, ok = strings.CutPrefix(pattern, `\A`)
	}
	return ok && lookaheadBody(body)
}

func presenceMatch(e Expr, readback bool) (*Match, bool) {
	m, ok := e.(*Match)
	if !ok || m.Kind != Regex || m.CI || m.Full || m.Flavor != SPL && !(readback && m.Flavor == KQL) {
		return nil, false
	}
	p, ok := m.Pattern.(*Lit)
	return m, ok && p.Kind == String && ordinaryPresencePattern(p.Text)
}

// HasStringPresence reports an original ordinary-regex node. In particular,
// ordinary nodes introduced later by lookahead lowering cannot enable it.
func HasStringPresence(e Expr) bool {
	found := false
	Walk(e, func(e Expr) {
		if _, ok := presenceMatch(e, false); ok {
			found = true
		}
	})
	return found
}

func scalarStringSubject(e Expr) bool {
	switch x := e.(type) {
	case *Field:
		return true
	case *Lit:
		return x.Kind == String
	case *Call:
		return x.Fn == FnLower && len(x.Args) == 1 && scalarStringSubject(x.Args[0])
	}
	return false
}

func matchCollapse(at PresenceContext, e Expr, negative bool) StringCollapse {
	m, ok := presenceMatch(e, false)
	if !ok || !scalarStringSubject(m.X) {
		return StringCollapseUnknown
	}
	ev := valueEvidenceAt(at, m.X)
	if ev.facts.NonNull && ev.facts.String {
		return StringCollapseInvariant
	}
	if !ev.open {
		return StringCollapseUnknown
	}
	empty := m.Pattern.(*Lit).Text == "^$"
	if empty == negative {
		return StringCollapseInvariant
	}
	return StringCollapseAmbiguous
}

func sameLiteral(a, b Expr) bool {
	x, ok := a.(*Lit)
	y, yes := b.(*Lit)
	return ok && yes && x.Kind == y.Kind && x.Text == y.Text
}

// collapsedTruth evaluates only the two collapsed source states for the
// fixed ordinary scalar profile, never arbitrary values or backend behavior.
func collapsedTruth(at PresenceContext, e Expr, present bool) (bool, bool) {
	switch x := e.(type) {
	case *Lit:
		return x.Text == "true", x.Kind == Bool
	case *Match:
		m, ok := presenceMatch(x, false)
		if !ok || !scalarStringSubject(m.X) || !valueEvidenceAt(at, m.X).open {
			return false, false
		}
		return present && m.Pattern.(*Lit).Text == "^$", true
	case *IsNull:
		if !valueEvidenceAt(at, x.X).open {
			return false, false
		}
		return !present, true
	case *Not:
		value, known := collapsedTruth(at, x.X, present)
		return (!x.Strict || len(Reads(x.X)) == 0 || present) && !value, known
	case *And:
		value := true
		for _, child := range x.Items {
			v, ok := collapsedTruth(at, child, present)
			if !ok {
				return false, false
			}
			value = value && v
		}
		return value, true
	case *Or:
		value := false
		for _, child := range x.Items {
			v, ok := collapsedTruth(at, child, present)
			if !ok {
				return false, false
			}
			value = value || v
		}
		return value, true
	}
	return false, false
}

// presenceSubjectAdmitted checks the same source-domain boundary for both
// emission admission and canonical proof. Invariant results cannot make an
// operation on an excluded numeric/null or invalidated value well typed.
func presenceSubjectAdmitted(at PresenceContext, value Expr) bool {
	if !scalarStringSubject(value) {
		return false
	}
	ev := valueEvidenceAt(at, value)
	return ev.open || ev.facts.NonNull && ev.facts.String
}

// purePresencePredicate bounds simplification to the admitted, side-effect-free
// scalar predicates. Unknown calls cannot disappear merely because arms agree.
func purePresencePredicate(at PresenceContext, e Expr, readback bool) bool {
	switch x := e.(type) {
	case *Lit:
		return x.Kind == Bool
	case *Match:
		m, ok := presenceMatch(x, readback)
		return ok && presenceSubjectAdmitted(at, m.X)
	case *IsNull:
		return presenceSubjectAdmitted(at, x.X)
	case *IsEmpty:
		return readback && presenceSubjectAdmitted(at, x.X)
	case *Not:
		return purePresencePredicate(at, x.X, readback)
	case *And, *Or:
		for _, child := range Children(e) {
			if !purePresencePredicate(at, child, readback) {
				return false
			}
		}
		return true
	}
	return false
}

func collapseChoices(at PresenceContext, x *Call) StringCollapse {
	n := len(x.Args)
	if x.Fn == FnIf && n != 3 || x.Fn == FnCase && (n < 3 || n%2 == 0) {
		return StringCollapseUnknown
	}
	first := 1
	for i, a := range x.Args {
		test := x.Fn == FnIf && i == 0 || x.Fn == FnCase && i%2 == 0 && i+1 < n
		if test {
			if !purePresencePredicate(at, a, false) {
				return StringCollapseUnknown
			}
		} else if _, ok := a.(*Lit); !ok {
			return StringCollapseUnknown
		}
	}
	allSame, allInvariant := true, true
	for i := 0; i+1 < n; i += 2 {
		if x.Fn == FnIf && i > 0 {
			break
		}
		allSame = allSame && sameLiteral(x.Args[first], x.Args[i+1])
		allInvariant = allInvariant && StringCollapseAt(at, x.Args[i]) == StringCollapseInvariant
	}
	allSame = allSame && sameLiteral(x.Args[first], x.Args[n-1])
	if allSame || allInvariant {
		return StringCollapseInvariant
	}
	// There is only one unconstrained subject in this bounded proof. A
	// second field, opaque predicate or unproved computation is unknown.
	if len(Reads(x)) != 1 {
		return StringCollapseUnknown
	}
	selectValue := func(present bool) (Expr, bool) {
		if x.Fn == FnIf {
			v, ok := collapsedTruth(at, x.Args[0], present)
			if v {
				return x.Args[1], ok
			}
			return x.Args[2], ok
		}
		for i := 0; i+1 < n; i += 2 {
			v, ok := collapsedTruth(at, x.Args[i], present)
			if !ok {
				return nil, false
			}
			if v {
				return x.Args[i+1], true
			}
		}
		return x.Args[n-1], true
	}
	a, ok := selectValue(false)
	b, yes := selectValue(true)
	if !ok || !yes {
		return StringCollapseUnknown
	}
	if sameLiteral(a, b) {
		return StringCollapseInvariant
	}
	if _, ok := a.(*Lit); ok {
		if _, yes := b.(*Lit); yes {
			return StringCollapseAmbiguous
		}
	}
	return StringCollapseUnknown
}

func StringCollapseAt(at PresenceContext, value Expr) StringCollapse {
	if !validPresence(at) {
		return StringCollapseUnknown
	}
	switch x := value.(type) {
	case *Lit:
		return StringCollapseInvariant
	case *Match:
		return matchCollapse(at, x, false)
	case *IsNull:
		if valueEvidenceAt(at, x.X).open {
			return StringCollapseAmbiguous
		}
	case *Not:
		if _, ok := x.X.(*IsNull); ok {
			return StringCollapseAt(at, x.X)
		}
		if x.Strict {
			return matchCollapse(at, x.X, true)
		}
	case *And, *Or:
		if !purePresencePredicate(at, value, false) {
			return StringCollapseUnknown
		}
		items, and := Children(value), false
		_, and = x.(*And)
		allInvariant := true
		for _, item := range items {
			if lit, ok := item.(*Lit); ok && lit.Kind == Bool && (lit.Text == "true") != and {
				return StringCollapseInvariant
			}
			allInvariant = allInvariant && StringCollapseAt(at, item) == StringCollapseInvariant
		}
		if allInvariant {
			return StringCollapseInvariant
		}
		if len(Reads(value)) == 1 {
			a, ok := collapsedTruth(at, value, false)
			b, yes := collapsedTruth(at, value, true)
			if ok && yes {
				if a == b {
					return StringCollapseInvariant
				}
				return StringCollapseAmbiguous
			}
		}
	case *Call:
		if x.Fn == FnIf || x.Fn == FnCase {
			return collapseChoices(at, x)
		}
	}
	return StringCollapseUnknown
}

// LowerStringPresence owns its result and never applies parent facts inside
// an expression pipeline. Those are normalized separately by the query owner.
func LowerStringPresence(at PresenceContext, value Expr) Expr {
	if len(exprPipelines(value)) != 0 {
		return Map(value, func(e Expr) Expr { return e })
	}
	return Map(value, func(e Expr) Expr {
		n, ok := e.(*Not)
		if !ok || !n.Strict {
			return e
		}
		m, ok := presenceMatch(n.X, false)
		if !ok || !presenceSubjectAdmitted(at, m.X) {
			return e
		}
		facts := ValueFactsAt(at, m.X)
		if !facts.NonNull || !facts.String {
			return e
		}
		for _, name := range Reads(m) {
			if !ValueFactsAt(at, F(name)).NonNull {
				return e
			}
		}
		n.Strict = false
		return n
	})
}

// normalizePresence applies only the pinned bounded semantic normal forms.
// This is canonical semantic normalization, not an emitted-text rewrite.
func normalizePresence(at PresenceContext, value Expr, readback bool) Expr {
	if len(exprPipelines(value)) != 0 {
		return Map(value, func(e Expr) Expr { return e })
	}
	return Map(value, func(e Expr) Expr {
		if x, ok := e.(*Call); ok {
			if readback && x.Fn == FnToString && len(x.Args) == 1 {
				f := ValueFactsAt(at, x.Args[0])
				if f.NonNull && f.String {
					return x.Args[0]
				}
			}
			n := len(x.Args)
			if x.Fn == FnIf && n == 3 || x.Fn == FnCase && n >= 3 && n%2 == 1 {
				same := true
				for i, a := range x.Args {
					test := x.Fn == FnIf && i == 0 || x.Fn == FnCase && i%2 == 0 && i+1 < n
					if test {
						same = same && purePresencePredicate(at, a, readback)
					} else {
						same = same && sameLiteral(x.Args[1], a)
					}
				}
				if same {
					return x.Args[1]
				}
			}
		}
		if n, ok := e.(*Not); ok && n.Strict {
			if m, ok := presenceMatch(n.X, false); ok && presenceSubjectAdmitted(at, m.X) {
				f := ValueFactsAt(at, m.X)
				if f.NonNull && f.String {
					all := true
					for _, name := range Reads(m) {
						all = all && ValueFactsAt(at, F(name)).NonNull
					}
					if all {
						n.Strict = false
						return n
					}
				}
				if m.Pattern.(*Lit).Text == "^$" {
					return &Not{Span: n.Span, X: &IsEmpty{Span: m.Span, X: m.X}}
				}
			}
		}
		if readback {
			if a, ok := e.(*And); ok {
				var guards []Expr
				for _, item := range a.Items {
					if n, ok := item.(*Not); ok && !n.Strict {
						if empty, ok := n.X.(*IsEmpty); ok {
							guards = append(guards, empty.X)
						}
					}
				}
				if len(guards) > 0 {
					kept := make([]Expr, 0, len(a.Items))
					for _, item := range a.Items {
						redundant := false
						if n, ok := item.(*Not); ok && !n.Strict {
							if m, ok := presenceMatch(n.X, true); ok && m.Flavor == KQL && m.Pattern.(*Lit).Text == "^$" && presenceSubjectAdmitted(at, m.X) {
								for _, subject := range guards {
									redundant = redundant || DumpExpr(subject) == DumpExpr(m.X)
								}
							}
						}
						if !redundant {
							kept = append(kept, item)
						}
					}
					a.Items = kept
					if len(kept) == 1 {
						return kept[0]
					}
				}
			}
		}
		return e
	})
}

func NormalizeStringPresence(q *Query) *Query {
	out := Copy(q)
	pipes := Pipelines(out)
	// Map owns nested pipeline storage. Process children first so any parent
	// copy retains their own-context normalization without applying parent facts.
	for j := len(pipes) - 1; j >= 0; j-- {
		p := pipes[j]
		for i, st := range p.Stages {
			at := PresenceContext{Pipeline: p, Before: i}
			switch x := st.(type) {
			case *Filter:
				x.Cond = normalizePresence(at, x.Cond, q.Lang == KQL)
			case *Extend:
				for k := range x.Sets {
					if x.Sequential {
						at.Visible = x.Sets[:k]
					}
					x.Sets[k].Value = normalizePresence(at, x.Sets[k].Value, q.Lang == KQL)
				}
			}
		}
	}
	return out
}
