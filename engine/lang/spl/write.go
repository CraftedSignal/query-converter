package spl

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	// lineBreak separates the lines one source step is written as.
	lineBreak   = "\n| "
	placeholder = "index=YOUR_INDEX"
)

// Write renders a plan in SPL.
func Write(q *plan.Query) plan.Result {
	q = arranged(q)
	// Turning a join round moves the steps before it into a subsearch, where
	// a step that is kept as text would be lost. It is done only where
	// everything is written.
	other, notes := turned(q)
	if other != q {
		if out := write(other, notes); !slices.ContainsFunc(out.Carried, kept) {
			return out
		}
	}
	return write(q, nil)
}

// kept reports a part of the query that is kept as text and changes results.
func kept(c plan.Carried) bool {
	return c.Reason != plan.DataSource && c.Reason != plan.Comment && c.Reason != plan.Metadata
}

func write(q *plan.Query, joinNotes map[plan.Span]string) plan.Result {
	// The writer state holds the query the skeleton works on, which has the
	// bindings inlined; it is set on the first call.
	out := &printer{lang: q.Lang, joinNotes: joinNotes}
	return emit.WritePipe(emit.Dialect{
		Lang:   plan.SPL,
		Source: out.source,
		Rows:   true,
		Placeholder: func(n, total int) string {
			if total == 1 {
				return placeholder
			}
			return placeholder + "_" + itoa(n)
		},
		Step: out.step,
	}, q)
}

// printer writes one query.
type printer struct {
	// inside is why the last sub-query of a condition could not be written.
	inside *emit.Cannot
	w      *emit.Writer
	// lang is the language of the query.
	lang string
	// ends names, per written sequence with a limit behind it, the column
	// that holds the time of its last event.
	ends map[plan.Span]string
	// stages and at locate the stage being written in its pipeline, for
	// plan.Present. stages is nil for a stage made up here.
	stages []plan.Stage
	// source holds the same stages as the query has them: what is known of a
	// field without what writing them fills.
	came []plan.Stage
	// from is what the pipeline of that stage reads.
	from *plan.Source
	at   int
	// kinds is what the columns hold at the stage being written.
	kinds kinds
	// joinNotes is what is to be said of the columns of a join, per join.
	joinNotes map[plan.Span]string
	// nested counts the subsearches being written; they stand on one line.
	nested int
}

// br separates two commands.
func (p *printer) br() string {
	if p.nested > 0 {
		return " | "
	}
	return lineBreak
}

// pipeline writes a subsearch.
func (p *printer) pipeline(sub *plan.Pipeline) (string, *emit.Cannot) {
	p.nested++
	defer func() { p.nested-- }()
	return p.w.Sub(sub)
}

func (p *printer) foreign() bool { return p.lang != plan.SPL }

func (p *printer) note(span plan.Span, code, message string) {
	p.w.Note(span, code, "%s", message)
}

// present reports whether every row at the stage being written has the field.
func (p *printer) present(name string) bool {
	return p.stages != nil && plan.Present(p.stages, p.at, name)
}

// find returns the pipeline below root for which is reports true.
func find(root *plan.Pipeline, is func(*plan.Pipeline) bool) *plan.Pipeline {
	if root == nil {
		return nil
	}
	for _, p := range append([]*plan.Pipeline{root}, subPipelines(root, nil)...) {
		if is(p) {
			return p
		}
	}
	return nil
}

func (p *printer) locate(st plan.Stage) {
	p.stages, p.at = nil, 0
	find(p.w.Query().Root, func(pipe *plan.Pipeline) bool {
		for i, s := range pipe.Stages {
			if s == st {
				p.stages, p.came, p.at = asWritten(pipe.Stages), pipe.Stages, i
				p.from = pipe.Source
				return true
			}
		}
		return false
	})
	if p.stages != nil {
		return
	}
	// A part of a filter stands where the filter does.
	if part, ok := st.(*plan.Filter); ok {
		find(p.w.Query().Root, func(pipe *plan.Pipeline) bool {
			for i, s := range pipe.Stages {
				if f, ok := s.(*plan.Filter); ok && f.Span == part.Span {
					p.stages, p.came, p.at, p.from = asWritten(pipe.Stages), pipe.Stages, i, pipe.Source
					return true
				}
			}
			return false
		})
	}
}

// asWritten gives the stages as they are spelled, which tells what a later
// step knows about its fields.
func asWritten(stages []plan.Stage) []plan.Stage {
	out := append([]plan.Stage(nil), stages...)
	for i, st := range out {
		if f, ok := st.(*plan.Filter); ok && has(f.Cond, func(e plan.Expr) bool { _, network := networksOf(e); return network }) {
			out[i] = &plan.Filter{Span: f.Span, Cond: prepared(f.Cond)}
		}
		// A grouping that keeps the rows without a key is written with those
		// keys filled: from there on they have a value.
		if a, ok := st.(*plan.Aggregate); ok && a.KeepMissing {
			filled := *a
			filled.KeepMissing = false
			out[i] = &filled
		}
		// The rows a union adds are written the same way.
		if u, ok := st.(*plan.Union); ok {
			copied := *u
			copied.Branches = nil
			for _, branch := range u.Branches {
				b := *branch
				b.Stages = asWritten(b.Stages)
				copied.Branches = append(copied.Branches, &b)
			}
			out[i] = &copied
		}
	}
	return out
}

// source writes the start of a pipeline, with the first filter when it can
// stand there.
func (p *printer) source(s *plan.Source, lead *plan.Filter, w *emit.Writer) (string, bool, *emit.Cannot) {
	p.w = w
	pipe := find(w.Query().Root, func(x *plan.Pipeline) bool { return x.Source == s })
	var group []plan.Stage
	if pipe != nil {
		if groups := plan.Groups(pipe.Stages); len(groups) > 0 {
			group = groups[0]
		}
	}
	// The skeleton may hand over a copy of the pipeline, which the query
	// does not hold; its leading filter is all there is to know then.
	if pipe == nil && lead != nil {
		group = []plan.Stage{lead}
	}
	head := ""
	if s.Kind == plan.SourceRows {
		text, no := rowsData(s)
		return text, false, no
	}
	switch o := s.Origin; {
	case o != nil && o.Lang == plan.SPL:
		first, _, _ := strings.Cut(o.Text, " ")
		switch {
		case strings.HasPrefix(o.Text, "datamodel="):
			return p.tstats(o.Text, group)
		case o.Reason != plan.DataSource || first == "inputlookup" || first == "from" || stored[strings.ToLower(first)]:
			head = "| " + o.Text
			// An inputlookup names its own WHERE in the text.
			own := len(group) > 0 && group[0].Pos() == s.Span && !s.Span.Empty()
			return head, own, nil
		}
		head = "search " + o.Text
	case s.Kind == plan.SourceUnion:
		head = "| union"
		for _, sub := range s.Sub {
			text, no := p.pipeline(sub)
			if no != nil {
				return "", false, no
			}
			head += " [" + text + "]"
		}
		return head, false, nil
	default:
		names := w.Placeholders(s)
		if own := p.writtenPlaceholder(s, pipe); own != "" {
			names = []string{own}
		}
		head = "search " + names[0]
		if len(names) > 1 {
			head = "search (" + strings.Join(names, " OR ") + ")"
		}
	}
	if len(group) == 0 {
		return head, false, nil
	}
	first, ok := group[0].(*plan.Filter)
	if !ok || (lead == nil && len(group) == 1) {
		return head, false, nil
	}
	p.locate(first)
	if typed, ok := p.enter(first).(*plan.Filter); ok {
		first = typed
	}
	text, rest, no := p.leadFilter(prepared(first.Cond))
	if no != nil {
		return head, false, nil
	}
	if text != "" {
		head += " " + text
	}
	if rest != "" {
		head += p.br() + rest
	}
	if len(group) > 1 {
		more, no := p.step(group[1:], w)
		if no != nil {
			return "search " + strings.TrimPrefix(head, "search "), false, nil
		}
		head += p.br() + more
	}
	return head, true, nil
}

// numbered is a search that opens with one of several placeholders.
var numbered = regexp.MustCompile(`^[\s\[|]*search (index=YOUR_INDEX_[0-9]+)\b`)

// writtenPlaceholder returns the numbered placeholder an SPL query already
// has for a source that states nothing. The plan does not keep the number
// (R8a), so writing SPL again takes it from the text.
func (p *printer) writtenPlaceholder(s *plan.Source, pipe *plan.Pipeline) string {
	text := p.w.Query().Text
	if p.foreign() || s.Kind != plan.SourceNone || s.Origin != nil || pipe == nil || pipe.Start < 0 || pipe.Start > pipe.End || pipe.End > len(text) {
		return ""
	}
	own := text[pipe.Start:pipe.End]
	// Comments before the first command belong to the text, not to the source.
	own = strings.TrimSpace(comments.ReplaceAllString(own, ""))
	if m := numbered.FindStringSubmatch(own); m != nil {
		return m[1]
	}
	return ""
}

var comments = regexp.MustCompile("(?s)```.*?```")

// step writes the stages of one source step.
func (p *printer) step(group []plan.Stage, w *emit.Writer) (string, *emit.Cannot) {
	p.w = w
	var lines []string
	for _, st := range group {
		p.locate(st)
		text, no := p.stage(st)
		if no != nil {
			return "", no
		}
		if text != "" {
			lines = append(lines, text)
		}
	}
	return strings.Join(lines, p.br()), nil
}

// tstats writes a data model source together with the WHERE, the filled
// fields and the aggregation that were read with it.
func (p *printer) tstats(origin string, group []plan.Stage) (string, bool, *emit.Cannot) {
	no := emit.No(plan.NotMapped, "tstats")
	var cond plan.Expr
	var agg *plan.Aggregate
	fill := ""
	for _, st := range group {
		switch x := st.(type) {
		case *plan.Filter:
			if cond != nil || agg != nil {
				return "", false, no
			}
			cond = x.Cond
		case *plan.Extend:
			value, _, ok := fillValue(x)
			if !ok || value.Kind != plan.String {
				return "", false, no
			}
			fill = " fillnull_value=" + word(value.Text)
		case *plan.Aggregate:
			agg = x
		default:
			return "", false, no
		}
	}
	if agg == nil || agg.Scope != plan.PerGroup || agg.KeepMissing {
		return "", false, no
	}
	aggs, after, c := p.aggregates(agg)
	if c != nil || len(after) > 0 {
		return "", false, no
	}
	var keys []string
	for _, k := range agg.Keys {
		name := column(k.Name)
		if value, ok := filled(k); ok {
			// fillnull_value fills every grouping field alike.
			option := " fillnull_value=" + word(value)
			if fill != "" && fill != option {
				return "", false, no
			}
			fill = option
		} else if k.Value != nil {
			if call, ok := k.Value.(*plan.Call); ok && call.Fn == plan.FnBin && len(call.Args) == 2 && sameField(call.Args[0], k.Name) {
				size, ok := spanOf(call.Args[1])
				if !ok {
					return "", false, no
				}
				name += " span=" + size
			} else if !sameField(k.Value, k.Name) {
				return "", false, no
			}
		}
		keys = append(keys, name)
	}
	head := "| tstats" + fill
	if aggs != "" {
		head += " " + aggs
	}
	head += " from " + origin
	if cond != nil {
		text, ok := p.search(plan.Regroup(cond))
		if !ok {
			return "", false, no
		}
		head += " where " + text.text
	}
	if len(keys) > 0 {
		head += " BY " + strings.Join(keys, " ")
	}
	return head, true, nil
}

// sameField reports whether e reads the field called name.
func sameField(e plan.Expr, name string) bool {
	switch x := e.(type) {
	case *plan.Field:
		return x.Name == name
	case *plan.EventTime:
		return name == plan.TimeName
	}
	return false
}

// filled reports a grouping field whose missing values are filled with one
// text.
func filled(k plan.Key) (string, bool) {
	c, ok := k.Value.(*plan.Call)
	if !ok || c.Fn != plan.FnCoalesce || len(c.Args) != 2 || !sameField(c.Args[0], k.Name) {
		return "", false
	}
	l, ok := c.Args[1].(*plan.Lit)
	if !ok || l.Kind != plan.String {
		return "", false
	}
	return l.Text, true
}

// rowsData writes rows given in the query as the data of makeresults, in
// JSON, which keeps a number apart from text.
func rowsData(s *plan.Source) (string, *emit.Cannot) {
	var rows []string
	for _, row := range s.Rows {
		if len(row) != len(s.Names) {
			return "", emit.No(plan.NotMapped, "rows")
		}
		cells := make([]string, len(row))
		for i, cell := range row {
			l, ok := cell.(*plan.Lit)
			if !ok {
				return "", emit.No(plan.NotMapped, "rows")
			}
			value := ""
			switch {
			case l.Kind == plan.Null:
				value = "null"
			case l.Kind == plan.Bool:
				value = l.Text
			case number(l) && json.Valid([]byte(l.Text)):
				value = l.Text
			case l.Kind == plan.String:
				value = jsonString(l.Text)
			default:
				return "", emit.No(plan.NotMapped, "rows")
			}
			cells[i] = jsonString(s.Names[i]) + ":" + value
		}
		rows = append(rows, "{"+strings.Join(cells, ",")+"}")
	}
	if len(rows) == 0 || len(s.Names) == 0 {
		return "", emit.No(plan.NotMapped, "rows")
	}
	return "| makeresults format=json data=" + quote("["+strings.Join(rows, ",")+"]"), nil
}

func jsonString(s string) string {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // text always encodes
	return strings.TrimSuffix(out.String(), "\n")
}
