// Package translate turns a query in one language into another language
// without losing any part of it: what the target can say is written natively,
// the rest is carried as text and named. It is the reusable core of the
// converter; package converter (the parent) wraps it for the web tool.
//
//	out := translate.Translate(plan.SPL, plan.KQL, query, nil)
//	out.Text      // the KQL query, with carried parts as comments
//	out.Fidelity  // exact, notes, partial or unread
//	out.Carried   // every part that is not native KQL, with its reason
//
// Read and Write give access to the plan itself.
package translate

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Fidelity grades.
const (
	Exact   = "exact"   // everything native, same meaning
	Notes   = "notes"   // everything native, with listed assumptions
	Partial = "partial" // at least one part is carried as text
	Unread  = "unread"  // the source could not be read at all
)

const (
	readerFailureWhat  = "reader-failure"
	readerCoverageWhat = "reader-coverage"
)

// Check is an independent syntax check of a text in a language, such as the
// language's reference parser. It returns nil when the text is valid, an
// error that wraps ErrUnchecked when it could not judge the text (it is larger
// than the checker's limits), and any other error when the text is not valid.
type Check func(lang, text string) error

// ErrUnchecked says that a Check could not judge a text.
var ErrUnchecked = errors.New("not checked")

// Language is one supported language.
type Language struct {
	// Read never fails and never panics outward: a part it cannot read
	// becomes an opaque node.
	Read func(text string) *plan.Query
	// Write never fails: a part its language cannot say comes back carried.
	Write func(q *plan.Query) plan.Result
	// Frames are the ways to write one test alone in the language, tried in
	// order. They are used to read a carried time range again.
	Frames []Frame
}

// Outcome is the result of one translation.
type Outcome struct {
	// Draft: the source is still being typed. Nothing else is set.
	Draft    bool
	Text     string
	Fidelity string
	Notes    []plan.Note
	Carried  []plan.Carried
	// Steps counts the steps of the source pipeline that affect results;
	// Native of them are written natively.
	Steps, Native int
	// SelfCheck is "" when the output passed every check. Otherwise it names
	// the check that failed; Text is then empty and the whole query is
	// carried, so that no unchecked output reaches the user.
	SelfCheck string
	// SourceFailure says the native reader could not read a part of the source.
	// Such an outcome has no executable text, even when other parts of the plan
	// were readable.
	SourceFailure *SourceFailure `json:",omitempty"`
	// Places says where the parts of Carried stand in Text: Places[i] is the
	// span of the carrier of Carried[i]. It is empty for a part that is not
	// in the text: the text of LEQL and FQL holds no carried parts, and a
	// comment of the source is a comment of the result.
	Places []plan.Span
	// Agreement says whether Text, as the target's own reader reads it, is
	// the same query as the source without its carried parts (plan.Canon):
	// Same, Differs, or "" when the two were not compared (no text, or a
	// filter of which only some conditions are written). Difference shows the
	// first line in which they differ.
	Agreement, Difference string
}

// SourceFailure is the first source span the native reader could not read.
// Reason and What retain the reader's typed plan fact without making a claim
// about how an external backend would execute the source.
type SourceFailure struct {
	Span   plan.Span
	Reason plan.Reason
	What   string
}

// EngineFailure reports a native reader failure or source-coverage invariant
// failure. These facts describe converter infrastructure, not user syntax.
func (failure *SourceFailure) EngineFailure() bool {
	return failure != nil && (failure.What == readerFailureWhat || failure.What == readerCoverageWhat)
}

// ResourceFailure reports that the source reader stopped at a typed resource
// boundary rather than finding malformed or unsupported source syntax.
func (failure *SourceFailure) ResourceFailure() bool {
	return failure != nil && failure.Reason == plan.Resource
}

// InvalidSourceFailure reports a positive semantic fact that the source is
// invalid, rather than a failure to read or translate it.
func (failure *SourceFailure) InvalidSourceFailure() bool {
	return failure != nil && failure.Reason == plan.InvalidSource
}

// Admit returns the first unreadable source fact in the native plan, including
// facts inside nested pipelines and later statements. Other opaque reasons,
// such as NotMapped and Display, remain valid source plans.
func Admit(q *plan.Query) *SourceFailure {
	return admitFrom(q, 0)
}

func admitFrom(q *plan.Query, from int) *SourceFailure {
	if q == nil || q.Root == nil {
		return nil
	}
	var first *SourceFailure
	for _, opaque := range plan.Opaques(q) {
		if opaque.Carrier || opaque.Lang != q.Lang {
			continue
		}
		resource := opaque.Reason == plan.Resource
		invalidSource := opaque.Reason == plan.InvalidSource
		unreadable := opaque.Reason == plan.Unreadable &&
			(opaque.SyntaxFailure || opaque.What == readerFailureWhat || opaque.What == readerCoverageWhat)
		if !resource && !invalidSource && !unreadable {
			continue
		}
		if first == nil || opaque.Span.Start < first.Span.Start {
			first = &SourceFailure{Span: opaque.Span, Reason: opaque.Reason, What: opaque.What}
		}
	}
	latest(q, from)
	for _, part := range further(q, from) {
		start := max(above(q, part.Span.Start), from)
		before, offset := bindings(q, start)
		next := Read(q.Lang, before+q.Text[start:part.Span.End])
		failure := admitFrom(next, len(before))
		if failure == nil {
			continue
		}
		failure.Span.Start += offset
		failure.Span.End += offset
		if first == nil || failure.Span.Start < first.Span.Start {
			first = failure
		}
	}
	return first
}

// Languages returns the names of the languages that have a reader and a
// writer, sorted.
func Languages() []string {
	var out []string
	for name, l := range languages {
		if l.Read != nil && l.Write != nil {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// unread is the plan of a text nothing could be read from.
func unread(lang, text string, reason plan.Reason, what string) *plan.Query {
	span := plan.Span{Start: 0, End: len(text)}
	return &plan.Query{Lang: lang, Text: text, Root: &plan.Pipeline{
		Span:   span,
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{&plan.Opaque{Span: span, Lang: lang, Text: text, Reason: reason, What: what}},
	}}
}

// Read returns the plan of a query. For a language without a reader, and for
// a reader that fails, the whole text is one opaque step.
func Read(lang, text string) (q *plan.Query) {
	l, ok := languages[lang]
	if !ok || l.Read == nil {
		return unread(lang, text, plan.NotMapped, "no-reader")
	}
	defer func() {
		if recover() != nil {
			q = unread(lang, text, plan.Unreadable, readerFailureWhat)
		}
	}()
	q = l.Read(text)
	if q == nil || q.Root == nil {
		return unread(lang, text, plan.Unreadable, readerFailureWhat)
	}
	if q.Root.Source == nil {
		q.Root.Source = &plan.Source{Kind: plan.SourceNone}
	}
	if !q.Draft && plan.Coverage(q) != nil {
		// The reader lost track of a part of the text: trust none of it.
		return unread(lang, text, plan.Unreadable, readerCoverageWhat)
	}
	return q
}

// whole carries the entire source as one part.
func whole(q *plan.Query, reason plan.Reason, what string) plan.Result {
	return plan.Result{Carried: []plan.Carried{{Lang: q.Lang, Text: q.Text, Reason: reason, What: what, Span: plan.Span{Start: 0, End: len(q.Text)}}}}
}

// Write renders a plan in a language. For a language without a writer, and
// for a writer that fails, everything is carried. No writer sees the end of
// an order (plan.Unsorted): a text that keeps the order is one of the
// answers.
func Write(lang string, q *plan.Query) (res plan.Result) {
	l, ok := languages[lang]
	if !ok || l.Write == nil {
		return whole(q, plan.NotMapped, "no-writer")
	}
	defer func() {
		if recover() != nil {
			res = whole(q, plan.NotMapped, "writer-failure")
		}
	}()
	return l.Write(plan.OrderKept(q))
}

func wholeUnread(q *plan.Query) bool {
	if len(q.Root.Stages) != 1 {
		return false
	}
	o, ok := q.Root.Stages[0].(*plan.Opaque)
	return ok && o.Reason == plan.Unreadable && o.Lang == q.Lang && o.Text == q.Text
}

// Translate reads query in source and writes it in target. accepts is an
// independent syntax check of the target language; nil skips that check. A
// result it rejects is not shown (Outcome.SelfCheck); a result it could not
// judge is shown with the note "not-checked".
//
// A text that holds several queries (plan.WhatStatement) gives one translated
// query each, in order, with an empty line between them. A further query has
// the comments right above it and sees the bindings before it.
func Translate(source, target, query string, accepts Check) Outcome {
	return translateFrom(source, target, query, 0, accepts)
}

// TranslatePlan translates a plan already returned by Read. It applies the
// same source-admission rule as Translate before any target writer runs.
func TranslatePlan(q *plan.Query, target string, accepts Check) Outcome {
	return translatePlanFrom(q, target, 0, accepts)
}

func translateFrom(source, target, query string, from int, accepts Check) Outcome {
	return translatePlanFrom(Read(source, query), target, from, accepts)
}

func translatePlanFrom(q *plan.Query, target string, from int, accepts Check) Outcome {
	if q == nil || q.Root == nil {
		return Outcome{Fidelity: Unread}
	}
	if q.Draft {
		return Outcome{Draft: true}
	}
	if failure := admitFrom(q, from); failure != nil {
		return Outcome{Fidelity: Unread, SourceFailure: failure}
	}
	return translateFromPlan(q, target, from, accepts)
}

func translateFromPlan(q *plan.Query, target string, from int, accepts Check) Outcome {
	query, source := q.Text, q.Lang
	latest(q, from)
	rest := further(q, from)
	if len(rest) == 0 {
		return translateOne(q, target, accepts)
	}
	starts := make([]int, len(rest))
	for i, part := range rest {
		starts[i] = max(above(q, part.Span.Start), from)
	}
	// Read the first query again on its own, so that its plan and everything
	// carried from it cover its own text only.
	out := translateFrom(source, target, query[:starts[0]], from, accepts)
	for i, part := range rest {
		before, offset := bindings(q, starts[i])
		next := translateFrom(source, target, before+query[starts[i]:part.Span.End], len(before), accepts)
		if out.Draft || next.Draft {
			return Outcome{Draft: true}
		}
		out = join(out, next, offset)
		if out.SourceFailure != nil {
			return out
		}
	}
	return out
}

// further returns the blocks of q that hold a further query, in source
// order. A block that does not start after from is not one: something must
// come first.
func further(q *plan.Query, from int) []*plan.Opaque {
	var rest []*plan.Opaque
	for _, block := range q.Blocks {
		if block.What == plan.WhatStatement && block.Lang == q.Lang && !block.Carrier && block.Span.Start > from {
			rest = append(rest, block)
		}
	}
	return rest
}

// latest drops the bindings before from that the text after it binds again:
// a query that binds a name itself does not read the binding of that name
// from a query before it.
func latest(q *plan.Query, from int) {
	again := map[string]bool{}
	for _, let := range q.Lets {
		if let.Span.Start >= from {
			again[let.Name] = true
		}
	}
	var lets []*plan.Let
	for _, let := range q.Lets {
		if let.Span.Start >= from || !again[let.Name] {
			lets = append(lets, let)
		}
	}
	q.Lets = lets
}

// above returns where the comment lines right above a further query begin, or
// start, the place of the query itself, when no such line is there. They say
// something about the query they stand above.
func above(q *plan.Query, start int) int {
	for moved := true; moved; {
		moved = false
		for _, block := range q.Blocks {
			if block.Reason != plan.Comment || block.Span.Empty() || block.Span.End > start {
				continue
			}
			line := strings.LastIndexByte(q.Text[:block.Span.Start], '\n') + 1
			if strings.TrimSpace(q.Text[block.Span.End:start]) == "" && strings.TrimSpace(q.Text[line:block.Span.Start]) == "" {
				start, moved = line, true
			}
		}
	}
	return start
}

// bindings returns the text of q before start with only its bindings left and
// everything else blank, so that every place in it is the place in the whole
// text; a further query that starts there reads the names they bind. offset
// is where the text that follows it starts in the whole text: 0 after the
// blanked text, and start when q has no bindings and nothing is put before.
func bindings(q *plan.Query, start int) (before string, offset int) {
	out := []byte(q.Text[:start])
	keep := make([]bool, start)
	any := false
	for _, let := range q.Lets {
		if let.Span.Empty() || let.Span.End >= start {
			continue
		}
		any = true
		end := let.Span.End
		for end < start && strings.IndexByte(" \t\r\n", out[end]) >= 0 {
			end++
		}
		if end < start && out[end] == statementEnd {
			end++
		} else {
			// The statement ends where the next one starts.
			end = let.Span.End
			out[end] = statementEnd
			end++
		}
		for i := let.Span.Start; i < end; i++ {
			keep[i] = true
		}
	}
	if !any {
		return "", start
	}
	for i := range out {
		if !keep[i] && out[i] != '\n' {
			out[i] = ' '
		}
	}
	return string(out), 0
}

// statementEnd ends a binding in the one language that has them (Kusto).
const statementEnd = ';'

// join appends the outcome of a further query that starts at offset in the
// source text.
func join(first, next Outcome, offset int) Outcome {
	if first.SourceFailure != nil {
		return first
	}
	if next.SourceFailure != nil {
		failure := *next.SourceFailure
		failure.Span.Start += offset
		failure.Span.End += offset
		return Outcome{Fidelity: Unread, SourceFailure: &failure}
	}
	shift := func(span plan.Span) plan.Span {
		if span.Empty() {
			return span
		}
		return plan.Span{Start: span.Start + offset, End: span.End + offset}
	}
	out := first
	// Where the text of next starts in the joined text.
	at := 0
	switch {
	case first.Text == "":
		out.Text = next.Text
	case next.Text != "":
		out.Text = first.Text + "\n\n" + next.Text
		at = len(out.Text) - len(next.Text)
	}
	out.Places = append([]plan.Span(nil), first.Places...)
	for _, place := range next.Places {
		if !place.Empty() {
			place = plan.Span{Start: place.Start + at, End: place.End + at}
		}
		out.Places = append(out.Places, place)
	}
	for _, note := range next.Notes {
		if note.Code == plan.NoteNotConfirmed && noted(out.Notes, plan.NoteNotConfirmed) {
			continue // said once for the whole text
		}
		note.Span = shift(note.Span)
		out.Notes = append(out.Notes, note)
	}
	for _, carried := range next.Carried {
		carried.Span = shift(carried.Span)
		out.Carried = append(out.Carried, carried)
	}
	out.Steps += next.Steps
	out.Native += next.Native
	if next.SelfCheck != "" {
		out.SelfCheck = strings.TrimPrefix(out.SelfCheck+"; "+next.SelfCheck, "; ")
	}
	// One part that differs makes the whole differ; one that was not compared
	// leaves the whole not compared.
	switch {
	case first.Agreement == Differs:
	case next.Agreement == Differs:
		out.Agreement, out.Difference = Differs, next.Difference
	case next.Agreement == "":
		out.Agreement = ""
	}
	out.Fidelity = worse(first.Fidelity, next.Fidelity)
	return out
}

// notConfirmed is what a result says that reads back as another query.
const notConfirmed = "Read back, this result did not compare as the same query as the source. Review it before use."

// noted reports whether notes hold one with the code.
func noted(notes []plan.Note, code string) bool {
	for _, note := range notes {
		if note.Code == code {
			return true
		}
	}
	return false
}

// worse returns the lower of two grades. One part that could not be read
// beside one that could is a partial result.
func worse(a, b string) string {
	rank := map[string]int{Exact: 0, Notes: 1, Partial: 2, Unread: 3}
	if a == Unread && b == Unread {
		return Unread
	}
	if rank[b] > rank[a] {
		a = b
	}
	if a == Unread {
		return Partial
	}
	return a
}

// translateOne writes one read query in target and checks the result.
//
// What an earlier translation carried and the target can say comes back as
// query text first: a data source in the target's language, and a time range
// where the target has words for one.
func translateOne(q *plan.Query, target string, accepts Check) Outcome {
	// What is written keeps the order of the rows where the source ends
	// one, and the result is compared with that.
	q = sourced(plan.OrderKept(q), target)
	work, places := revived(q, target)
	res := Write(target, work)
	if lands(res.Carried, places) {
		// The target cannot write a time range that was read again: it stays
		// the carried part it was.
		work = q
		res = Write(target, work)
	}
	q = work
	q, res = testsInPlace(q, target, res)
	shaped, shapeNote, reshaped := shapeAtEnd(q, target, res.Carried)
	if reshaped {
		// The target returns the events as they are: a step at the end that
		// only sets the columns or the order of the result is kept as text.
		q = shaped
		res = Write(target, q)
	}
	if res.Text == "" && !res.Lossy() {
		// Nothing is written and nothing is named as lost: the target has no
		// words for a query that is only this.
		res = whole(q, plan.NoEquivalent, "empty-query")
	}
	text := res.Text
	if text != "" {
		text = carry.Header(target, res.Carried) + text
	}
	notes := append(shown(q, res.Carried), res.Notes...)
	if reshaped && text != "" {
		notes = append(notes, shapeNote)
	}
	if text != "" {
		for _, c := range res.Carried {
			if c.Reason == plan.TimeRange {
				notes = append(notes, plan.Notef(c.Span, plan.NoteTimeRange, "The time range is not part of the translated query: set it on the search. The condition is kept beside the result."))
				break
			}
		}
	}
	out := Outcome{Text: text, Notes: once(notes), Carried: res.Carried}
	problem, back := check(q, target, text, res)
	if problem == "" && back != nil {
		out.Agreement, out.Difference = compare(q, back, res.Carried, out.Notes)
		if out.Agreement == Differs {
			// The check that would confirm the result did not: say so, and
			// the result is not graded exact.
			out.Notes = append(out.Notes, plan.Notef(plan.Span{}, plan.NoteNotConfirmed, notConfirmed))
		}
	}
	if problem == "" && text != "" && accepts != nil {
		switch err := accepts(target, text); {
		case err == nil:
		case errors.Is(err, ErrUnchecked):
			out.Notes = append(out.Notes, plan.Notef(plan.Span{}, plan.NoteNotChecked, "The result is larger than the syntax checker's limit, so the checker did not read it."))
		default:
			problem = "target-parser"
		}
	}
	if problem != "" {
		res = whole(q, plan.NotMapped, "self-check")
		out = Outcome{Carried: res.Carried, SelfCheck: problem}
		back = nil
	}
	out.Places = carrierPlaces(out.Carried, back)
	out.Steps, out.Native = count(q, res)
	switch {
	case wholeUnread(q):
		out.Fidelity = Unread
	case res.Lossy():
		out.Fidelity = Partial
	case len(out.Notes) > 0:
		out.Fidelity = Notes
	default:
		out.Fidelity = Exact
	}
	return out
}

// carrierPlaces returns, for each carried part, the span of its carrier in the
// translated text: where the target's own reader, which gave back, found it.
// Equal parts take the carriers in the order of the text.
func carrierPlaces(carried []plan.Carried, back *plan.Query) []plan.Span {
	out := make([]plan.Span, len(carried))
	if back == nil {
		return out
	}
	found := map[carriedKey][]plan.Span{}
	for _, o := range plan.Opaques(back) {
		if o.Carrier && o.Reason != plan.Comment {
			key := carriedKey{o.Lang, o.Reason, o.Text}
			found[key] = append(found[key], o.Span)
		}
	}
	for _, spans := range found {
		sort.Slice(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
	}
	for i, c := range carried {
		key := carriedKey{c.Lang, c.Reason, c.Text}
		if spans := found[key]; len(spans) > 0 {
			out[i], found[key] = spans[0], spans[1:]
		}
	}
	return out
}

// testsInPlace writes the tests of columns that the target has no words for
// as tests of what the columns hold (plan.PutInPlace). The rewritten query
// stays when it loses no more of the query than before. A test that the
// target cannot write even so stays where it was: its text would stand
// before the step it follows, and the step that makes its column would look
// like one that no test reads.
func testsInPlace(q *plan.Query, target string, res plan.Result) (*plan.Query, plan.Result) {
	lost := func(group []plan.Stage) bool { return lostAlone(res.Carried, group[0].Pos()) }
	stay := map[plan.Span]bool{}
	for {
		placed, moved := plan.PutInPlace(q, lost, func(test plan.Span) bool { return stay[test] })
		if len(moved) == 0 {
			return q, res
		}
		again := Write(target, placed)
		written := true
		for _, test := range moved {
			if lostAlone(again.Carried, test) {
				stay[test], written = true, false
			}
		}
		if !written {
			continue // every round names one more test that stays
		}
		if lossyParts(again.Carried) <= lossyParts(res.Carried) {
			return placed, again
		}
		return q, res
	}
}

// lossyParts counts the carried parts that are kept for a lossy reason.
func lossyParts(carried []plan.Carried) int {
	n := 0
	for _, c := range carried {
		if c.Reason.Lossy() {
			n++
		}
	}
	return n
}

// count returns the number of parts of the source that affect results (let
// bindings, steps, and a data source or block that is kept for a lossy
// reason) and how many of them are written natively.
func count(q *plan.Query, res plan.Result) (steps, native int) {
	var lost []plan.Carried
	for _, c := range res.Carried {
		if c.Reason.Lossy() {
			lost = append(lost, c)
		}
	}
	add := func(span plan.Span, written bool) {
		steps++
		if !written || res.Text == "" {
			return
		}
		for _, c := range lost {
			if c.Span == span || c.Holds(span) {
				return
			}
		}
		native++
	}
	for _, block := range q.Blocks {
		if block.Reason.Lossy() {
			add(block.Span, false)
		}
	}
	for _, let := range q.Lets {
		add(let.Span, true)
	}
	if s := q.Root.Source; s != nil && s.Origin != nil && s.Origin.Reason.Lossy() {
		add(s.Span, false)
	}
	for _, group := range plan.Groups(q.Root.Stages) {
		o, opaque := group[0].(*plan.Opaque)
		if opaque && !o.Reason.Lossy() {
			continue // presentation only, or without effect
		}
		add(group[0].Pos(), !opaque || o.Reason != plan.Unreadable)
	}
	return steps, native
}

// shown returns the notes of a reader without the ones on a step that the
// target carries for a lossy reason: the step is no part of the result, so
// what the reader assumed about it says nothing there. A binding kept as
// text is not its steps where they are written at a use of it (without): a
// note on one of those stays.
func shown(q *plan.Query, carried []plan.Carried) []plan.Note {
	bound := map[plan.Span]bool{}
	for _, let := range q.Lets {
		bound[let.Span] = true
	}
	var result *plan.Query
	written := func(span plan.Span) bool {
		if result == nil {
			result = without(q, carried)
		}
		for _, p := range plan.Pipelines(result) {
			for _, st := range p.Stages {
				if at := st.Pos(); !at.Empty() && at.Start <= span.Start && span.End <= at.End {
					return true
				}
			}
		}
		return false
	}
	var out []plan.Note
	for _, note := range q.Notes {
		kept := func(c plan.Carried) bool {
			return c.Reason.Lossy() && c.Holds(note.Span) && !(bound[c.Span] && written(note.Span))
		}
		if !slices.ContainsFunc(carried, kept) {
			out = append(out, note)
		}
	}
	return out
}

type carriedKey struct {
	lang   string
	reason plan.Reason
	text   string
}

// carriers lists the carried parts a reader decoded from target text.
func carriers(q *plan.Query) map[carriedKey]int {
	out := map[carriedKey]int{}
	for _, o := range plan.Opaques(q) {
		if o.Carrier {
			out[carriedKey{o.Lang, o.Reason, o.Text}]++
		}
	}
	return out
}

// held reports whether a carried part covers o: the part made for o itself,
// or a larger one that includes its text (a comment between the tokens of a
// carried step, a data source inside a carried binding). A part is matched by
// its place in the source; where one of the two has no place (a node a reader
// made up while rewriting), by its text alone.
func held(carried []plan.Carried, o *plan.Opaque) bool {
	for _, c := range carried {
		if !strings.Contains(c.Text, o.Text) {
			continue
		}
		if o.Span.Empty() || c.Span.Empty() || c.Holds(o.Span) {
			return true
		}
	}
	return false
}

// check is the self-check of one translation. It returns "" when the output
// is sound and the name of the failed check otherwise, and the plan the
// target's reader made of the text when it read one.
func check(q *plan.Query, target, text string, res plan.Result) (problem string, back *plan.Query) {
	// Nothing of the source may vanish: every part kept as text is carried,
	// or written back verbatim in its own language.
	for _, o := range plan.Opaques(q) {
		if held(res.Carried, o) || (o.Lang == target && strings.Contains(text, o.Text)) {
			continue
		}
		return "dropped-part", nil
	}
	if text == "" {
		return "", nil
	}
	if _, ok := languages[target]; !ok {
		return "", nil
	}
	// The target's own reader must read the output completely.
	back = Read(target, text)
	if back.Draft {
		return "output-unfinished", back
	}
	spliced := map[string]bool{}
	for _, o := range plan.Opaques(q) {
		if o.Lang == target {
			spliced[o.Text] = true
		}
	}
	for _, o := range plan.Opaques(back) {
		if !o.Carrier && o.Reason.Lossy() && !spliced[o.Text] {
			return "output-unread", back
		}
	}
	// Every carried part that belongs in the text is there, exactly.
	if carry.InText(target) {
		want := map[carriedKey]int{}
		for _, c := range res.Carried {
			if c.Reason != plan.Comment {
				want[carriedKey{c.Lang, c.Reason, c.Text}]++
			}
		}
		got := carriers(back)
		for key, n := range want {
			if got[key] != n {
				return "carrier-mismatch", back
			}
		}
		for key, n := range got {
			if key.reason != plan.Comment && want[key] != n {
				return "carrier-mismatch", back
			}
		}
	}
	// Writing the reading again gives the same text.
	again := Write(target, back)
	if again.Text == "" || carry.Header(target, again.Carried)+again.Text != text {
		return "not-a-fixed-point", back
	}
	return "", back
}

// Explain turns a self-check name into a sentence for a diagnostic.
func Explain(problem string) string {
	return fmt.Sprintf("The translation did not pass its own check (%s), so no translated text is shown and the query is kept whole.", problem)
}
