package fql

import (
	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// FQL has no regular expressions. One that says no more than a few wildcard
// patterns (literal text, ".*", a choice, "^" and "$") is written as those
// patterns.

const dotNote = "The \".*\" of the regular expression is written as \"*\", which may also stand for a line break."

// regex writes a match on a regular expression as wildcard tests
// (plan.RegexGlobs). One character alone has no wildcard in FQL.
func (c *condWriter) regex(x *plan.Match, name string, negated, strict bool) (*node, *emit.Cannot) {
	refused := emit.No(plan.NoEquivalent, "regex")
	globs, ci, nearly, ok := plan.RegexGlobs(x)
	if !ok {
		return nil, refused
	}
	kids := make([]*node, len(globs))
	for i, glob := range globs {
		for _, tok := range glob {
			if tok.One {
				return nil, refused
			}
		}
		one := &plan.Match{Span: x.Span, X: x.X, Kind: plan.Glob, Glob: glob, CI: x.CI || ci}
		// The null alternative is added once, around all of them.
		kid, no := c.match(one, negated, true)
		if no != nil {
			return nil, no
		}
		kids[i] = kid
	}
	if nearly {
		c.note(x.Span, plan.NoteRegexDialect, dotNote)
	}
	// None of several patterns: each negated, joined by "and".
	return c.keepMissing(group(!negated, kids...), name, negated, strict), nil
}
