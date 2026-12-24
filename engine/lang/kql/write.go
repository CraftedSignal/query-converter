package kql

import (
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Write renders a plan as KQL.
func Write(q *plan.Query) plan.Result {
	var around map[*plan.Let]letComments
	if q.Lang == plan.KQL {
		q, around = forRewrite(q)
	}
	// A step that could not be written says nothing about which rows are left
	// for the steps after it.
	lost := false
	refused := map[plan.Stage]bool{}
	return emit.WritePipe(emit.Dialect{
		Lang: plan.KQL,
		Rows: true,
		Source: func(s *plan.Source, _ *plan.Filter, w *emit.Writer) (string, bool, *emit.Cannot) {
			return writeSource(s, w)
		},
		Placeholder: placeholderName,
		Step: func(group []plan.Stage, w *emit.Writer) (string, *emit.Cannot) {
			text, no := writeStep(group, w, lost, refused)
			lost = lost || no != nil
			if no != nil {
				for _, st := range group {
					refused[st] = true
				}
			}
			return text, no
		},
		Let: func(let *plan.Let, w *emit.Writer) (string, *emit.Cannot) {
			text, no := writeLet(let, w)
			if no != nil {
				return "", no
			}
			return around[let].wrap(text), nil
		},
		Declare: declare,
	}, q)
}

func placeholderName(n, total int) string {
	if total <= 1 {
		return placeholderBase
	}
	return placeholderBase + "_" + strconv.Itoa(n)
}

// noEquivalent lists the commands of other languages that no KQL query can
// say: they write data, send messages, call a product API or run a search per
// row, and SPL transaction groups events by start and end conditions.
var noEquivalent = map[string]map[string]bool{
	plan.SPL: words("transaction outputlookup outputcsv collect sendemail sendalert delete map rest"),
}

func declare(lang, what string) plan.Reason {
	if noEquivalent[lang][what] {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}

// forRewrite prepares a KQL plan for writing: a comment inside text that is
// written back verbatim is already in that text, and a let that could not be
// read gets back the semicolon that ends it.
func forRewrite(q *plan.Query) (*plan.Query, map[*plan.Let]letComments) {
	c := *q
	var verbatim []plan.Span
	pipes := []*plan.Pipeline{q.Root}
	c.Lets = make([]*plan.Let, len(q.Lets))
	for i, let := range q.Lets {
		c.Lets[i] = let
		if o := let.Opaque; o != nil && o.Lang == plan.KQL {
			verbatim = append(verbatim, o.Span)
			opaque := *o
			if strings.Contains(o.Text[strings.LastIndexByte(o.Text, '\n')+1:], "//") {
				opaque.Text += "\n"
			}
			opaque.Text += ";"
			changed := *let
			changed.Opaque = &opaque
			c.Lets[i] = &changed
		}
		pipes = append(pipes, let.Table)
	}
	for len(pipes) > 0 {
		p := pipes[len(pipes)-1]
		pipes = pipes[:len(pipes)-1]
		if p == nil {
			continue
		}
		if s := p.Source; s != nil {
			if s.Origin != nil && s.Origin.Lang == plan.KQL {
				verbatim = append(verbatim, s.Origin.Span)
			}
			if wrapped(s) != nil {
				verbatim = append(verbatim, s.Span)
			}
			pipes = append(pipes, s.Sub...)
		}
		for _, st := range p.Stages {
			switch x := st.(type) {
			case *plan.Opaque:
				if x.Lang == plan.KQL && !x.Carrier {
					verbatim = append(verbatim, x.Span)
				}
			case *plan.Extract:
				if isParse(q.Text, x.Span) {
					verbatim = append(verbatim, x.Span)
				}
			}
			pipes = append(pipes, plan.SubPipelines(st)...)
		}
	}
	c.Blocks = nil
	for _, block := range q.Blocks {
		inside := false
		if block.Reason == plan.Comment && !block.Carrier {
			for _, span := range verbatim {
				inside = inside || span.Start <= block.Start && block.End <= span.End
			}
		}
		if !inside {
			c.Blocks = append(c.Blocks, block)
		}
	}
	return &c, placeComments(&c, q.Root)
}

// letComments are the comment lines that stand before and after a let.
type letComments struct{ before, after []string }

func (l letComments) wrap(text string) string {
	lines := append(append(append([]string(nil), l.before...), text), l.after...)
	return strings.Join(lines, "\n")
}

// placeComments keeps the comments between lets where they were: the skeleton
// would put all comments before the data source above the first let.
func placeComments(q *plan.Query, root *plan.Pipeline) map[*plan.Let]letComments {
	if len(q.Lets) == 0 || root.Source == nil {
		return nil
	}
	around := make([]letComments, len(q.Lets))
	// Without a data source every comment would go below the lets.
	from, to := q.Lets[0].Span.End, root.Source.Span.Start
	if root.Source.Span.Empty() {
		from, to = 1, len(q.Text)
	}
	var blocks []*plan.Opaque
	for _, block := range q.Blocks {
		at := -1
		if block.Reason == plan.Comment && !block.Carrier && !strings.Contains(block.Text, "\n") &&
			block.Start >= from && block.Start <= to {
			at = 0
			for i, let := range q.Lets {
				if block.Start >= let.Span.End {
					at = i
				}
			}
		}
		text := ""
		if at >= 0 {
			text = carry.Encode(plan.KQL, plan.CarriedOf(block))
		}
		switch {
		case text == "":
			blocks = append(blocks, block)
		case block.Start < q.Lets[0].Span.Start:
			around[0].before = append(around[0].before, text)
		case at+1 < len(q.Lets):
			around[at+1].before = append(around[at+1].before, text)
		default:
			around[at].after = append(around[at].after, text)
		}
	}
	q.Blocks = blocks
	out := map[*plan.Let]letComments{}
	for i, let := range q.Lets {
		if o := let.Opaque; o != nil && o.Lang == plan.KQL {
			opaque := *o
			opaque.Text = around[i].wrap(o.Text)
			changed := *let
			changed.Opaque = &opaque
			q.Lets[i] = &changed
			continue
		}
		out[let] = around[i]
	}
	return out
}

func isParse(text string, span plan.Span) bool {
	return !span.Empty() && span.End <= len(text) && strings.HasPrefix(text[span.Start:span.End], "parse")
}

// wrapped returns the one input of a source that the reader put around text
// it cannot read.
func wrapped(s *plan.Source) *plan.Source {
	if s.Kind != plan.SourceUnion || len(s.Sub) != 1 || len(s.Sub[0].Stages) > 0 {
		return nil
	}
	inner := s.Sub[0].Source
	if inner.Kind != plan.SourceOpaque || inner.Origin == nil || inner.Origin.Lang != plan.KQL {
		return nil
	}
	return inner
}

// writeSource writes the start of a pipeline.
// columnTypes are the Kusto types of literal values.
var columnTypes = map[plan.LitKind]string{
	plan.String: "string", plan.Int: "long", plan.Float: "real", plan.Bool: "bool",
	plan.Time: "datetime", plan.Duration: "timespan",
}

// datatable writes rows that the query holds. A column of mixed or unknown
// values is dynamic.
func datatable(s *plan.Source, w *emit.Writer) (string, *emit.Cannot) {
	c := newSpeller(w)
	columns := make([]string, len(s.Names))
	for i, name := range s.Names {
		kind := ""
		for _, row := range s.Rows {
			lit, ok := row[i].(*plan.Lit)
			if !ok {
				return "", emit.No(plan.NotMapped, "datatable")
			}
			switch next := columnTypes[lit.Kind]; {
			case lit.Kind == plan.Null || next == kind:
			case kind == "":
				kind = next
			case kind == "long" && next == "real" || kind == "real" && next == "long":
				kind = "real"
			default:
				kind = "dynamic"
			}
		}
		if kind == "" {
			kind = "dynamic"
		}
		columns[i] = columnName(name) + ":" + kind
	}
	var values []string
	for _, row := range s.Rows {
		for _, v := range row {
			values = append(values, c.value(v))
		}
	}
	return "datatable(" + strings.Join(columns, ", ") + ")[" + strings.Join(values, ", ") + "]", c.no
}

func writeSource(s *plan.Source, w *emit.Writer) (string, bool, *emit.Cannot) {
	if o := s.Origin; o != nil && o.Lang == plan.KQL {
		return o.Text, false, nil
	}
	if s.Kind == plan.SourceRows {
		text, no := datatable(s, w)
		return text, false, no
	}
	if s.Kind == plan.SourceUnion {
		// Text in brackets or behind union is written as it was.
		if inner := wrapped(s); inner != nil {
			if text := w.Text(s.Span); w.Query().Lang == plan.KQL && text != "" {
				return text, false, nil
			}
			return "(" + inner.Origin.Text + ")", false, nil
		}
		parts := make([]string, len(s.Sub))
		for i, sub := range s.Sub {
			part, no := branch(sub, w)
			if no != nil {
				return "", false, no
			}
			parts[i] = part
		}
		return "union " + strings.Join(parts, ", "), false, nil
	}
	// A placeholder of the query itself keeps its number.
	if written := w.Text(s.Span); w.Query().Lang == plan.KQL && placeholder.MatchString(written) {
		return written, false, nil
	}
	names := w.Placeholders(s)
	if len(names) > 1 {
		return "union " + strings.Join(names, ", "), false, nil
	}
	if len(names) == 0 {
		return placeholderBase, false, nil
	}
	return names[0], false, nil
}

// subquery writes a nested pipeline on one line.
func subquery(p *plan.Pipeline, w *emit.Writer) (string, *emit.Cannot) {
	text, no := w.Sub(p)
	if no != nil {
		return "", no
	}
	return strings.ReplaceAll(text, "\n| ", " | "), nil
}

// branch writes one input of union: a table by name, a pipeline in brackets.
func branch(p *plan.Pipeline, w *emit.Writer) (string, *emit.Cannot) {
	text, no := subquery(p, w)
	if no != nil {
		return "", no
	}
	// The written text decides, not the plan: a step carried beside the branch
	// leaves a bare name, which reads back without brackets.
	if strings.ContainsAny(text, " |\n\t") {
		text = "(" + text + ")"
	}
	return text, nil
}

func writeLet(let *plan.Let, w *emit.Writer) (string, *emit.Cannot) {
	c := newSpeller(w)
	var body string
	var no *emit.Cannot
	if let.Table != nil {
		body, no = subquery(let.Table, w)
	} else {
		body = c.value(let.Value)
		no = c.no
	}
	if no != nil {
		return "", no
	}
	if let.Params != nil {
		params := make([]string, len(let.Params))
		for i, p := range let.Params {
			params[i] = columnName(p.Name)
			if p.Type != "" {
				params[i] += ":" + p.Type
			}
			if p.Default != nil {
				params[i] += "=" + c.value(p.Default)
			}
		}
		if c.no != nil {
			return "", c.no
		}
		body = "(" + strings.Join(params, ", ") + ") { " + body + " }"
	}
	return "let " + columnName(let.Name) + " = " + body + ";", nil
}
