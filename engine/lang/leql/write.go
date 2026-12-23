package leql

import (
	"slices"
	"strings"

	leqlparser "github.com/craftedsignal/leql-parser"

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
	whatSequence: true, whatDedup: true, "rest": true, "subsearch": true,
}

func declare(_, what string) plan.Reason {
	if absent[what] {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}

// Write renders a plan as one line of LEQL.
func Write(q *plan.Query) plan.Result {
	result := emit.WriteShape(emit.Shape{Lang: plan.LEQL, Accept: accept, Render: render, Declare: declare}, q)
	return withUnion(q, withSource(q, result))
}

// withSource reports the data source as written when the skeleton no longer
// sees it: a source that names a binding is replaced by the binding's steps.
func withSource(q *plan.Query, result plan.Result) plan.Result {
	if q.Root == nil || q.Root.Source == nil {
		return result
	}
	o := q.Root.Source.Origin
	if o == nil || o.Lang == plan.LEQL || slices.ContainsFunc(result.Carried, func(c plan.Carried) bool { return c.Text == o.Text || c.Holds(o.Span) }) {
		return result
	}
	result.Carried = append([]plan.Carried{plan.CarriedOf(o)}, result.Carried...)
	return result
}

// withUnion reports a union of sources. LEQL has no union and the skeleton
// does not look into the branches: branches that only name data are carried
// like any data source, branches with steps make the whole query a kept one.
func withUnion(q *plan.Query, result plan.Result) plan.Result {
	if q.Root == nil || q.Root.Source == nil || q.Root.Source.Kind != plan.SourceUnion {
		return result
	}
	var sources []plan.Carried
	for _, sub := range q.Root.Source.Sub {
		if len(sub.Stages) > 0 || sub.Source == nil || sub.Source.Origin == nil {
			return plan.Result{Carried: []plan.Carried{{
				Lang: q.Lang, Text: q.Text, Reason: plan.NoEquivalent, What: whatUnion,
				Span: plan.Span{End: len(q.Text)},
			}}}
		}
		sources = append(sources, plan.CarriedOf(sub.Source.Origin))
	}
	result.Carried = append(sources, result.Carried...)
	return result
}

// shape is what the taken steps have used up.
type shape struct {
	agg                  *plan.Aggregate
	cols                 *plan.Project
	having, sort, limits bool
}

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
		s.sort = true
	case *plan.Limit:
		s.limits = true
	case *plan.Top:
		s.sort, s.limits = true, true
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
		// The skeleton looks at the first stage of a step only.
		if st.Lang != plan.LEQL || st.Reason == plan.Unreadable {
			return emit.No(st.Reason, st.What)
		}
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
		if s.agg == nil || s.sort || s.limits {
			return refuse("sort")
		}
		return nil
	case *plan.Top:
		if s.agg == nil || s.sort || s.limits {
			return refuse("top")
		}
		return nil
	case *plan.Limit:
		if s.limits {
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
				} else if text, no = selection(st); no == nil {
					c.selects = append(c.selects, text)
				}
			case *plan.Aggregate:
				no = out.aggregate(st, &c)
			case *plan.Sort:
				var text string
				if text, no = out.sorting(st.Span, st.Keys); no == nil {
					c.sort = append(c.sort, text)
				}
			case *plan.Limit:
				var text string
				if text, no = out.limit(st.N, st.Tail); no == nil {
					c.limit = append(c.limit, text)
				}
			case *plan.Top:
				var order, first string
				if order, no = out.sorting(st.Span, st.Keys); no == nil {
					if first, no = out.limit(st.N, false); no == nil {
						c.sort, c.limit = append(c.sort, order), append(c.limit, first)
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
	var parts []string
	if o := q.Root.Source.Origin; o != nil && o.Lang == plan.LEQL && o.Reason != plan.Unreadable {
		parts = append(parts, o.Text)
	}
	for _, list := range [][]string{c.selects, c.where, c.group, c.calculate, c.having, c.sort, c.limit, c.rest, c.timeslice} {
		parts = append(parts, list...)
	}
	text := strings.Join(parts, " ")
	if q.Lang != plan.LEQL && tooLarge(text) {
		return "", -1, emit.No(plan.NotMapped, "query-size")
	}
	return text, -1, nil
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

// parserCheckTokens is far below the size budgets of the pinned LEQL parser;
// only longer texts are tried against it.
const parserCheckTokens = 500

// tooLarge reports a long query that the pinned parser does not take.
func tooLarge(text string) bool {
	return len(lex(text)) > parserCheckTokens && len(leqlparser.AnalyzeQuery(text).Errors) > 0
}

func selection(p *plan.Project) (string, *emit.Cannot) {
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
			f, ok := col.From.(*plan.Field)
			if !ok {
				return "", refuse("computed-column")
			}
			source = f.Name
			if col.Name != source {
				if !bareKey(col.Name) {
					return "", emit.No(plan.NotMapped, "alias")
				}
				alias = " as " + col.Name
			}
		}
		text, no := key(source)
		if no != nil {
			return "", no
		}
		items = append(items, text+alias)
	}
	return "select(" + strings.Join(items, ", ") + ")", nil
}
