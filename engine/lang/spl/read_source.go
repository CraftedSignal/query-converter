package spl

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// namedSource is a dataset named by a command; text is what an SPL writer
// writes back.
func (c *command) namedSource(name, text string) *plan.Source {
	return &plan.Source{Span: c.span, Kind: plan.SourceNamed, Names: []string{name},
		Origin: &plan.Opaque{Span: c.span, Lang: plan.SPL, Text: text, Reason: plan.DataSource}}
}

func (c *command) opaqueSource(reason plan.Reason, what string) {
	c.p.Source = &plan.Source{Span: c.span, Kind: plan.SourceOpaque, Origin: c.opaque(reason, what)}
}

// generators make their own rows.
var generators = map[string]bool{
	"makeresults": true, "rest": true, "gentimes": true, "metadata": true, "metasearch": true, "datamodel": true,
	"pivot": true, "dbxquery": true, "history": true, "mcatalog": true, "mstats": true, "eventcount": true,
	"walklex": true, "searchtxn": true, "loadjob": true, "savedsearch": true,
}

// stored are the generators whose rows the user has to map to data of the
// target: they read what Splunk holds.
var stored = map[string]bool{
	"rest": true, "metadata": true, "datamodel": true, "dbxquery": true, "history": true, "mcatalog": true, "eventcount": true, "walklex": true,
}

// generating reads a command that starts a pipeline with rows of its own.
func (c *command) generating() bool {
	if !c.first {
		return false
	}
	switch {
	case c.name == "loadjob" || c.name == "savedsearch":
		c.opaqueSource(plan.External, c.name)
	case stored[c.name]:
		c.opaqueSource(plan.DataSource, c.name)
	case generators[c.name]:
		c.opaqueSource(plan.NotMapped, c.name)
	case c.name == "inputlookup":
		c.inputlookup()
	case c.name == "from":
		c.from()
	case c.name == "multisearch" || c.name == "union":
		subs, err := c.branches()
		if err != nil {
			c.opaqueSource(plan.NotMapped, c.name)
			return true
		}
		c.p.Source = &plan.Source{Span: c.span, Kind: plan.SourceUnion, Sub: subs}
	default:
		return false
	}
	return true
}

func (c *command) inputlookup() {
	opts, toks := options(c.toks, "append", "start", "max", "strict")
	var cond plan.Expr
	if len(toks) > 2 && toks[1].word("where") {
		n, err := c.r.parseSearch(toks[2:])
		if err != nil {
			c.opaqueSource(plan.Unreadable, c.name)
			return
		}
		cond, toks = n.condition(), toks[:1]
	}
	delete(opts, "append") // there are no rows yet to append to
	if len(toks) != 1 || !isName(toks[0]) || len(opts) != 0 {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	c.p.Source = c.namedSource(toks[0].name(), c.text())
	if cond != nil {
		c.add(&plan.Filter{Span: c.span, Cond: plan.Simplify(cond)})
	}
}

var (
	fromDataset = regexp.MustCompile(`(?i)^from\s+(datamodel|inputlookup|lookup|savedsearch)\s*[: ]\s*((?:"[^"]*"|[A-Za-z0-9_\-]+)(?:\.(?:"[^"]*"|[A-Za-z0-9_\-]+))*)$`)
	quoteMarks  = strings.NewReplacer(`"`, "")
)

func (c *command) from() {
	m := fromDataset.FindStringSubmatch(c.r.masked[c.span.Start:c.span.End])
	switch {
	case m == nil:
		c.opaqueSource(plan.NotMapped, c.name)
	case strings.EqualFold(m[1], "savedsearch"):
		c.opaqueSource(plan.External, c.name)
	default:
		c.p.Source = c.namedSource(quoteMarks.Replace(m[2]), c.text())
	}
}
