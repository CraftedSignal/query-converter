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
	// A transaction row holds the values of both events at once, so a step
	// that reads fields would not read what it reads after a sequence. A
	// limit reads none.
	after := p.came[p.at+1:]
	if slices.ContainsFunc(after, func(st plan.Stage) bool { _, limit := st.(*plan.Limit); return !limit }) {
		return "", emit.No(plan.NotMapped, what)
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
	// transaction returns the newest first, a sequence counts from the oldest.
	if len(after) > 0 {
		lines = append(lines, "sort 0 "+timeField)
	}
	p.note(x.Span, plan.NoteSequenceMatching, sequenceNote)
	return strings.Join(lines, p.br()), nil
}
