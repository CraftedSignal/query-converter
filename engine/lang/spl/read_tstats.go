package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// tstatsOptions change how tstats runs, not which events it counts.
var tstatsOptions = []string{"summariesonly", "allow_old_summaries", "local", "chunk_size", "include_reduced_buckets", "use_summariesonly", "prestats", "append", nativeTstatsFillnull}

// quoteMarks is used by the tstats datamodel source form.
var quoteMarks = strings.NewReplacer(`"`, "")

// tstats reads a data source, a WHERE filter and an aggregation from one
// command. All of them share its span.
func (c *command) tstats() {
	var toks []token
	notes := len(c.r.q.Notes)
	for _, t := range c.toks {
		if t.kind == tMacro && summariesMacro(macroName(t.inner())) {
			c.r.assume(c.span, "The macro "+macroName(t.inner())+" is read by its published definition: summariesonly=false allow_old_summaries=true.")
			continue
		}
		toks = append(toks, t)
	}
	if !c.first {
		// tstats "should be the first command in a search"; behind another
		// command it is a step of its own.
		stage, err := c.tstatsStage(toks)
		if err != nil {
			c.r.q.Notes = c.r.q.Notes[:notes]
			for _, t := range toks {
				if t.kind == tMacro {
					c.keep(plan.External, "macro:"+macroName(t.inner()))
					return
				}
			}
			c.fail(err, "tstats")
			return
		}
		c.add(stage)
		return
	}
	source, stages, err := c.tstatsParts(toks)
	if err != nil {
		c.r.q.Notes = c.r.q.Notes[:notes] // a kept step makes no assumption
		for _, t := range toks {
			if t.kind == tMacro {
				c.keep(plan.External, "macro:"+macroName(t.inner()))
				return
			}
		}
		c.fail(err, "tstats")
		return
	}
	if source != nil {
		c.p.Source = source
	}
	c.add(stages...)
}

// tstatsStage reads a tstats command that stands behind another command into
// the Tstats stage: the data model, the filter, the aggregation and the keys.
func (c *command) tstatsStage(toks []token) (*plan.Tstats, error) {
	find := func(from int, words ...string) int {
		depth := 0
		for i := from; i < len(toks); i++ {
			switch {
			case toks[i].op("("):
				depth++
			case toks[i].op(")"):
				depth--
			case depth == 0:
				for _, w := range words {
					if toks[i].word(w) {
						return i
					}
				}
			}
		}
		return len(toks)
	}
	head := find(0, "from", "where", "by", "groupby")
	opts, aggToks := options(toks[:head], tstatsOptions...)
	if truthy(opts["prestats"].value) || truthy(opts["append"].value) {
		return nil, errNotMapped
	}
	out := &plan.Tstats{Span: c.span}
	if o, ok := opts["summariesonly"]; ok {
		out.SummariesOnly = o.value
	}
	if o, ok := opts["allow_old_summaries"]; ok {
		out.AllowOldSummaries = o.value
	}
	for i := 0; i < len(aggToks); {
		if aggToks[i].op(",") {
			i++
			continue
		}
		a, next, err := c.r.aggregate(aggToks, i)
		if err != nil {
			return nil, err
		}
		out.Aggs, i = append(out.Aggs, a), next
	}
	rest := toks[head:]
	if len(rest) > 0 && rest[0].word("from") {
		end := find(head+1, "where", "by", "groupby")
		source, err := c.datamodel(toks[head+1 : end])
		if err != nil {
			return nil, err
		}
		out.Datamodel = source.Names[0]
		rest = toks[end:]
	}
	at := len(toks) - len(rest)
	if len(rest) > 0 && rest[0].word("where") {
		end := find(at+1, "by", "groupby")
		n, err := c.r.parseSearch(toks[at+1 : end])
		if err != nil {
			return nil, err
		}
		if cond := n.condition(); cond != nil {
			out.Where = plan.Simplify(cond)
		}
		rest = toks[end:]
	}
	if len(rest) > 0 {
		by := rest[1:]
		trailing, by := options(by, tstatsOptions...)
		if truthy(trailing["prestats"].value) {
			return nil, errNotMapped
		}
		keys, err := c.keys(by, nil)
		if err != nil {
			return nil, err
		}
		out.Keys = keys
	}
	if len(out.Aggs) == 0 && len(out.Keys) == 0 {
		return nil, errSyntax
	}
	return out, nil
}

func (c *command) tstatsParts(toks []token) (*plan.Source, []plan.Stage, error) {
	if !c.first {
		return nil, nil, errNotMapped
	}
	find := func(from int, words ...string) int {
		depth := 0
		for i := from; i < len(toks); i++ {
			switch {
			case toks[i].op("("):
				depth++
			case toks[i].op(")"):
				depth--
			case depth == 0:
				for _, w := range words {
					if toks[i].word(w) {
						return i
					}
				}
			}
		}
		return len(toks)
	}
	head := find(0, "from", "where", "by", "groupby")
	opts, aggToks := options(toks[:head], tstatsOptions...)
	if truthy(opts["prestats"].value) || truthy(opts["append"].value) {
		return nil, nil, errNotMapped
	}
	agg := &plan.Aggregate{Span: c.span}
	for i := 0; i < len(aggToks); {
		if aggToks[i].op(",") {
			i++
			continue
		}
		a, next, err := c.r.aggregate(aggToks, i)
		if err != nil {
			return nil, nil, err
		}
		agg.Aggs, i = append(agg.Aggs, a), next
	}
	rest := toks[head:]
	var source *plan.Source
	if len(rest) > 0 && rest[0].word("from") {
		end := find(head+1, "where", "by", "groupby")
		var err error
		if source, err = c.datamodel(toks[head+1 : end]); err != nil {
			return nil, nil, err
		}
		rest = toks[end:]
	}
	at := len(toks) - len(rest)
	var filter *plan.Filter
	if len(rest) > 0 && rest[0].word("where") {
		end := find(at+1, "by", "groupby")
		n, err := c.r.parseSearch(toks[at+1 : end])
		if err != nil {
			return nil, nil, err
		}
		if source == nil {
			source, filter = c.r.leading(n, c.span)
			source.Span = c.span
			if source.Origin != nil {
				source.Origin.Span = c.span
			}
			if filter != nil {
				filter.Span = c.span
			}
		} else if cond := n.condition(); cond != nil {
			filter = &plan.Filter{Span: c.span, Cond: plan.Simplify(cond)}
		}
		rest = toks[end:]
	}
	if len(rest) > 0 {
		by := rest[1:]
		trailing, by := options(by, tstatsOptions...)
		if truthy(trailing["prestats"].value) {
			return nil, nil, errNotMapped
		}
		keys, err := c.keys(by, nil)
		if err != nil {
			return nil, nil, err
		}
		agg.Keys = keys
	}
	if len(agg.Aggs) == 0 && len(agg.Keys) == 0 {
		return nil, nil, errSyntax
	}
	var stages []plan.Stage
	if filter != nil {
		stages = append(stages, filter)
	}
	// fillnull_value puts a value in the group fields an event lacks.
	if o, ok := opts[nativeTstatsFillnull]; ok && len(agg.Keys) > 0 {
		fill := &plan.Lit{Span: c.span, Kind: plan.String, Text: o.value}
		extend := &plan.Extend{Span: c.span}
		for _, k := range agg.Keys {
			if k.Name != "_time" {
				extend.Sets = append(extend.Sets, coalesce(k.Name, fill, nativeTstatsFillnull, c.span))
			}
		}
		if extend.Sets != nil {
			stages = append(stages, extend)
		}
	}
	return source, append(stages, agg), nil
}

// datamodel reads the argument of FROM: datamodel=A.B or datamodel="A"."B".
func (c *command) datamodel(toks []token) (*plan.Source, error) {
	if len(toks) < 2 {
		return nil, errNotMapped
	}
	start, end := toks[0].start, toks[len(toks)-1].end
	text := c.r.masked[start:end]
	rest, ok := strings.CutPrefix(text, "datamodel")
	if !ok {
		return nil, errNotMapped
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || rest[0] != '=' && rest[0] != ':' {
		return nil, errNotMapped
	}
	name := quoteMarks.Replace(strings.TrimSpace(rest[1:]))
	if name == "" || strings.ContainsAny(name, " \t\n=()") {
		return nil, errNotMapped
	}
	return c.namedSource(name, c.r.text[start:end]), nil
}
