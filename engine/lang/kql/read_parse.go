package kql

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The pieces of a simple parse pattern as a regular expression: text between
// columns is matched lazily, a last column takes the rest.
const (
	reDotAll   = "(?s)"
	reSkip     = ".*?"
	reCapture  = "(.*?)"
	reCaptureR = "(.*)"
	reWhole    = `(-?\d+)`
)

// parse reads "parse value with * "text" name * …" as an Extract: in simple
// mode the text is literal, in regex mode it is a regular expression. A typed
// column is converted by a step of its own. matched (parse-where) keeps the
// rows that match only.
func (p *parser) parse(span plan.Span, matched bool) []plan.Stage {
	opts := p.options()
	kind := opts["kind"]
	// relaxed differs only in converting each typed column on its own, which is
	// what a conversion after the match does.
	if kind != "" && kind != "simple" && kind != "relaxed" && kind != "regex" {
		p.notMapped()
	}
	delete(opts, "kind")
	if len(opts) > 0 {
		p.notMapped()
	}
	with := p.find(p.pos, p.end, "with")
	if with >= p.end {
		p.fail()
	}
	head := p.sub(p.pos, with)
	out := &plan.Extract{Span: span, From: head.expr().value()}
	if !head.done() {
		head.fail()
	}
	p.pos = with + 1
	// open: a column waits for the text that ends it; skip: a "*" was read.
	skip := p.accept("*")
	leadStar := skip
	open, literals := false, 0
	var re, anchor strings.Builder
	anchor.WriteString(reDotAll)
	var types []plan.Assign
	wholeNumber := false // the open column is of a whole number type
	for !p.done() {
		switch t := p.peek(); {
		case t.kind == tString:
			p.pos++
			// Kusto matches from the start of the text.
			if literals == 0 && len(out.Names) == 0 && !leadStar && kind != "regex" {
				anchor.WriteString("^")
				p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "parse matches from the start of the text, so a pattern that starts with text starts there."))
			}
			text := regexp.QuoteMeta(t.text)
			if kind == "regex" {
				compiled, err := regexp.Compile(t.text)
				if err != nil || compiled.NumSubexp() > 0 {
					p.notMapped() // its groups would count as columns
				}
				text = "(?:" + t.text + ")"
			}
			if open {
				re.WriteString(reCapture)
				open = false
			} else if skip && literals > 0 {
				re.WriteString(reSkip)
			}
			re.WriteString(text)
			skip = false
			literals++
		case t.text == "*":
			p.pos++
			// A whole number ends with its digits; any other column that a
			// "*" follows has no end a pattern can state.
			if open && wholeNumber {
				re.WriteString(reWhole)
				open = false
			}
			if open {
				p.notMapped()
			}
			skip = true
		default:
			name := p.name()
			wholeNumber = false
			// A column must follow text directly, or start the value.
			if open || skip || literals == 0 && len(out.Names) > 0 {
				p.notMapped()
			}
			if literals == 0 {
				anchor.WriteString("^")
			}
			if p.accept(":") {
				typ := p.next().text
				fn, ok := conversions[typ]
				if !ok {
					p.notMapped()
				}
				wholeNumber = fn == plan.FnToInt
				if typ != "string" && fn != "" {
					call := &plan.Call{Span: span, Fn: fn, Native: typ, Lang: plan.KQL, Args: []plan.Expr{plan.F(name)}}
					types = append(types, plan.Assign{Span: span, Name: name, Value: call})
					p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "function-nuance", "parse reads %s as %s; here the text is converted after the match.", name, typ))
				}
			}
			out.Names = append(out.Names, name)
			open = true
		}
	}
	if open {
		re.WriteString(reCaptureR)
	}
	if len(out.Names) == 0 {
		p.notMapped()
	}
	out.Regex = anchor.String() + re.String()
	var stages []plan.Stage
	if matched {
		stages = append(stages, &plan.Filter{Span: span, Cond: &plan.Match{Span: span, Kind: plan.Regex, X: out.From, Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: out.Regex}, Flavor: plan.KQL}})
	}
	stages = append(stages, out)
	if types != nil {
		stages = append(stages, &plan.Extend{Span: span, Sets: types})
	}
	return stages
}
