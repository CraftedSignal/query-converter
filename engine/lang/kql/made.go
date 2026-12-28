package kql

import (
	"maps"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// A dot after a column the query made reads a member of it; after any other
// column it is part of the name. Which columns a step makes is what
// plan.Defines says, the rule the comparison of plans uses too.

// madeColumns are the columns made up to an "as" step.
type madeColumns struct {
	names map[string]bool
	all   bool
}

// define records the columns that stages make.
func (r *reader) define(stages []plan.Stage) {
	for _, st := range stages {
		if name, ok := asName(st); ok {
			// "as" passes the columns on under a name.
			r.named[name] = madeColumns{maps.Clone(r.made), r.madeAll}
		}
		names, all := plan.Defines(st)
		if _, join := st.(*plan.Join); join {
			// The columns a join adds are those of its right side, which
			// stepColumns records; a dotted name after it is still a path.
			all = false
		}
		r.madeAll = r.madeAll || all
		for _, name := range names {
			r.made[name] = true
		}
		// The names a step makes, and those it drops or renames away: a
		// grouping and a keep list say which columns there are, which
		// plan.Defines does not.
		r.stepColumns(st, r.made, 0)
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
	for _, name := range s.Names {
		under := r.named[name]
		r.madeAll = r.madeAll || under.all
		maps.Copy(r.made, under.names)
	}
	// The columns the source itself has: rows written in the query, a table
	// kept as text, a binding, the inputs of a union.
	r.sourceColumns(s, r.made, 0)
	if s.Kind != plan.SourceLet || len(s.Names) != 1 {
		return
	}
	if let := r.lets[s.Names[0]]; let != nil && let.Table != nil {
		r.defineSource(let.Table.Source, depth+1)
		r.define(let.Table.Stages)
	}
}
