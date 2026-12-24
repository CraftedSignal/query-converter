package spl

// Commands that are short for a longer one the model has.

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// renamed reads "field [AS newfield]" followed by nothing else.
func renamed(toks []token) (from, to string, ok bool) {
	switch {
	case len(toks) == 1 && isName(toks[0]):
	case len(toks) == 3 && isName(toks[0]) && toks[1].word("as") && isName(toks[2]):
		return toks[0].name(), toks[2].name(), !strings.Contains(toks[0].name()+toks[2].name(), "*")
	default:
		return "", "", false
	}
	return toks[0].name(), "", !strings.Contains(toks[0].name(), "*")
}

// running is one value over the rows so far.
func (c *command) running(name string, fn string, native, of string) *plan.Aggregate {
	return &plan.Aggregate{Span: c.span, Scope: plan.Running, Aggs: []plan.Agg{{Span: c.span, Name: name, Fn: fn, Native: native,
		Args: []plan.Expr{&plan.Field{Span: c.span, Name: of}}}}}
}

// accum "maintains a running total of the specified numeric field".
func (c *command) accum() ([]plan.Stage, error) {
	from, to, ok := renamed(c.toks)
	if !ok {
		return nil, errNotMapped
	}
	if to == "" {
		to = from
	}
	// "For each event where field is a number": the page gives no total for
	// another one.
	c.r.q.Notes = append(c.r.q.Notes, plan.Note{Code: "function-nuance", Span: c.span,
		Message: "accum totals the events where the field is a number; the running total is read on every row."})
	return []plan.Stage{c.running(to, plan.AggSum, "sum", from)}, nil
}

// autoregress "copies one or more previous values": p=1 is the value of the
// row before, named field_p1 without AS.
func (c *command) autoregress() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "p")
	from, to, ok := renamed(toks)
	if p, given := opts["p"]; !ok || given && p.value != "1" {
		return nil, errNotMapped
	}
	if to == "" {
		to = from + "_p1"
	}
	out := c.running(to, plan.AggLast, "last", from)
	out.Window, out.SkipCurrent = "1", true
	return []plan.Stage{out}, nil
}

// latestRow reads "latest(*) as * by fields": the latest value of every
// field of a group, which is its latest row where that row has every field.
func (c *command) latestRow() ([]plan.Stage, bool) {
	t := c.toks
	// Without "as *" the columns have the names latest(x).
	if len(t) < 8 || !t[0].word("latest") || !t[1].op("(") || t[2].text != "*" || !t[3].op(")") || !t[4].word("as") || t[5].text != "*" {
		return nil, false
	}
	t = t[6:]
	if !t[0].word("by") {
		return nil, false
	}
	list, err := names(t[1:])
	if err != nil {
		return nil, false
	}
	out := &plan.Aggregate{Span: c.span, Aggs: []plan.Agg{{Span: c.span, Name: plan.TimeName, Fn: plan.AggArgMax, Native: "latest",
		Args: []plan.Expr{&plan.EventTime{Span: c.span}, &plan.Star{Span: c.span}}}}}
	for _, key := range list {
		if strings.Contains(key.name(), "*") {
			return nil, false
		}
		out.Keys = append(out.Keys, plan.Key{Span: c.span, Name: key.name()})
	}
	c.r.assume(c.span, "latest(*) takes the latest value of each field; it is read as the latest row, which differs where that row lacks a field.")
	return []plan.Stage{out}, true
}

// appendpipe "appends the result of the subpipeline to the search results":
// the branch is the pipeline so far followed by the subpipeline.
func (c *command) appendpipe() ([]plan.Stage, error) {
	t, ok := subsearchToken(c.toks)
	if !ok {
		return nil, errNotMapped
	}
	sub, ok := c.r.bracket(t, c.r.subpipeline)
	if !ok {
		return nil, errSyntax
	}
	if sub.Source != nil && sub.Source.Kind != plan.SourceNone {
		return nil, errNotMapped
	}
	// Only steps that mean the same behind the rows so far as on their own.
	for _, st := range sub.Stages {
		switch x := st.(type) {
		case *plan.Filter, *plan.Extend, *plan.Project:
		case *plan.Aggregate:
			if x.Scope != plan.PerGroup {
				return nil, errNotMapped
			}
		default:
			return nil, errNotMapped
		}
	}
	branch := &plan.Pipeline{Span: c.span, Source: c.p.Source, Stages: append(append([]plan.Stage(nil), c.p.Stages...), sub.Stages...)}
	return []plan.Stage{&plan.Union{Span: c.span, Branches: []*plan.Pipeline{branch}}}, nil
}
