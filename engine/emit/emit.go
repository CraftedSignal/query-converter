// Package emit holds the parts every writer shares: the rule for what happens
// to a step the target cannot say, the placement of carried parts, data-source
// placeholders and notes. A language supplies only how to spell a source, a
// step and an expression.
//
// Two skeletons:
//
//   - WritePipe for pipeline languages (KQL, SPL). A step that cannot be
//     written becomes a carrier at its place and the later steps stay.
//   - WriteShape for languages with a fixed shape (Sigma, EQL, LEQL, FQL).
//     Steps are taken while they fit the shape; after the first step that
//     does not fit, only a filter that provably does not depend on the
//     carried steps is still taken.
package emit

import (
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Cannot says that a node cannot be written in the target language.
type Cannot struct {
	// Reason is plan.NoEquivalent when the language cannot say it and
	// plan.NotMapped when only the rule is missing.
	Reason plan.Reason
	// What names the construct: "join", "fn:geo_distance", "aggregate".
	What string
	// Atomic keeps the whole owning source step when no safe partial emission exists.
	Atomic bool
}

// No builds a Cannot.
func No(reason plan.Reason, what string) *Cannot { return &Cannot{Reason: reason, What: what} }

// NoAtomic refuses the owning step without partial-filter extraction.
func NoAtomic(reason plan.Reason, what string) *Cannot {
	return &Cannot{Reason: reason, What: what, Atomic: true}
}

// StepContext is emission evidence for one real stage in its actual pipeline.
// Unfaithful is an owned snapshot; the pipeline itself is borrowed read-only.
type StepContext struct {
	Pipeline   *plan.Pipeline
	Before     int
	Lost       bool
	Unfaithful map[plan.Stage]bool
	// Refused contains only actual real-group callback refusals. Older order
	// rules use this narrower evidence; a native note is not a refusal.
	Refused map[plan.Stage]bool
}

// Writer is the state of one translation that a language's functions use.
type Writer struct {
	q      *plan.Query
	source func(*plan.Source, *plan.Filter, *Writer) (string, bool, *Cannot)
	// rows: the language writes rows given in the query; see Dialect.Rows.
	rows bool
	step func([]plan.Stage, *Writer) (string, *Cannot)
	// placeholder spells a data-source placeholder; see Dialect.Placeholder.
	placeholder func(n, total int) string
	// declare is the language's Declare; see Dialect.Declare.
	declare func(lang, what string) plan.Reason
	lang    string
	notes   []plan.Note
	extra   []plan.Carried
	slots   map[string]int
	order   []string
	frame   *StepContext
}

// StepContext returns a snapshot, never the mutable frame map.
func (w *Writer) StepContext() StepContext {
	if w.frame == nil {
		return StepContext{}
	}
	out := *w.frame
	out.Unfaithful = make(map[plan.Stage]bool, len(w.frame.Unfaithful))
	for st, yes := range w.frame.Unfaithful {
		out.Unfaithful[st] = yes
	}
	out.Refused = make(map[plan.Stage]bool, len(w.frame.Refused))
	for st, yes := range w.frame.Refused {
		out.Refused[st] = yes
	}
	return out
}

func (w *Writer) enter(p *plan.Pipeline) func() {
	parent := w.frame
	w.frame = &StepContext{Pipeline: p, Unfaithful: map[plan.Stage]bool{}, Refused: map[plan.Stage]bool{}}
	return func() { w.frame = parent }
}

func (w *Writer) before(group []plan.Stage) {
	if w.frame == nil || len(group) == 0 {
		return
	}
	for i, st := range w.frame.Pipeline.Stages {
		if st == group[0] {
			w.frame.Before = i
			return
		}
	}
}

func (w *Writer) unfaithful(group []plan.Stage) {
	if w.frame == nil {
		return
	}
	w.frame.Lost = true
	for _, st := range group {
		w.frame.Unfaithful[st] = true
	}
}

// stepGroup is the sole owner of faithful-step evidence. Synthetic partial
// probes call the dialect directly and cannot commit their made-up stages.
func (w *Writer) stepGroup(group []plan.Stage) (string, *Cannot) {
	w.before(group)
	notes, extra := len(w.notes), len(w.extra)
	text, no := w.step(group, w)
	changed := no != nil || text == "" || len(w.notes) != notes
	for _, c := range w.extra[extra:] {
		changed = changed || c.Reason.Lossy()
	}
	if changed {
		w.unfaithful(group)
	}
	if no != nil && w.frame != nil {
		for _, st := range group {
			w.frame.Refused[st] = true
		}
	}
	return text, no
}

// Note records an assumption. See plan.Note for the codes.
func (w *Writer) Note(span plan.Span, code, format string, args ...any) {
	w.notes = append(w.notes, plan.Notef(span, code, format, args...))
}

// Text returns the source text of a span, "" for an empty or invalid span.
func (w *Writer) Text(span plan.Span) string {
	if span.Empty() || span.Start < 0 || span.End > len(w.q.Text) {
		return ""
	}
	return w.q.Text[span.Start:span.End]
}

// Query returns the query being written (after let inlining where the
// language has no bindings).
func (w *Writer) Query() *plan.Query { return w.q }

func slotKeys(s *plan.Source) []string {
	if s == nil {
		return []string{""}
	}
	switch s.Kind {
	case plan.SourceNamed:
		if len(s.Names) > 0 {
			lang := ""
			if s.Origin != nil {
				lang = s.Origin.Lang
			}
			keys := make([]string, len(s.Names))
			for i, name := range s.Names {
				keys[i] = lang + ":" + name
			}
			return keys
		}
		if s.Origin != nil {
			return []string{s.Origin.Lang + ":" + s.Origin.Text}
		}
	case plan.SourceOpaque, plan.SourceLet:
		if s.Origin != nil {
			return []string{s.Origin.Lang + ":" + s.Origin.Text}
		}
		return []string{"let:" + strings.Join(s.Names, ",")}
	}
	return []string{""}
}

// Placeholders returns this language's placeholders for a data source that it
// cannot name (it comes from another language, or the query has none): one
// per dataset of the source. The same dataset gets the same placeholder
// everywhere in the query.
func (w *Writer) Placeholders(s *plan.Source) []string {
	var out []string
	for _, key := range slotKeys(s) {
		n := w.slots[key]
		if n == 0 {
			n = 1
		}
		total := len(w.order)
		if total == 0 {
			total = 1
		}
		out = append(out, w.placeholder(n, total))
	}
	return out
}

// sourceCarried is the carried entry for a foreign data source, at any depth.
// When the query has several placeholders, the entry names its own.
func (w *Writer) sourceCarried(s *plan.Source) plan.Carried {
	c := plan.CarriedOf(s.Origin)
	c.Reason = declare(w.declare, c.Lang, c.Reason, c.What)
	if names := w.Placeholders(s); len(w.order) > 1 && len(names) == 1 && c.What == "" && c.Reason == plan.DataSource {
		c.What = names[0]
	}
	return c
}

func (w *Writer) reserve(p *plan.Pipeline) {
	if p == nil {
		return
	}
	if s := p.Source; s != nil {
		own := s.Origin != nil && s.Origin.Lang == w.lang
		if s.Kind == plan.SourceUnion {
			for _, sub := range s.Sub {
				w.reserve(sub)
			}
		} else if !own && (s.Kind != plan.SourceRows || !w.rows) {
			for _, key := range slotKeys(s) {
				if _, ok := w.slots[key]; !ok {
					w.order = append(w.order, key)
					w.slots[key] = len(w.order)
				}
			}
		}
	}
	for _, st := range p.Stages {
		for _, sub := range plan.SubPipelines(st) {
			w.reserve(sub)
		}
	}
}

// rowsInQuery names the part that is carried for rows a language cannot write.
const rowsInQuery = "rows"

// start writes the start of a pipeline with the language's Source. Rows that
// are written in the query go to a language that has words for them and to
// no other: its placeholder would stand for data the user has to name, and
// the rows would be gone.
func (w *Writer) start(s *plan.Source, lead *plan.Filter) (string, bool, *Cannot) {
	if s.Kind == plan.SourceRows && !w.rows {
		return "", false, No(plan.NotMapped, rowsInQuery)
	}
	return w.source(s, lead, w)
}

// lead returns the filter that starts a pipeline, when its first step is one.
func lead(p *plan.Pipeline) *plan.Filter {
	groups := plan.Groups(p.Stages)
	if len(groups) == 0 || len(groups[0]) != 1 {
		return nil
	}
	f, _ := groups[0][0].(*plan.Filter)
	return f
}

// Sub writes a nested pipeline (a join side, a union branch, a sub-query) on
// one line. It fails when any of its parts cannot be written: the caller then
// returns that Cannot for its own step.
func (w *Writer) Sub(p *plan.Pipeline) (string, *Cannot) {
	if p == nil || p.Source == nil {
		return "", No(plan.NotMapped, "sub-query")
	}
	defer w.enter(p)()
	text, usedLead, no := w.start(p.Source, lead(p))
	if no != nil {
		return "", no
	}
	if o := p.Source.Origin; o != nil && o.Lang != w.lang {
		w.extra = append(w.extra, w.sourceCarried(p.Source))
	}
	groups := plan.Groups(p.Stages)
	if usedLead {
		groups = groups[1:]
	}
	for _, group := range groups {
		w.before(group)
		if o := foreign(group, w.lang); o != nil {
			w.unfaithful(group)
			// A step that does not change the rows is carried beside the
			// step that holds this pipeline, which is then written without it.
			if len(group) == 1 && (o.Reason == plan.Display || o.Reason == plan.NoEffect) {
				c := plan.CarriedOf(o)
				c.Reason = declare(w.declare, o.Lang, o.Reason, o.What)
				w.extra = append(w.extra, c)
				continue
			}
			return "", No(lost(o.Reason), o.What)
		}
		if o, ok := group[0].(*plan.Opaque); ok && len(group) == 1 {
			text += " | " + o.Text
			continue
		}
		part, no := w.stepGroup(group)
		if no != nil {
			return "", no
		}
		if part == "" {
			return "", No(plan.NotMapped, "step")
		}
		text += " | " + part
	}
	return text, nil
}

// Inline writes a source-less child pipeline under a fresh evidence frame.
func (w *Writer) Inline(p *plan.Pipeline) (string, *Cannot) {
	if p == nil {
		return "", No(plan.NotMapped, "sub-query")
	}
	if p.Source != nil && p.Source.Kind != plan.SourceNone {
		return w.Sub(p)
	}
	defer w.enter(p)()
	var parts []string
	for _, group := range plan.Groups(p.Stages) {
		w.before(group)
		if o := foreign(group, w.lang); o != nil {
			w.unfaithful(group)
			return "", No(lost(o.Reason), o.What)
		}
		if o, ok := group[0].(*plan.Opaque); ok && len(group) == 1 {
			parts = append(parts, o.Text)
			continue
		}
		text, no := w.stepGroup(group)
		if no != nil {
			return "", no
		}
		if text == "" {
			return "", No(plan.NotMapped, "step")
		}
		parts = append(parts, strings.ReplaceAll(text, "\n| ", " | "))
	}
	return strings.Join(parts, " | "), nil
}

// Dialect is what a pipeline language gives WritePipe.
type Dialect struct {
	Lang string
	// Source writes the start of a pipeline. When the language joins a
	// leading filter to its source (SPL search terms), it may write lead too
	// and report that with usedLead; lead is nil when the pipeline does not
	// start with a filter.
	//
	// A source whose Origin is in this language is written back as Origin.Text.
	// Any other source is written with Writer.Placeholders.
	// Called with Kind SourceNone it must not fail.
	Source func(s *plan.Source, lead *plan.Filter, w *Writer) (text string, usedLead bool, no *Cannot)
	// Rows: the language has words for rows that are written in the query
	// (plan.SourceRows). Source is called with such a source only when this
	// is set; otherwise the rows are carried as a part that is not
	// translated, with the language's placeholder in their place.
	Rows bool
	// Placeholder spells the data-source placeholder number n (from 1) of a
	// query that needs total of them: KQL "Source" when total is 1 and
	// "Source_2" otherwise.
	Placeholder func(n, total int) string
	// Step writes one source step: the stages that share its span, in order.
	// The text has no leading pipe.
	Step func(group []plan.Stage, w *Writer) (string, *Cannot)
	// Let writes one binding as a statement. Nil for a language without
	// bindings: they are inlined before writing.
	Let func(let *plan.Let, w *Writer) (string, *Cannot)
	// Declare turns "no rule yet" into "this language cannot say it" for the
	// constructs of other languages that the lane has decided have no
	// equivalent. It returns the reason to report. May be nil.
	Declare func(lang, what string) plan.Reason
}

type piece struct {
	text string
	at   int // source position used to place comment blocks
}

func carriedStep(q *plan.Query, group []plan.Stage, reason plan.Reason, what string) plan.Carried {
	span := group[0].Pos()
	text := ""
	if !span.Empty() && span.End <= len(q.Text) {
		text = q.Text[span.Start:span.End]
	} else {
		parts := make([]string, len(group))
		for i, st := range group {
			parts[i] = plan.DumpStage(st)
		}
		text = strings.Join(parts, " | ")
	}
	return plan.Carried{Lang: q.Lang, Text: text, Reason: reason, What: what, Span: span}
}

// foreign returns the stage of a step that the language cannot write back as
// a step: an opaque stage in another language, one nobody could read, or a
// time range (the text of a test, not of a step). A step may hold such a
// stage beside others (a reader that understood only a part of it); the step
// is then carried whole.
func foreign(group []plan.Stage, lang string) *plan.Opaque {
	for _, st := range group {
		if o, ok := st.(*plan.Opaque); ok && (o.Lang != lang || o.Reason == plan.Unreadable || o.Reason == plan.TimeRange) {
			return o
		}
	}
	return nil
}

// lost is the reason for a step that is not written although it does more
// than its reason says: a step that holds a display-only part beside others,
// or inside a nested pipeline, is not display-only itself.
func lost(reason plan.Reason) plan.Reason {
	if reason.Lossy() {
		return reason
	}
	return plan.NotMapped
}

// carriedGroup is the carried entry for a step that has a foreign stage.
func carriedGroup(q *plan.Query, group []plan.Stage, o *plan.Opaque, reason plan.Reason) plan.Carried {
	if len(group) == 1 {
		c := plan.CarriedOf(o)
		c.Reason = reason
		return c
	}
	return carriedStep(q, group, lost(reason), o.What)
}

func named(text, name string) bool {
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	for at := 0; ; {
		i := strings.Index(text[at:], name)
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(name)
		if (start == 0 || !word(text[start-1])) && (end == len(text) || !word(text[end])) {
			return true
		}
		at = end
	}
}

// context returns the bindings of q that a carried part still names although
// they are no longer in the output (their value was put where it is used).
// Such a binding is kept as a comment, so that the carried text stays
// complete. A binding named by a kept binding is kept too.
func context(q *plan.Query, carried []plan.Carried) []plan.Carried {
	var texts []string
	have := map[plan.Span]bool{}
	for _, c := range carried {
		have[c.Span] = true
		if c.Lang == q.Lang && c.Reason != plan.Comment && c.Reason != plan.DataSource {
			texts = append(texts, c.Text)
		}
	}
	text := func(let *plan.Let) string {
		if let.Span.Empty() || let.Span.End > len(q.Text) {
			return ""
		}
		return q.Text[let.Span.Start:let.Span.End]
	}
	keep := map[*plan.Let]bool{}
	for grew := true; grew; {
		grew = false
		for _, let := range q.Lets {
			body := text(let)
			if keep[let] || have[let.Span] || body == "" {
				continue
			}
			for _, t := range texts {
				if named(t, let.Name) {
					keep[let], grew = true, true
					texts = append(texts, body)
					break
				}
			}
		}
	}
	var out []plan.Carried
	for _, let := range q.Lets {
		if keep[let] {
			out = append(out, plan.Carried{Lang: q.Lang, Text: text(let), Reason: plan.Comment, What: "let", Span: let.Span})
		}
	}
	return out
}

func declare(d func(string, string) plan.Reason, lang string, reason plan.Reason, what string) plan.Reason {
	if d != nil && reason == plan.NotMapped {
		if r := d(lang, what); r != "" {
			return r
		}
	}
	return reason
}

// whole returns q with a root pipeline and a source, so that the skeletons
// need no nil checks. A query without them gets empty ones.
func whole(q *plan.Query) *plan.Query {
	if q.Root != nil && q.Root.Source != nil {
		return q
	}
	c := *q
	root := plan.Pipeline{}
	if q.Root != nil {
		root = *q.Root
	}
	root.Source = &plan.Source{Kind: plan.SourceNone}
	c.Root = &root
	return &c
}

// prepare inlines bindings for a language without them and returns the query
// to write plus the carried entries for bindings that stay behind.
func prepare(q *plan.Query, hasLets bool) (*plan.Query, []plan.Carried, map[string]bool) {
	if hasLets || len(q.Lets) == 0 {
		return q, nil, nil
	}
	in := plan.InlineLets(q)
	var carried []plan.Carried
	text := func(let *plan.Let) string {
		if let.Span.Empty() || let.Span.End > len(q.Text) {
			return "let " + let.Name
		}
		return q.Text[let.Span.Start:let.Span.End]
	}
	for _, let := range in.Unused {
		carried = append(carried, plan.Carried{Lang: q.Lang, Text: text(let), Reason: plan.Comment, What: "unused-let", Span: let.Span})
	}
	for _, let := range in.Query.Lets {
		reason := plan.NotMapped
		if let.Opaque != nil {
			reason = let.Opaque.Reason
		}
		carried = append(carried, plan.Carried{Lang: q.Lang, Text: text(let), Reason: reason, What: "let", Span: let.Span})
	}
	return in.Query, carried, plan.LetNames(in.Query)
}

// WritePipe writes q in a pipeline language.
func WritePipe(d Dialect, q *plan.Query) plan.Result {
	work, carried, kept := prepare(whole(q), d.Let != nil)
	w := &Writer{q: work, source: d.Source, rows: d.Rows, step: d.Step, placeholder: d.Placeholder, declare: d.Declare, lang: d.Lang, slots: map[string]int{}}
	w.reserve(work.Root)
	if d.Let != nil {
		for _, let := range work.Lets {
			w.reserve(let.Table)
		}
	}

	var top, body []piece
	carry1 := func(c plan.Carried) string {
		carried = append(carried, c)
		return carry.Encode(d.Lang, c)
	}
	for i := range carried {
		top = append(top, piece{text: carry.Encode(d.Lang, carried[i]), at: carried[i].Span.Start})
	}

	// Bindings, for a language that has them.
	if d.Let != nil {
		for _, let := range work.Lets {
			mark := len(w.notes)
			text, no := "", (*Cannot)(nil)
			if let.Opaque != nil {
				if let.Opaque.Lang == d.Lang {
					text = let.Opaque.Text
				} else {
					no = No(let.Opaque.Reason, "let")
				}
			} else {
				text, no = d.Let(let, w)
			}
			if no != nil || text == "" {
				w.notes = w.notes[:mark]
				if no == nil {
					no = No(plan.NotMapped, "let")
				}
				raw := w.Text(let.Span)
				if raw == "" {
					raw = "let " + let.Name
				}
				text = carry1(plan.Carried{Lang: work.Lang, Text: raw, Reason: no.Reason, What: no.What, Span: let.Span})
				if kept == nil {
					kept = map[string]bool{}
				}
				kept[let.Name] = true
			}
			top = append(top, piece{text: text, at: let.Span.Start})
		}
	}

	// Data source, with a leading filter when the language joins them.
	root := work.Root
	defer w.enter(root)()
	groups := plan.Groups(root.Stages)
	first := lead(root)
	if first != nil && plan.UsesLet(first, kept) {
		first = nil
	}
	mark := len(w.notes)
	text, usedLead, no := w.start(root.Source, first)
	if no != nil || text == "" {
		w.notes = w.notes[:mark]
		if no == nil {
			no = No(plan.NotMapped, "source")
		}
		raw := w.Text(root.Source.Span)
		reason := declare(d.Declare, work.Lang, no.Reason, no.What)
		top = append(top, piece{text: carry1(plan.Carried{Lang: work.Lang, Text: raw, Reason: reason, What: no.What, Span: root.Source.Span}), at: root.Source.Span.Start})
		// The placeholder takes the leading filter like any source, so that
		// the text is the same when it is read back and written again.
		text, usedLead, no = d.Source(&plan.Source{Kind: plan.SourceNone}, first, w)
		if no != nil || text == "" {
			text, usedLead, _ = d.Source(&plan.Source{Kind: plan.SourceNone}, nil, w)
		}
	} else if o := root.Source.Origin; o != nil && o.Lang != d.Lang {
		top = append(top, piece{text: carry1(w.sourceCarried(root.Source)), at: o.Span.Start})
	}
	sourceAt := root.Source.Span.Start
	for _, c := range w.extra {
		top = append(top, piece{text: carry1(c), at: c.Span.Start})
	}
	w.extra = nil
	body = append(body, piece{text: text, at: sourceAt})
	if usedLead {
		groups = groups[1:]
	}

	// Steps: each is written, restored, or carried at its place.
	for _, group := range groups {
		w.before(group)
		span := group[0].Pos()
		if o := foreign(group, d.Lang); o != nil {
			w.unfaithful(group)
			c := carriedGroup(work, group, o, declare(d.Declare, o.Lang, o.Reason, o.What))
			body = append(body, piece{text: carry1(c), at: span.Start})
			continue
		}
		if o, ok := group[0].(*plan.Opaque); ok && len(group) == 1 {
			body = append(body, piece{text: "| " + o.Text, at: span.Start})
			continue
		}
		uses := false
		for _, st := range group {
			uses = uses || plan.UsesLet(st, kept)
		}
		if uses {
			w.unfaithful(group)
			body = append(body, piece{text: carry1(carriedStep(work, group, plan.NotMapped, "let")), at: span.Start})
			continue
		}
		mark := len(w.notes)
		part, no := w.stepGroup(group)
		if no == nil && part != "" {
			for _, c := range w.extra {
				body = append(body, piece{text: carry1(c), at: span.Start})
			}
			w.extra = nil
			body = append(body, piece{text: "| " + part, at: span.Start})
			continue
		}
		w.notes, w.extra = w.notes[:mark], nil
		if no == nil {
			no = No(plan.NotMapped, "step")
		}
		reason := declare(d.Declare, work.Lang, lost(no.Reason), no.What)
		body = append(body, piece{text: carry1(carriedStep(work, group, reason, no.What)), at: span.Start})
		// A filter still narrows the rows with the tests that can be written.
		// The whole step stays carried, so translating back restores it.
		if !no.Atomic {
			if part, ok := partialFilter(d, w, group); ok {
				body = append(body, piece{text: "| " + part, at: span.Start})
			}
		}
	}

	// A carried part may still name a binding that was put in place.
	for _, c := range context(q, carried) {
		top = append(top, piece{text: carry1(c), at: c.Span.Start})
	}

	// Comments and metadata go to the place they had in the source.
	lines := place(d, work.Blocks, top, body, sourceAt, &carried)
	sort.SliceStable(carried, func(i, j int) bool { return carried[i].Span.Start < carried[j].Span.Start })
	return plan.Result{Text: strings.Join(lines, "\n"), Carried: carried, Notes: w.notes}
}

// partialFilter writes the tests of a top-level And that can be written, for
// a filter step that cannot be written as a whole. ok is false when the step
// is not such a filter or when none of its tests can be written.
func partialFilter(d Dialect, w *Writer, group []plan.Stage) (text string, ok bool) {
	if len(group) != 1 {
		return "", false
	}
	f, isFilter := group[0].(*plan.Filter)
	if !isFilter {
		return "", false
	}
	and, isAnd := f.Cond.(*plan.And)
	if !isAnd || len(and.Items) < 2 {
		return "", false
	}
	var good []plan.Expr
	for _, item := range and.Items {
		mark := len(w.notes)
		part, no := d.Step([]plan.Stage{&plan.Filter{Span: f.Span, Cond: item}}, w)
		w.notes, w.extra = w.notes[:mark], nil
		if no == nil && part != "" {
			good = append(good, item)
		}
	}
	if len(good) == 0 {
		return "", false
	}
	mark := len(w.notes)
	text, no := d.Step([]plan.Stage{&plan.Filter{Span: f.Span, Cond: plan.AndOf(good...)}}, w)
	if no != nil || text == "" {
		w.notes, w.extra = w.notes[:mark], nil
		return "", false
	}
	w.Note(f.Span, plan.NoteMissingCondition, "%d of %d conditions of this filter are translated; the step is kept whole in the comment above it.", len(good), len(and.Items))
	return text, true
}

// heldBy reports whether a carried part other than a comment includes the
// text at span: it covers the place and its text has the words. A part may
// cover more of the source than its text says (a data-source selector picked
// out of a longer command).
func heldBy(carried []plan.Carried, span plan.Span, text string) bool {
	for _, c := range carried {
		if c.Reason != plan.Comment && c.Holds(span) && strings.Contains(c.Text, text) {
			return true
		}
	}
	return false
}

// place merges the comment and metadata blocks into the output lines: a block
// that stood before the data source goes to the top, any other block goes
// before the first step that starts after it.
func place(d Dialect, blocks []*plan.Opaque, top, body []piece, sourceAt int, carried *[]plan.Carried) []string {
	lang := d.Lang
	var lines []string
	sort.SliceStable(top, func(i, j int) bool { return top[i].at < top[j].at })
	// A comment between the tokens of a carried step is already in the
	// carried text.
	steps := append([]plan.Carried(nil), *carried...)
	var head, rest []*plan.Opaque
	for _, block := range blocks {
		if block.Reason == plan.Comment && heldBy(steps, block.Span, block.Text) {
			continue
		}
		if block.Span.Start <= sourceAt {
			head = append(head, block)
		} else {
			rest = append(rest, block)
		}
	}
	emit := func(block *plan.Opaque) {
		c := plan.CarriedOf(block)
		c.Reason = declare(d.Declare, block.Lang, block.Reason, block.What)
		*carried = append(*carried, c)
		if text := carry.Encode(lang, c); text != "" {
			lines = append(lines, text)
		}
	}
	for _, block := range head {
		emit(block)
	}
	for _, p := range top {
		if p.text != "" {
			lines = append(lines, p.text)
		}
	}
	next := 0
	for i, p := range body {
		// The source line is first; blocks after it wait for the step that
		// follows them.
		if i > 0 {
			for next < len(rest) && rest[next].Span.Start < p.at {
				emit(rest[next])
				next++
			}
		}
		if p.text != "" {
			lines = append(lines, p.text)
		}
	}
	for ; next < len(rest); next++ {
		emit(rest[next])
	}
	return lines
}
