package spl

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const sequenceNote = "Written with transaction: each result is one row that joins the two events, " +
	"two events exactly maxspan apart are not paired, one event that passes both tests cannot be both steps, " +
	"Splunk's page does not say which events it pairs when a step repeats, and sequences dropped for memory are not returned."

// sequence writes an event followed by another with transaction, which takes
// one test for the first event and one for the last. Splunk has no operator
// for more steps in order.
func (p *printer) sequence(x *plan.Sequence) (string, *emit.Cannot) {
	const what = "sequence"
	if x.Ordered && x.Until == nil && (len(x.Steps) > 2 || slices.ContainsFunc(x.Steps, func(s plan.SeqStep) bool { return s.Runs != "" })) {
		return "", emit.No(plan.NoEquivalent, what)
	}
	if !x.Ordered || x.Until != nil || len(x.Steps) != 2 ||
		slices.ContainsFunc(x.Steps, func(s plan.SeqStep) bool { return s.Missing || len(s.By) > 0 }) {
		return "", emit.No(plan.NotMapped, what)
	}
	// transaction reads the events in the order the search returns them,
	// which only filters and computed fields are sure to leave.
	for _, st := range p.came[:p.at] {
		switch st.(type) {
		case *plan.Filter, *plan.Extend:
		default:
			return "", emit.No(plan.NotMapped, what)
		}
	}
	var present, fields []string
	for _, name := range x.By {
		term, ok := searchField(&plan.Field{Name: name})
		if !ok {
			return "", emit.No(plan.NotMapped, what)
		}
		present, fields = append(present, term+"=*"), append(fields, column(name))
	}
	tests := make([]string, 2)
	for i, step := range x.Steps {
		cond := prepared(step.Cond)
		if _, steps, no := p.computed(cond); no != nil || len(steps) > 0 {
			return "", emit.No(plan.NotMapped, what)
		}
		text, no := p.condition(cond)
		if no != nil {
			return "", no
		}
		tests[i] = text
	}
	join := "transaction "
	if len(fields) > 0 {
		join += strings.Join(once(fields), " ") + " "
	}
	join += "startswith=eval(" + tests[0] + ") endswith=eval(" + tests[1] + ")"
	if x.MaxSpan != nil {
		// maxspan counts seconds, minutes, hours or days.
		if x.MaxSpan.Kind != plan.Duration || !transactionSpan.MatchString(x.MaxSpan.Text) {
			return "", emit.No(plan.NoEquivalent, what)
		}
		join += " maxspan=" + x.MaxSpan.Text
	}
	var lines []string
	if len(present) > 0 {
		lines = append(lines, "search "+strings.Join(once(present), " "))
	}
	lines = append(lines, "where ("+tests[0]+") OR ("+tests[1]+")", join, "where eventcount>1")
	// A sequence counts its first and last by the time of its last event.
	// _time of a transaction is that of its earliest event and duration is
	// the time from that one to the last.
	if after := p.came[p.at+1:]; len(after) > 0 && isLimit(after[0]) {
		end := p.unused("sequence_end")
		if p.ends == nil {
			p.ends = map[plan.Span]string{}
		}
		p.ends[x.Span] = end
		lines = append(lines, "eval "+end+"="+timeField+" + duration", "sort 0 "+end)
	}
	p.note(x.Span, plan.NoteSequenceMatching, sequenceNote)
	return strings.Join(lines, p.br()), nil
}

// afterSequence reports whether a step behind a written sequence can be
// written, and whether there is a sequence in front of it at all. A transaction
// row holds the values of both events at once, so a step that reads fields
// would not read what it reads after a sequence: a limit and a count of the
// rows read none. Behind a count the rows are no transactions any more, and
// what follows is written as behind any count. Behind a step that is kept as
// text, a limit on the sequences would take other rows; so would a count,
// which is written only behind one that nobody could read, as it is read.
func (p *printer) afterSequence() (writable, behind bool) {
	if p.stages == nil {
		return false, false
	}
	at := slices.IndexFunc(p.came[:p.at], func(st plan.Stage) bool { _, is := st.(*plan.Sequence); return is })
	if at < 0 {
		return false, false
	}
	kept, text := false, false
	for _, st := range p.came[at+1 : p.at+1] {
		o, is := st.(*plan.Opaque)
		switch {
		case is && o.Lang == plan.SPL:
			kept, text = true, text || o.Reason != plan.Unreadable
		case countsRows(st) && !text:
			return true, true
		case !isLimit(st) || kept:
			return false, true
		}
	}
	return true, true
}

// sequenceEnd is the column the limit being written counts in, behind a
// sequence.
func (p *printer) sequenceEnd() (string, bool) {
	if p.stages == nil {
		return "", false
	}
	for i, st := range p.came[:p.at] {
		if x, ok := st.(*plan.Sequence); ok {
			end, ok := p.ends[x.Span]
			// A count of the rows leaves no transaction to order.
			return end, ok && !slices.ContainsFunc(p.came[i+1:p.at], func(st plan.Stage) bool { return !isLimit(st) })
		}
	}
	return "", false
}

// sequenceLimit writes a limit behind a sequence. tail gives the rows in
// reverse order, so the order is set again for a limit that follows it; the
// last limit is followed by dropping the column.
func (p *printer) sequenceLimit(x *plan.Limit, end string) (string, *emit.Cannot) {
	command, last := "head ", p.at+1 >= len(p.came) || !isLimit(p.came[p.at+1])
	if x.Tail {
		command = "tail "
	}
	lines := []string{command + x.N}
	switch {
	case last:
		lines = append(lines, "fields - "+end)
	case x.Tail:
		lines = append(lines, "sort 0 "+end)
	}
	return strings.Join(lines, p.br()), nil
}
