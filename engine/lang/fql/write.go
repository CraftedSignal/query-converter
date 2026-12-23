package fql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// whatFilter names a filter that FQL cannot place after a row limit.
const whatFilter = "filter"

// stepNames are the steps FQL has no form for: it is a filter with sort,
// limit and timerange parameters.
var stepNames = map[string]bool{
	"aggregate": true, "extend": true, "project": true, "dedup": true, "join": true,
	"union": true, "lookup": true, "extract": true, "expand": true, "sequence": true,
}

// commands are constructs of other languages that compute, reshape or fetch
// rows, which a filter cannot do.
var commands = map[string]bool{
	"addtotals": true, "chart": true, "correlation": true, "distinct": true, "evaluate": true,
	"eventstats": true, "fillnull": true, "invoke": true, "iplocation": true, "make-series": true,
	"makemv": true, "map": true, "mv-apply": true, "mv-expand": true, "mvexpand": true,
	"parse": true, "rest": true, "rex": true, "spath": true, "streamstats": true,
	"subsearch": true, "summarize": true, "timechart": true, "top-nested": true,
	"transaction": true, "tstats": true,
}

// Write renders a plan as one line of FQL: the filter, then the pipes.
func Write(q *plan.Query) plan.Result {
	return emit.WriteShape(emit.Shape{Lang: plan.FQL, Accept: accept, Render: render, Declare: declare}, q)
}

func declare(lang, what string) plan.Reason {
	if lang != plan.FQL && (stepNames[what] || commands[what] || strings.HasPrefix(what, "fn:")) {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}

func stageName(st plan.Stage) string {
	switch st.(type) {
	case *plan.Aggregate:
		return "aggregate"
	case *plan.Extend:
		return "extend"
	case *plan.Project:
		return "project"
	case *plan.Dedup:
		return "dedup"
	case *plan.Join:
		return "join"
	case *plan.Union:
		return "union"
	case *plan.Lookup:
		return "lookup"
	case *plan.Extract:
		return "extract"
	case *plan.Expand:
		return "expand"
	case *plan.Sequence:
		return "sequence"
	}
	return "step"
}

func accept(group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
	for _, st := range group {
		switch x := st.(type) {
		case *plan.Filter, *plan.Sort, *plan.Top:
		case *plan.Opaque:
			// Only kept text of FQL itself goes back into the query. It can
			// share its step with a filter that another reader did read.
			if x.Lang != plan.FQL || x.Reason == plan.Unreadable {
				return emit.No(x.Reason, x.What)
			}
		case *plan.Limit:
			if x.Tail {
				return emit.No(plan.NoEquivalent, "limit-tail")
			}
		default:
			name := stageName(st)
			if !stepNames[name] {
				return emit.No(plan.NotMapped, name)
			}
			return emit.No(plan.NoEquivalent, name)
		}
	}
	return nil
}

// render writes the taken steps. All filter conditions before a row limit are
// one expression; time windows and the other steps are pipes in their order.
func render(q *plan.Query, taken [][]plan.Stage, _ []plan.Carried, w *emit.Writer) (string, int, *emit.Cannot) {
	var conds []plan.Expr
	var pipes []string
	var span plan.Span
	limited := false
	own := q.Lang == plan.FQL
	for i, group := range taken {
		for _, st := range group {
			switch x := st.(type) {
			case *plan.Filter:
				rest, windows := splitWindows(x.Cond)
				// A window after a limit is only kept where the source
				// wrote it as a pipe.
				if limited && (rest != nil || !own) {
					return "", i, emit.No(plan.NoEquivalent, whatFilter)
				}
				if rest != nil {
					// Written once alone, to know which step fails.
					probe := &condWriter{own: own}
					if _, no := probe.node(plan.Simplify(rest)); no != nil {
						return "", i, no
					}
					conds, span = append(conds, rest), x.Span
				}
				pipes = append(pipes, windows...)
			case *plan.Sort:
				text, no := writeSort(x.Span, x.Keys, own, w)
				if no != nil {
					return "", i, no
				}
				pipes = append(pipes, text)
			case *plan.Top:
				text, no := writeSort(x.Span, x.Keys, own, w)
				if no != nil {
					return "", i, no
				}
				limit, no := writeLimit(x.N)
				if no != nil {
					return "", i, no
				}
				pipes, limited = append(pipes, text, limit), true
			case *plan.Limit:
				text, no := writeLimit(x.N)
				if no != nil {
					return "", i, no
				}
				pipes, limited = append(pipes, text), true
			case *plan.Opaque:
				pipes = append(pipes, x.Text)
			}
		}
	}
	text := ""
	if len(conds) > 0 {
		var no *emit.Cannot
		if text, no = writeCondition(plan.Simplify(plan.AndOf(conds...)), span, own, w); no != nil {
			return "", -1, no
		}
	}
	for _, pipe := range pipes {
		if text != "" {
			text += " "
		}
		text += "| " + pipe
	}
	return text, -1, nil
}
