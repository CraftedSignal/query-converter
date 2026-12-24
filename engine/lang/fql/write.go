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
	// Commands that compute over rows, rename them or bring others in.
	"accum": true, "anomalydetection": true, "appendpipe": true, "as": true,
	"autoregress": true, "bucket": true, "cluster": true, "declare": true,
	"foreach": true, "format": true, "from": true, "gentimes": true,
	"graph-match": true, "having": true, "inputcsv": true, "kmeans": true, "make-graph": true,
	"mstats": true, "outputcsv": true, "outputlookup": true, "partition": true,
	"predict": true, "print": true, "reduce": true, "select": true, "stats": true,
	"timeslice": true, "top": true, "transpose": true, "trendline": true,
	"untable": true, "xyseries": true,
	// A filter tests one record: it cannot relate an event to other events.
	"child_of": true, "descendant_of": true, "event_of": true,
}

// Write renders a plan as one line of FQL: the filter, then the pipes.
func Write(q *plan.Query) plan.Result {
	return emit.WriteShape(emit.Shape{Lang: plan.FQL, Accept: accept, Render: render, Declare: declare}, q)
}

func declare(lang, what string) plan.Reason {
	// An FQL filter reads a data set of the sensor; it has no words for rows
	// that the query itself lists.
	if lang != plan.FQL && (what == "rows" || stepNames[what] || commands[what] || strings.HasPrefix(what, "fn:")) {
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
		case *plan.Filter, *plan.Sort, *plan.Top, *plan.Opaque:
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
	limited, windowed := false, false
	own := q.Lang == plan.FQL
	for i, group := range taken {
		for _, st := range group {
			switch x := st.(type) {
			case *plan.Filter:
				rest, windows := splitWindows(prepared(x.Cond, w), own)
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
				if len(windows) > 0 && !own && !windowed {
					w.Note(x.Span, "assumed-definition", "%s", windowNote)
					windowed = true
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

// prepared gives the condition in the terms the writer spells, done before
// writing so that the rest of the writer sees them: a tested member of the
// JSON of a stored field as that field (ruling R44, emit.Writer.StoredMember),
// "now - d" as the span ago, and a test with the current moment on the left
// turned round.
func prepared(e plan.Expr, w *emit.Writer) plan.Expr {
	all := func(items []plan.Expr) []plan.Expr {
		out := make([]plan.Expr, len(items))
		for i, item := range items {
			out[i] = prepared(item, w)
		}
		return out
	}
	field := func(value plan.Expr) plan.Expr {
		if member, ok := value.(*plan.Index); ok {
			if f, ok := w.StoredMember(member); ok {
				return f
			}
		}
		return value
	}
	switch x := e.(type) {
	case *plan.And:
		c := *x
		c.Items = all(x.Items)
		return &c
	case *plan.Or:
		c := *x
		c.Items = all(x.Items)
		return &c
	case *plan.Not:
		c := *x
		c.X = prepared(x.X, w)
		return &c
	case *plan.Cmp:
		c := *x
		c.L, c.R = ago(x.L), ago(x.R)
		if turned, ok := mirrored[c.Op]; ok && momentOf(c.L) && !momentOf(c.R) {
			c.L, c.R, c.Op = c.R, c.L, turned
		}
		c.L = field(c.L)
		return &c
	case *plan.Match:
		c := *x
		c.X = field(x.X)
		return &c
	case *plan.In:
		c := *x
		c.X = field(x.X)
		return &c
	case *plan.IsNull:
		c := *x
		c.X = field(x.X)
		return &c
	case *plan.IsEmpty:
		c := *x
		c.X = field(x.X)
		return &c
	}
	return field(e)
}

// mirrored is the operator of a comparison with its sides swapped.
var mirrored = map[plan.CmpOp]plan.CmpOp{plan.Eq: plan.Eq, plan.Gt: plan.Lt, plan.Lt: plan.Gt, plan.Ge: plan.Le, plan.Le: plan.Ge}

// ago reads "now - span" as the span ago; anything else is left.
func ago(e plan.Expr) plan.Expr {
	x, ok := e.(*plan.Arith)
	if !ok || x.Op != "-" || !momentOf(x.L) {
		return e
	}
	now, isCall := x.L.(*plan.Call)
	span, isLit := x.R.(*plan.Lit)
	if !isCall || now.Fn != plan.FnNow || !isLit || span.Kind != plan.Duration {
		return e
	}
	return &plan.Call{Span: x.Span, Fn: plan.FnAgo, Args: []plan.Expr{span}}
}

// momentOf reports whether e is the moment the query runs, or a span before it.
func momentOf(e plan.Expr) bool {
	call, ok := e.(*plan.Call)
	return ok && (call.Fn == plan.FnNow && len(call.Args) == 0 || call.Fn == plan.FnAgo)
}
