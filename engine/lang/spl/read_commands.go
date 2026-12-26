package spl

import (
	"errors"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// errNotMapped: the command is understood but the model has no node for this
// form of it.
var errNotMapped = errors.New("not mapped")

var commandName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// command is one step between pipes.
type command struct {
	r     *reader
	p     *plan.Pipeline
	span  plan.Span
	first bool // no command stands before it in its pipeline
	piped bool // a pipe stands before it
	name  string
	// toks are the arguments in search syntax.
	toks []token
}

// add appends the stages, with the order stated in front of one that reads it.
func (c *command) add(stages ...plan.Stage) {
	for _, st := range stages {
		if readsOrder(st) && !c.stateOrder() {
			c.p.Stages = append(c.p.Stages, c.opaque(plan.NotMapped, c.name))
			return
		}
		c.p.Stages = append(c.p.Stages, st)
	}
}

func (c *command) text() string { return c.r.text[c.span.Start:c.span.End] }

func (c *command) opaque(reason plan.Reason, what string) *plan.Opaque {
	return &plan.Opaque{Span: c.span, Lang: plan.SPL, Text: c.text(), Reason: reason, What: what}
}

// keep keeps the whole step as text.
func (c *command) keep(reason plan.Reason, what string) { c.add(c.opaque(reason, what)) }

func (c *command) fail(err error, what string) {
	switch {
	case errors.Is(err, errForeign):
		c.keep(plan.Unreadable, "foreign-comment")
	case errors.Is(err, errNotMapped):
		c.keep(plan.NotMapped, what)
	default:
		c.keep(plan.Unreadable, what)
	}
}

// unfinished reports whether the step ends where an operand must follow.
func (c *command) unfinished() bool {
	toks := lexSearch(c.r.masked, c.span.Start, c.span.End)
	if len(toks) == 0 {
		return false
	}
	last := toks[len(toks)-1]
	if last.kind == tOp && (last.text == "," || isComparison(last.text)) {
		return true
	}
	first := strings.ToLower(toks[0].text)
	// A word behind a comparison is its value, also when it spells a keyword.
	// A field name in a field-list command may spell a keyword too.
	if last.kind == tWord && !(len(toks) > 1 && toks[len(toks)-2].kind == tOp && isComparison(toks[len(toks)-2].text)) {
		switch last.text {
		case "AND", "OR", "NOT", "XOR", "BY", "AS", "by", "as", "WHERE", "where", "over":
			switch first {
			case "table", "fields", "dedup", "sort":
			case "rename":
				if last.text == "AS" || last.text == "as" {
					return true
				}
				if len(toks) > 1 && (toks[len(toks)-2].text == "AS" || toks[len(toks)-2].text == "as") {
					break
				}
				return true
			case "stats", "top", "rare":
				if last.text == "BY" || last.text == "by" {
					return true
				}
				if len(toks) > 1 && (toks[len(toks)-2].text == "BY" || toks[len(toks)-2].text == "by") {
					break
				}
				return true
			default:
				return true
			}
		}
	}
	if len(toks) == 1 {
		switch first {
		case "search", "where", "eval", "stats", "sort", "rex", "rename", "table", "lookup", "join", "regex", "append":
			return true
		}
	}
	if first == "where" || first == "eval" {
		return strings.IndexByte("+-*/.", c.r.masked[c.span.End-1]) >= 0
	}
	return false
}

func (c *command) read() {
	r := c.r
	a, b := c.span.Start, c.span.End
	if !c.piped {
		toks := lexSearch(r.masked, a, b)
		if toks[0].word("search") {
			toks = toks[1:]
		}
		c.name, c.toks = "search", toks
		c.search()
		return
	}
	if r.masked[a] == '`' {
		if end := macroEnd(r.masked[:b], a); end == b {
			c.macroStep(token{kind: tMacro, text: r.masked[a:b], start: a, end: b})
		} else if end > 0 {
			c.keep(plan.External, "macro:"+macroName(r.masked[a+1:end-1]))
		} else {
			c.keep(plan.Unreadable, "macro")
		}
		return
	}
	end := a
	for end < b && !isSpace(r.masked[end]) && r.masked[end] != '[' && r.masked[end] != '`' {
		end++
	}
	name := r.masked[a:end]
	if !commandName.MatchString(name) {
		c.keep(plan.Unreadable, "")
		return
	}
	c.name = strings.ToLower(name)
	c.toks = lexSearch(r.masked, end, b)
	switch c.name {
	case "search":
		c.search()
		return
	case "where":
		c.where(end)
		return
	case "eval":
		c.eval(end)
		return
	case "tstats":
		c.tstats()
		return
	}
	for _, t := range c.toks {
		if t.kind == tMacro {
			c.keep(plan.External, "macro:"+macroName(t.inner()))
			return
		}
	}
	if c.generating() {
		return
	}
	handler, ok := commands[c.name]
	if !ok {
		switch c.name {
		case "fieldformat":
			c.keep(plan.Display, c.name)
		default:
			c.unmapped()
		}
		return
	}
	stages, err := handler(c)
	if err != nil {
		c.fail(err, c.name)
		return
	}
	c.add(stages...)
}

func (c *command) search() {
	if len(c.toks) == 0 {
		c.keep(plan.Unreadable, "search")
		return
	}
	n, err := c.r.parseSearch(c.toks)
	if err != nil {
		c.fail(err, "search")
		return
	}
	if c.first {
		source, filter := c.r.leading(n, c.span)
		c.p.Source = source
		if filter != nil {
			c.add(filter)
		}
		return
	}
	cond := n.condition()
	if cond == nil {
		cond = &plan.Lit{Span: n.span(), Kind: plan.Bool, Text: "true"}
	}
	c.add(&plan.Filter{Span: c.span, Cond: plan.Simplify(cond)})
}

func (c *command) where(from int) {
	toks, ok := lexEval(c.r.masked, from, c.span.End)
	if !ok || len(toks) == 0 {
		c.keep(plan.Unreadable, "where")
		return
	}
	n, err := c.r.parseEval(toks)
	if err != nil {
		c.keep(plan.Unreadable, "where")
		return
	}
	c.add(&plan.Filter{Span: c.span, Cond: plan.Simplify(c.r.truth(n).T)})
}

func (c *command) eval(from int) {
	toks, ok := lexEval(c.r.masked, from, c.span.End)
	if !ok || len(toks) == 0 {
		c.keep(plan.Unreadable, "eval")
		return
	}
	p := &evalParser{r: c.r, toks: toks}
	out := &plan.Extend{Span: c.span}
	for {
		name := p.next()
		if name.kind != tWord && name.kind != tQuoted && name.kind != tString || !p.accept("=") {
			c.keep(plan.Unreadable, "eval")
			return
		}
		n, err := p.expression()
		if err != nil {
			c.keep(plan.Unreadable, "eval")
			return
		}
		out.Sets = append(out.Sets, plan.Assign{Span: plan.Span{Start: name.start, End: n.end}, Name: name.name(), Value: c.r.value(n)})
		if p.i >= len(p.toks) {
			break
		}
		if !p.accept(",") {
			c.keep(plan.Unreadable, "eval")
			return
		}
	}
	// The assignments of one eval see each other; one alone has no order.
	out.Sequential = len(out.Sets) > 1
	c.add(out)
}

var commands map[string]func(*command) ([]plan.Stage, error)

func init() {
	commands = map[string]func(*command) ([]plan.Stage, error){
		"table": (*command).table, "fields": (*command).fields, "rename": (*command).rename,
		"sort": (*command).sort, "accum": (*command).accum, "autoregress": (*command).autoregress, "appendpipe": (*command).appendpipe,
		"head": (*command).head, "tail": (*command).head, "reverse": (*command).reverse,
		"dedup": (*command).dedup, "transaction": (*command).transaction, "top": (*command).top, "rare": (*command).top,
		"rex": (*command).rex, "regex": (*command).regex, "lookup": (*command).lookup,
		"inputlookup": (*command).appendLookup, "join": (*command).join, "append": (*command).append,
		"union": (*command).union, "bin": (*command).bin, "bucket": (*command).bin,
		"mvexpand": (*command).mvexpand, "fillnull": (*command).fillnull, "convert": (*command).convert,
		"spath": (*command).spath, "stats": (*command).stats, "eventstats": (*command).stats,
		"streamstats": (*command).stats, "chart": (*command).chart, "timechart": (*command).chart,
		"addtotals":  (*command).addtotals,
		"iplocation": (*command).iplocation, "makemv": (*command).makemv, "return": (*command).returned,
		"map": (*command).mapCmd, "anomalydetection": (*command).anomalydetection, "transpose": (*command).transpose,
		"untable": (*command).untable, "cluster": (*command).cluster, "trendline": (*command).trendline,
		"foreach": (*command).foreach, "predict": (*command).predict, "kmeans": (*command).kmeans,
		"xyseries": (*command).xyseries, "outputlookup": (*command).outputlookup, "outputcsv": (*command).outputcsv,
		"format": (*command).formatCmd,
	}
}

// splCommands are the commands of the search reference that no handler reads.
var splCommands = setOf(strings.Fields(`abstract accum addcoltotals addinfo addtotals analyzefields anomalies anomalousvalue
anomalydetection appendcols appendpipe arules associate audit autoregress bucketdir cluster cofilter collect concurrency
contingency correlate datamodelsimple dbinspect delete delta diff erex extract kv fields fieldsummary filldown findtypes
folderize foreach format fromjson gauge geom geomfilter geostats highlight iconify inputcsv kmeans kvform
localize localop makecontinuous map mcollect meventcollect mpreview msearch multikv mvcombine nomv outlier outputcsv predict
outputlookup outputtext overlap rangemap redistribute reltime replace require return reverse rtorder run script scrub
selfjoin sendalert sendemail set setfields sichart sirare sistats sitimechart sitop strcat tags tags timewrap tojson transaction
transpose trendline tscollect typeahead typelearner typer uniq untable x11 xmlkv xmlunescape xpath xyseries`))

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// unmapped keeps a command that no handler reads. A word that is no command is
// text that is not SPL, unless it takes options as a command of an app does.
func (c *command) unmapped() {
	options := len(c.toks) > 1 && c.toks[0].kind == tWord && c.toks[1].op("=")
	switch {
	case splCommands[c.name]:
		c.keep(plan.NotMapped, c.name)
	case options:
		c.keep(plan.External, c.name)
	default:
		c.keep(plan.Unreadable, "unknown-command")
	}
}
