package leql

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Names of constructs LEQL cannot say, as README R6 names them.
const (
	whatJoin       = "join"
	whatUnion      = "union"
	whatLookup     = "lookup"
	whatExpand     = "expand"
	whatSequence   = "sequence"
	whatDedup      = "dedup"
	whatExtend     = "extend"
	whatExtract    = "extract"
	whatProject    = "project"
	whatRename     = "rename"
	whatAggregate  = "aggregate"
	whatAfterAgg   = "filter-after-aggregate"
	whatAfterCols  = "filter-after-select"
	whatAfterLimit = "filter-after-limit"
)

// absent are constructs of other languages that LEQL has no clause for.
var absent = map[string]bool{
	"transaction": true, whatJoin: true, whatUnion: true, "append": true, "appendcols": true, whatLookup: true,
	whatExpand: true, "mvexpand": true, "mv-expand": true, "mv-apply": true, "makemv": true, "eval": true,
	whatExtend: true, whatRename: true, "project-rename": true, "project-away": true, "project-reorder": true,
	"rex": true, "parse": true, whatExtract: true, "fillnull": true, "eventstats": true, "streamstats": true,
	whatSequence: true, whatDedup: true, "rest": true, "subsearch": true, "rows": true,
}

func declare(_, what string) plan.Reason {
	if absent[what] {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}

// Write renders a plan as one line of LEQL.
func Write(q *plan.Query) plan.Result {
	shape := emit.Shape{Lang: plan.LEQL, Accept: accept, Render: render, Declare: declare}
	out := emit.WriteShape(shape, q)
	if aliased := selected(q); aliased != nil {
		if other := emit.WriteShape(shape, aliased); asGood(other, out, aliased) {
			return other
		}
	}
	return out
}

// shape is what the taken steps have used up.
type shape struct {
	agg                  *plan.Aggregate
	cols                 *plan.Project
	having, sort, limits bool
	plain                bool // the limit keeps the first rows
	timed                bool // the rows are in the order of their time
	newest               bool // that order has the latest first
}

// reorders reports a sort by time of the entries that a limit chose by their
// time: the same entries, listed in another order. LEQL cannot say that second
// order.
func (s shape) reorders(st *plan.Sort) bool {
	return s.agg == nil && s.limits && s.timed && byTime(st.Keys)
}

// latestFirst reports an order by time with the latest entry first.
func latestFirst(keys []plan.SortKey) bool { return byTime(keys) && keys[0].Desc }

func shapeOf(taken [][]plan.Stage) shape {
	var s shape
	for _, group := range taken {
		for _, st := range group {
			s.take(st)
		}
	}
	return s
}

func (s *shape) take(st plan.Stage) {
	switch st := st.(type) {
	case *plan.Aggregate:
		s.agg = st
	case *plan.Project:
		s.cols = st
	case *plan.Filter:
		s.having = s.having || s.agg != nil
	case *plan.Sort:
		// After a second order the first rows are no longer the ones a limit
		// kept.
		s.plain = s.plain && !s.reorders(st)
		s.sort, s.timed, s.newest = true, byTime(st.Keys), latestFirst(st.Keys)
	case *plan.Limit:
		s.limits, s.plain = true, !st.Tail
		s.sort = s.sort || st.Tail
	case *plan.Top:
		s.sort, s.limits, s.plain, s.timed, s.newest = true, true, true, byTime(st.Keys), latestFirst(st.Keys)
	}
}

func refuse(what string) *emit.Cannot { return emit.No(plan.NoEquivalent, what) }

// accept takes a source step when each of its stages still has a free place
// in select where groupby calculate having sort limit.
func accept(group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
	s := shapeOf(taken)
	for i, st := range group {
		extracted := i > 0 && isExtract(group[i-1])
		if no := s.fits(st, extracted, i+1 < len(group)); no != nil {
			return no
		}
		s.take(st)
	}
	return nil
}

func isExtract(st plan.Stage) bool {
	_, ok := st.(*plan.Extract)
	return ok
}

// fits checks one stage. extracted says that captures stand before it, more
// that further stages of its step follow.
func (s shape) fits(st plan.Stage, extracted, more bool) *emit.Cannot {
	switch st := st.(type) {
	case *plan.Extract:
		// Only captures that a following filter makes; render checks them.
		if !more {
			return refuse(whatExtract)
		}
		return nil
	case *plan.Opaque:
		return nil
	case *plan.Filter:
		switch {
		case s.agg != nil && (extracted || s.having || s.sort || s.limits || timeKey(s.agg) != nil):
			return refuse(whatAfterAgg)
		case s.agg != nil:
			return nil
		case s.limits:
			return refuse(whatAfterLimit)
		case s.cols != nil && !passes(s.cols, st.Cond):
			return refuse(whatAfterCols)
		}
		return nil
	case *plan.Project:
		switch {
		case st.Mode == plan.Rename:
			return refuse(whatRename)
		case st.Mode != plan.Keep:
			return refuse(whatProject)
		case s.agg != nil || s.cols != nil:
			return refuse(whatProject)
		}
		return nil
	case *plan.Aggregate:
		switch {
		case s.agg != nil || s.limits:
			return refuse(whatAggregate)
		case s.cols != nil:
			return refuse("select-with-groupby")
		}
		return nil
	case *plan.Sort:
		if s.reorders(st) {
			return nil
		}
		if s.agg == nil && !byTime(st.Keys) || s.sort || s.limits {
			return refuse("sort")
		}
		return nil
	case *plan.Top:
		// The first rows of the first rows, in the same time order, are the
		// smaller number of them.
		if s.agg == nil && s.plain && s.timed && byTime(st.Keys) && s.newest == latestFirst(st.Keys) {
			return nil
		}
		if s.agg == nil && !byTime(st.Keys) || s.sort || s.limits {
			return refuse("top")
		}
		return nil
	case *plan.Limit:
		// A second limit keeps fewer of the same rows; anything else after a
		// limit would not.
		if s.limits && (st.Tail || !s.plain) {
			return refuse("limit")
		}
		return nil
	case *plan.Extend:
		return refuse(whatExtend)
	case *plan.Join:
		return refuse(whatJoin)
	case *plan.Union:
		return refuse(whatUnion)
	case *plan.Lookup:
		return refuse(whatLookup)
	case *plan.Expand:
		return refuse(whatExpand)
	case *plan.Sequence:
		return refuse(whatSequence)
	case *plan.Dedup:
		return refuse(whatDedup)
	}
	return emit.No(plan.NotMapped, "step")
}

// passes reports whether every field cond reads goes through the keep list
// unchanged, so that testing before the selection means the same.
func passes(cols *plan.Project, cond plan.Expr) bool {
	for _, name := range plan.Reads(cond) {
		if !slices.ContainsFunc(cols.Cols, func(c plan.Col) bool { return c.Name == name && c.From == nil && !c.Glob }) {
			return false
		}
	}
	return true
}

// limitsAt reports a limit step with that text.
func limitsAt(stages []plan.Stage, span plan.Span) bool {
	return slices.ContainsFunc(stages, func(st plan.Stage) bool {
		_, ok := st.(*plan.Limit)
		return ok && st.Pos() == span
	})
}

// clauses collects the text of each clause, in the order LEQL writes them.
type clauses struct {
	selects, where, group, calculate, having, sort, limit, rest, timeslice []string
}

func render(q *plan.Query, taken [][]plan.Stage, _ []plan.Carried, w *emit.Writer) (string, int, *emit.Cannot) {
	out := &writer{q: q, w: w}
	var c clauses
	var conds []condition
	for i, group := range taken {
		var no *emit.Cannot
		var extracts []plan.Stage
		for _, stage := range group {
			if isExtract(stage) {
				extracts = append(extracts, stage)
				continue
			}
			switch st := stage.(type) {
			case *plan.Opaque:
				switch st.What {
				case clSelect:
					c.selects = append(c.selects, st.Text)
				case clWhere, wrapLoose, whatCapture:
					c.where = append(c.where, st.Text)
				default:
					c.rest = append(c.rest, st.Text)
				}
			case *plan.Filter:
				if out.agg != nil {
					var text string
					if text, no = out.having(st); no == nil {
						c.having = append(c.having, "having("+text+")")
					}
					break
				}
				if no = out.captured(extracts, st); no != nil {
					break
				}
				var items []condition
				if items, no = out.filter(st); no == nil {
					conds = append(conds, items...)
				}
			case *plan.Project:
				var text string
				if !filtered(taken) {
					// The pinned parser and the first tier take select() only
					// beside where().
					no = refuse("select-without-where")
				} else if text, no = out.selection(st); no == nil {
					c.selects = append(c.selects, text)
				}
			case *plan.Aggregate:
				no = out.aggregate(st, &c)
			case *plan.Sort:
				if len(c.limit) > 0 && out.agg == nil && byTime(st.Keys) && len(c.sort) > 0 {
					out.w.Note(st.Span, plan.NoteListOrder, "LEQL lists the entries it keeps in the order they were chosen in; the source orders them by time again.")
					break
				}
				// The order the reader added for a limit() is LEQL's own.
				if out.q.Lang == plan.LEQL && out.agg != nil && limitsAt(q.Root.Stages, st.Span) {
					break
				}
				var text string
				if text, no = out.sorting(st.Span, st.Keys); no == nil && text != "" {
					c.sort = append(c.sort, text)
				}
			case *plan.Limit:
				var order, text string
				if st.Tail {
					order, no = out.tail()
				}
				if no != nil {
					break
				}
				if text, no = out.limit(smaller(st.N, c.limit)); no == nil {
					if order != "" {
						c.sort = append(c.sort, order)
						out.w.Note(st.Span, plan.NoteListOrder, "LEQL lists the last entries newest or oldest first as its sort() says, not in the source's order.")
					}
					c.limit = []string{text}
				}
			case *plan.Top:
				var order, first string
				if order, no = out.sorting(st.Span, st.Keys); no == nil {
					if first, no = out.limit(smaller(st.N, c.limit)); no == nil {
						// LEQL's own limit() already keeps the latest entries.
						own := out.q.Lang == plan.LEQL && out.agg == nil && latestFirst(st.Keys)
						if order != "" && !own && !slices.Contains(c.sort, order) {
							c.sort = append(c.sort, order)
						}
						c.limit = []string{first}
					}
				}
			default:
				no = emit.No(plan.NotMapped, "step")
			}
			if no != nil {
				return "", i, no
			}
		}
	}
	if len(conds) > 0 {
		c.where = append([]string{"where(" + joinConditions(conds) + ")"}, c.where...)
	}
	if len(c.limit) == 0 {
		if all := out.allGroups(); all != "" {
			c.limit = []string{all}
		}
	}
	// A sort() of LEQL's own text is written back as it is. Elsewhere LEQL's
	// own order is left out beside a written limit() that cuts it, from which
	// the reader takes it again.
	if out.own && len(c.limit) > 0 && c.limit[0] != allGroupsClause {
		c.sort = nil
	}
	var parts []string
	if o := q.Root.Source.Origin; o != nil && o.Lang == plan.LEQL && o.Reason != plan.Unreadable {
		parts = append(parts, o.Text)
	}
	for _, list := range [][]string{c.selects, c.where, c.group, c.calculate, c.having, c.sort, c.limit, c.rest, c.timeslice} {
		parts = append(parts, list...)
	}
	return strings.Join(parts, " "), -1, nil
}

// filtered reports whether the taken steps give a where clause: a filter that
// is not a having.
func filtered(taken [][]plan.Stage) bool {
	for _, group := range taken {
		for _, st := range group {
			switch x := st.(type) {
			case *plan.Aggregate:
				return false
			case *plan.Filter:
				return true
			case *plan.Opaque:
				if x.What == clWhere || x.What == wrapLoose || x.What == whatCapture {
					return true
				}
			}
		}
	}
	return false
}

func (out *writer) selection(p *plan.Project) (string, *emit.Cannot) {
	if len(p.Cols) == 0 {
		return "", emit.No(plan.NotMapped, whatProject)
	}
	var items []string
	for _, col := range p.Cols {
		if col.Glob {
			return "", refuse("wildcard-field")
		}
		source, alias := col.Name, ""
		if col.From != nil {
			field, ok := fieldName(col.From)
			if !ok {
				return "", refuse("computed-column")
			}
			source = field
			if col.Name != source {
				name := col.Name
				if name == plan.TimeName {
					name = out.q.TimeField
				}
				if !bareKey(name) {
					return "", emit.No(plan.NotMapped, "alias")
				}
				alias = " as " + name
			}
		}
		text, no := out.key(source)
		if no != nil {
			return "", no
		}
		items = append(items, text+alias)
	}
	return "select(" + strings.Join(items, ", ") + ")", nil
}
