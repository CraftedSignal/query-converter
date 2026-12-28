package sigma

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Note codes of the writer.
const (
	noteTerm     = "term-match"
	noteMissing  = "missing-values"
	noteDistinct = "approximate-distinct"
	noteDialect  = "regex-dialect"
)

// What names of refused steps.
const (
	whatFilter    = "filter"
	whatProject   = "project"
	whatSequence  = "sequence"
	whatAggregate = "aggregate"
	// whatEventTime: Sigma has no field name for the time of the event.
	whatEventTime = "event-time-field"
	// whatTimeWindow: a rule does not bound the time of its events.
	whatTimeWindow = "time-window"
)

const indent = "    "

// Write renders a plan as a Sigma rule.
func Write(q *plan.Query) plan.Result {
	work, comments := q, []*plan.Opaque(nil)
	if q.Lang == plan.Sigma && q.Root != nil {
		// A rule's own comments go back between its keys, not to the top.
		c := *q
		c.Blocks = nil
		for _, block := range q.Blocks {
			if block.Reason == plan.Comment {
				comments = append(comments, block)
			} else {
				c.Blocks = append(c.Blocks, block)
			}
		}
		work = &c
	}
	var read []plan.Note
	switch {
	case q.Root == nil:
	case q.Lang == plan.LEQL:
		work = numbersAsText(q)
	case q.Lang == plan.KQL:
		work, read = emptyAsMissing(q)
	}
	rule := &ruleWriter{own: q.Lang == plan.Sigma, time: timeField(q.TimeField), comments: comments, inputBytes: len(q.Text)}
	res := emit.WriteShape(emit.Shape{
		Lang:    plan.Sigma,
		Accept:  rule.accept,
		Render:  rule.render,
		Declare: declare,
	}, work)
	// Rule parts written in place that the skeleton does not know as carried.
	if q.Lang != plan.Sigma {
		res.Text = printable(res.Text)
	}
	if res.Text != "" {
		res.Carried = append(res.Carried, rule.placed...)
		sortCarried(res.Carried)
		res.Notes = append(res.Notes, read...)
	}
	return res
}

// numbersAsText gives the numbers with zeros in front that a LEQL filter
// compares as text: LEQL compares the text, which the number would lose.
func numbersAsText(q *plan.Query) *plan.Query {
	asText := func(x plan.Expr) plan.Expr {
		lit, ok := x.(*plan.Lit)
		if !ok || lit.Kind != plan.Int && lit.Kind != plan.String || !wholeNumber.MatchString(lit.Text) || withoutZeros(lit.Text) == lit.Text {
			return x
		}
		return &plan.Lit{Span: lit.Span, Kind: plan.String, Text: lit.Text}
	}
	equality := func(x plan.Expr) plan.Expr {
		switch t := x.(type) {
		case *plan.Cmp:
			if t.Op == plan.Eq {
				l, r := asText(t.L), asText(t.R)
				if l != t.L || r != t.R {
					// Digits have no letter case.
					t.L, t.R, t.CI = l, r, true
				}
			}
		case *plan.In:
			for i := range t.Items {
				t.Items[i] = asText(t.Items[i])
			}
		}
		return x
	}
	return mapFilters(q, func(cond plan.Expr) plan.Expr { return plan.Map(cond, equality) })
}

// mapFilters is q with the condition of each of its filters rewritten.
func mapFilters(q *plan.Query, rewrite func(plan.Expr) plan.Expr) *plan.Query {
	root := *q.Root
	root.Stages = slices.Clone(root.Stages)
	for i, st := range root.Stages {
		if filter, ok := st.(*plan.Filter); ok {
			c := *filter
			c.Cond = rewrite(filter.Cond)
			root.Stages[i] = &c
		}
	}
	out := *q
	out.Root = &root
	return &out
}

// emptyAsMissing adds "or the field is missing" to each test of a Kusto list,
// or of a text position, that holds the empty text: there a field without a
// value is empty text. The KQL reader says so itself of "== ”".
func emptyAsMissing(q *plan.Query) (*plan.Query, []plan.Note) {
	var notes []plan.Note
	either := func(x plan.Expr, subject plan.Expr) plan.Expr {
		switch subject.(type) {
		case *plan.Field, *plan.Index:
		default:
			return x
		}
		if len(notes) == 0 {
			notes = append(notes, plan.Note{Code: noteMissing, Span: x.Pos(),
				Message: "In KQL a field without a value is empty text: the rule treats an event without the field so."})
		}
		return &plan.Or{Span: x.Pos(), Items: []plan.Expr{&plan.IsNull{Span: x.Pos(), X: subject}, x}}
	}
	rewrite := func(cond plan.Expr) plan.Expr {
		before := len(notes)
		changed := false
		out := plan.Map(cond, func(x plan.Expr) plan.Expr {
			switch t := x.(type) {
			case *plan.In:
				if slices.ContainsFunc(t.Items, emptyText) {
					changed = true
					return either(t, t.X)
				}
			case *plan.Match:
				if t.Kind != plan.Regex && t.Kind != plan.Glob && emptyText(t.Pattern) {
					changed = true
					return either(t, t.X)
				}
			}
			return x
		})
		if !changed && len(notes) == before {
			return cond
		}
		return plan.Simplify(out)
	}
	return mapFilters(q, rewrite), notes
}

func emptyText(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.String && lit.Text == ""
}

// Sigma says an event filter, a count with a threshold, a temporal
// correlation and a list of output fields; these commands of other languages
// are none of them.
var noSigmaForm = map[string]bool{
	"append": true, "appendcols": true, "bin": true, "child_of": true, "collect": true, "dedup": true, "descendant_of": true, "event_of": true, "eval": true,
	"eventstats": true, "extend": true, "fillnull": true, "head": true, "inputlookup": true,
	"iplocation": true, "join": true, "limit": true, "lookup": true, "make-series": true,
	"mv-apply": true, "mv-expand": true, "mvexpand": true, "outputlookup": true, "parse": true,
	"rare": true, "rename": true, "rows": true, "rex": true, "serialize": true, "sort": true, "spath": true,
	"streamstats": true, "tail": true, "take": true, "top": true, "transaction": true, "union": true,
}

func declare(_ string, what string) plan.Reason {
	if noSigmaForm[what] {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}

func no(what string) *emit.Cannot      { return emit.No(plan.NoEquivalent, what) }
func unruled(what string) *emit.Cannot { return emit.No(plan.NotMapped, what) }

type ruleWriter struct {
	inputBytes int // original query byte length, shared by admission and render
	time       timeField
	own        bool // the plan was read from Sigma
	comments   []*plan.Opaque
	placed     []plan.Carried
}

// stageName names a step for the report.
func stageName(st plan.Stage) string {
	name, _, _ := strings.Cut(plan.DumpStage(st), " ")
	return name
}

// accept takes the steps a rule can hold, in the order a rule applies them.
func (r *ruleWriter) accept(group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
	var filters, aggregated, sequence bool
	var keep *plan.Project
	var earlier []plan.Stage
	for _, g := range taken {
		earlier = append(earlier, g...)
	}
	for _, st := range earlier {
		switch x := st.(type) {
		case *plan.Filter:
			filters = true
		case *plan.Aggregate:
			aggregated = true
		case *plan.Sequence:
			sequence = true
		case *plan.Project:
			keep = x
		}
	}
	for _, st := range group {
		switch x := st.(type) {
		case *plan.Filter:
			switch {
			case sequence:
				return no(whatFilter)
			case aggregated:
				// Only the threshold of the count may follow it.
				agg := lastAggregate(earlier)
				bounds, ok := thresholdsOf(agg, x)
				metric, metricOK := sumThresholds(agg, x, r.inputBytes)
				metricOK = metricOK && sumInWindows(agg, metric, r.time)
				if !metricOK && (!ok || len(bounds) > 1 && !countsInWindows(agg, bounds, r.time)) || filtersAfterAggregate(earlier) > 0 {
					return no(whatFilter)
				}
				continue
			case keep != nil && !readsOnly(x.Cond, keep):
				return no(whatFilter)
			}
			if _, c := buildCondition(x.Cond, x.Span, r.time, nil); c != nil {
				return c
			}
			filters = true
		case *plan.Aggregate:
			if aggregated || sequence || keep != nil || !filters {
				return no(whatAggregate)
			}
			if _, c := aggregationText(x, r.time, nil); c != nil {
				return c
			}
			aggregated = true
			earlier = append(earlier, x)
		case *plan.Project:
			if keep != nil || sequence || x.Mode != plan.Keep || aggregated && !r.own && !keepsResult(x, lastAggregate(earlier)) {
				return no(whatProject)
			}
			for _, col := range x.Cols {
				if col.From != nil || col.Glob || col.Name == "" {
					return no(whatProject)
				}
				if _, c := r.time.spell(col.Name); c != nil {
					return c
				}
			}
			keep = x
		case *plan.Sequence:
			if filters || aggregated || sequence || keep != nil {
				return no(whatSequence)
			}
			if c := checkSequence(x, r.time); c != nil {
				return c
			}
			sequence = true
		case *plan.Opaque:
			return emit.No(x.Reason, x.What)
		default:
			return no(stageName(st))
		}
	}
	return nil
}

func lastAggregate(stages []plan.Stage) *plan.Aggregate {
	for i := len(stages) - 1; i >= 0; i-- {
		if a, ok := stages[i].(*plan.Aggregate); ok {
			return a
		}
	}
	return nil
}

// filtersAfterAggregate counts the filters after the aggregation.
func filtersAfterAggregate(stages []plan.Stage) int {
	n, after := 0, false
	for _, st := range stages {
		switch st.(type) {
		case *plan.Aggregate:
			after = true
		case *plan.Filter:
			if after {
				n++
			}
		}
	}
	return n
}

// keepsResult reports whether a keep list names only what the aggregation
// returns.
func keepsResult(p *plan.Project, agg *plan.Aggregate) bool {
	names := map[string]bool{}
	for _, key := range agg.Keys {
		names[key.Name] = true
	}
	for _, a := range agg.Aggs {
		names[a.Name] = true
	}
	for _, col := range p.Cols {
		if !names[col.Name] {
			return false
		}
	}
	return true
}

// readsOnly reports whether a filter after a keep list sees the same values
// before it.
func readsOnly(cond plan.Expr, keep *plan.Project) bool {
	kept := map[string]bool{}
	for _, col := range keep.Cols {
		kept[col.Name] = col.From == nil && !col.Glob
	}
	ok := true
	plan.Walk(cond, func(e plan.Expr) {
		switch x := e.(type) {
		case *plan.Field:
			ok = ok && kept[x.Name]
		case *plan.AnyField:
			ok = false
		}
	})
	return ok
}

// printable replaces the characters YAML does not allow in a document. Values
// are escaped where they are written; only comments can still hold them, and
// the carried list of the result keeps those as they were.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || plainText(string(r)) {
			return r
		}
		return '\uFFFD'
	}, text)
}
