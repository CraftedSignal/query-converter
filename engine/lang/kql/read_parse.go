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
)

// parse reads "parse value with * "text" name * …" as an Extract. Only the
// forms whose matching a regular expression states exactly are read: simple
// mode, a leading "*", text columns, and text after every column but the last.
func (p *parser) parse(span plan.Span) plan.Stage {
	opts := p.options()
	if kind, ok := opts["kind"]; ok && kind != "simple" {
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
	if !p.accept("*") {
		p.notMapped() // where the first text may start is not settled
	}
	var re strings.Builder
	re.WriteString(reDotAll)
	// open: a column waits for the text that ends it; skip: a "*" was read.
	open, skip, literals := false, false, 0
	for !p.done() {
		switch t := p.peek(); {
		case t.kind == tString:
			p.pos++
			if open {
				re.WriteString(reCapture)
				open = false
			} else if skip && literals > 0 {
				re.WriteString(reSkip)
			}
			re.WriteString(regexp.QuoteMeta(t.text))
			skip = false
			literals++
		case t.text == "*":
			p.pos++
			if open {
				p.notMapped()
			}
			skip = true
		default:
			name := p.name()
			if p.accept(":") {
				if kind := p.next().text; kind != "string" {
					p.notMapped() // a value that does not convert changes the match
				}
			}
			// A column must follow text directly.
			if open || skip || literals == 0 {
				p.notMapped()
			}
			p.r.assigned[name] = true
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
	out.Regex = re.String()
	return out
}
