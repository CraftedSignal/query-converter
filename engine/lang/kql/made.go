package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// A dot after a column the query made reads a member of it; after any other
// column it is part of the name. Which columns a step makes is what
// plan.Defines says, the rule the comparison of plans uses too.

// define records the columns that stages make.
func (r *reader) define(stages []plan.Stage) {
	for _, st := range stages {
		names, all := plan.Defines(st)
		r.madeAll = r.madeAll || all
		for _, name := range names {
			r.made[name] = true
		}
	}
}

// isMade reports whether name is a column the query made. "$left" and
// "$right" are the sides of a join, not columns.
func (r *reader) isMade(name string) bool {
	return !strings.HasPrefix(name, "$") && (r.madeAll || r.made[name])
}

// defineSource records the columns that a pipeline starts with: those made by
// the binding, or the branches, that it reads. depth bounds bindings that
// name each other.
func (r *reader) defineSource(s *plan.Source, depth int) {
	if s == nil || depth > maxDepth {
		return
	}
	for _, branch := range s.Sub {
		r.defineSource(branch.Source, depth+1)
		r.define(branch.Stages)
	}
	if s.Kind != plan.SourceLet || len(s.Names) != 1 {
		return
	}
	if let := r.lets[s.Names[0]]; let != nil && let.Table != nil {
		r.defineSource(let.Table.Source, depth+1)
		r.define(let.Table.Stages)
	}
}
