package spl

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const sequenceNote = "Written with transaction: each result is one row that joins the two events, " +
	"two events exactly maxspan apart are not paired, one event that passes both tests cannot be both steps, " +
	"Splunk's page does not say which events it pairs when a step repeats, and sequences dropped for memory are not returned."

const (
	missingNote = "Written with streamstats: each result is the event that nothing followed in time, and one of the last events of the search may still be followed by one it does not see."
	sampleNote  = "Written with stats: each result is one row per shared value with the number of events each test found, not the events, and one event that passes two tests counts for both."
	chainNote   = "Written with streamstats over ascending time: each result is the last event of a sequence, with the times of the other events in fields of their own (sequence_start, sequence_time2, ...); each step is paired with the most recent event of the step before it."
)

// sequence writes an event followed by another with transaction, which takes
// one test for the first event and one for the last. A sequence of three or
// more steps, one with runs, one with until, or one step is written as a chain
// of streamstats over ascending time.
func (p *printer) sequence(x *plan.Sequence) (string, *emit.Cannot) {
	const what = "sequence"
	runs := slices.ContainsFunc(x.Steps, func(s plan.SeqStep) bool { return s.Runs != "" })
	var present, fields []string
	for _, name := range x.By {
		term, ok := searchField(&plan.Field{Name: name})
		if !ok {
			return "", emit.No(plan.NotMapped, what)
		}
		present, fields = append(present, term+"=*"), append(fields, column(name))
	}
	tests, missing, own := make([]string, len(x.Steps)), false, 0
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
		missing = missing || step.Missing
		if len(step.By) > 0 {
			own++
		}
	}
	if x.Ordered && (len(x.Steps) > 2 || runs || x.Until != nil || len(x.Steps) == 1) {
		return p.chain(x, tests, present, fields, own, missing)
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
	if own > 0 && (own < len(x.Steps) || missing || !x.Ordered) || !x.Ordered && missing {
		return "", emit.No(plan.NotMapped, what)
	}
	either := "where (" + strings.Join(tests, ") OR (") + ")"
	fields = once(fields)
	var lines []string
	if len(present) > 0 {
		lines = append(lines, "search "+strings.Join(once(present), " "))
	}
	switch {
	case !x.Ordered:
		return p.sample(x, append(lines, either), tests, fields)
	case missing:
		return p.unfollowed(x, append(lines, either), tests, fields)
	case own > 0:
		// An event has a row per step it fits, with the key it has there.
		key := p.unused("sequence_key")
		keys := make([]string, len(tests))
		for i, step := range x.Steps {
			value := sequenceKey(step.By)
			keys[i] = "if(" + tests[i] + ", " + value + ", null())"
			tests[i] = "(" + tests[i] + ") AND " + key + "=" + value
		}
		present, fields = append(present, key+"=*"), append(fields, key)
		lines = []string{either, "eval " + key + "=mvdedup(mvappend(" + strings.Join(keys, ", ") + "))", "mvexpand " + key,
			"search " + strings.Join(once(present), " ")}
	default:
		lines = append(lines, either)
	}
	join := "transaction "
	if len(fields) > 0 {
		join += strings.Join(fields, " ") + " "
	}
	join += "startswith=eval(" + tests[0] + ") endswith=eval(" + tests[1] + ")"
	if x.MaxSpan != nil {
		// maxspan counts seconds, minutes, hours or days.
		if x.MaxSpan.Kind != plan.Duration || !transactionSpan.MatchString(x.MaxSpan.Text) {
			return "", emit.No(plan.NoEquivalent, what)
		}
		join += " maxspan=" + x.MaxSpan.Text
	}
	lines = append(lines, join, "where eventcount>1")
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

// chain writes an ordered sequence of three or more steps, one with runs, one
// with until, or one step, as a chain of streamstats over ascending time: each
// result is the last event with the times of the others.
func (p *printer) chain(x *plan.Sequence, tests, present, fields []string, own int, missing bool) (string, *emit.Cannot) {
	const what = "sequence"
	if missing {
		return "", emit.No(plan.NotMapped, what)
	}
	orig := append([]string(nil), tests...)
	untilTest := ""
	if x.Until != nil {
		cond := prepared(x.Until.Cond)
		if _, steps, no := p.computed(cond); no != nil || len(steps) > 0 {
			return "", emit.No(plan.NotMapped, what)
		}
		text, no := p.condition(cond)
		if no != nil {
			return "", no
		}
		untilTest = text
	}
	origUntil := untilTest
	key := ""
	var ownKeys []string
	if own > 0 {
		if own < len(x.Steps) || x.Until != nil && len(x.Until.By) == 0 {
			return "", emit.No(plan.NotMapped, what)
		}
		key = p.unused("sequence_key")
		ownKeys = make([]string, len(x.Steps))
		for i, step := range x.Steps {
			value := sequenceKey(step.By)
			ownKeys[i] = "if(" + orig[i] + ", " + value + ", null())"
			tests[i] = "(" + orig[i] + ") AND " + key + "=" + value
		}
		if x.Until != nil {
			value := sequenceKey(x.Until.By)
			ownKeys = append(ownKeys, "if("+origUntil+", "+value+", null())")
			untilTest = "(" + origUntil + ") AND " + key + "=" + value
		}
		present, fields = append(present, key+"=*"), append(fields, key)
	} else if x.Until != nil && len(x.Until.By) > 0 {
		return "", emit.No(plan.NotMapped, what)
	}
	// Expand runs into repeated steps.
	var stepTests []string
	runs := false
	for i, step := range x.Steps {
		n := 1
		if step.Runs != "" {
			runs = true
			var err error
			n, err = strconv.Atoi(step.Runs)
			if err != nil || n < 1 || n > 100 {
				return "", emit.No(plan.NotMapped, what)
			}
		}
		for j := 0; j < n; j++ {
			stepTests = append(stepTests, tests[i])
		}
	}
	// The filter that keeps events of any step or the until step.
	all := append([]string(nil), orig...)
	if x.Until != nil {
		all = append(all, origUntil)
	}
	either := "where (" + strings.Join(all, ") OR (") + ")"
	maxspan := ""
	if x.MaxSpan != nil {
		n, ok := seconds(x.MaxSpan)
		if !ok {
			return "", emit.No(plan.NotMapped, what)
		}
		maxspan = itoa(n)
	}
	var lines []string
	if len(present) > 0 {
		lines = append(lines, "search "+strings.Join(once(present), " "))
	}
	lines = append(lines, either)
	if own > 0 {
		lines = append(lines, "eval "+key+"=mvdedup(mvappend("+strings.Join(ownKeys, ", ")+"))", "mvexpand "+key,
			"search "+strings.Join(once(present), " "))
	}
	lines = append(lines, "sort 0 "+timeField)
	fields = once(fields)
	by := ""
	if len(fields) > 0 {
		by = " BY " + strings.Join(fields, " ")
	}
	until := ""
	if x.Until != nil && len(stepTests) > 1 {
		until = p.unused("sequence_until")
		lines = append(lines, "eval "+until+"=if("+untilTest+", "+timeField+", null())",
			"streamstats current=f last("+until+") AS "+until+by)
	}
	m := len(stepTests)
	times := make([]string, m)
	for i := range times {
		times[i] = p.unused("sequence_time" + itoa(i+1))
	}
	start := p.unused("sequence_start")
	for i := 0; i < m; i++ {
		cond := "(" + stepTests[i] + ")"
		if i > 0 {
			cond += " AND " + times[i-1] + " != null"
			if maxspan != "" {
				from := times[0]
				if i >= 2 {
					from = start
				}
				cond += " AND " + timeField + " - " + from + " <= " + maxspan
			}
			if until != "" {
				cond += " AND (isnull(" + until + ") OR " + until + " <= " + times[i-1] + ")"
			}
		}
		lines = append(lines, "eval "+times[i]+"=if("+cond+", "+timeField+", null())")
		if i == m-1 {
			if m == 2 {
				lines = append(lines, "eval "+start+"=if("+cond+", "+times[0]+", null())")
			}
			lines = append(lines, "where "+times[i]+" != null")
			drop := []string{times[0], times[i]}
			if until != "" {
				drop = append(drop, until)
			}
			lines = append(lines, "fields - "+strings.Join(once(drop), " "))
			break
		}
		if i == 0 {
			lines = append(lines, "streamstats current=f last("+times[0]+") AS "+times[0]+by)
			continue
		}
		if i == 1 {
			lines = append(lines, "eval "+start+"=if("+cond+", "+times[0]+", null())")
		} else {
			lines = append(lines, "eval "+start+"=if("+cond+", "+start+", null())")
		}
		lines = append(lines, "streamstats current=f last("+times[i]+") AS "+times[i]+" last("+start+") AS "+start+by)
	}
	note := chainNote
	if runs {
		note += " A step with runs is written as that many steps in a row."
	}
	if x.Until != nil {
		note += " The expiration event is not in the results."
	}
	p.note(x.Span, plan.NoteSequenceMatching, note)
	return strings.Join(lines, p.br()), nil
}

// keyMark stands between the parts of a join key made of several fields.
const keyMark = "|"

// sequenceKey is the join key a step has of its own: null where a field has no
// value.
func sequenceKey(by []string) string {
	parts := make([]string, len(by))
	for i, name := range by {
		parts[i] = reference(name)
	}
	return strings.Join(parts, `."`+keyMark+`".`)
}

// unfollowed writes an event that no event of the second step follows in time.
// Search lists the latest events first: the rows before one are the later
// events.
func (p *printer) unfollowed(x *plan.Sequence, lines, tests, fields []string) (string, *emit.Cannot) {
	span, ok := 0, false
	if x.MaxSpan != nil {
		span, ok = seconds(x.MaxSpan)
	}
	if !ok || x.Steps[0].Missing || p.at+1 < len(p.came) {
		return "", emit.No(plan.NotMapped, "sequence")
	}
	next := p.unused("sequence_next")
	seen := "streamstats current=f last(" + next + ") AS " + next
	if len(fields) > 0 {
		seen += " BY " + strings.Join(fields, " ")
	}
	p.note(x.Span, plan.NoteSequenceMatching, missingNote)
	return strings.Join(append(lines, "eval "+next+"=if("+tests[1]+", "+timeField+", null())", seen,
		"where ("+tests[0]+") AND (isnull("+next+") OR "+next+" - "+timeField+" > "+itoa(span)+")"), p.br()), nil
}

// sample writes tests that events with the same fields pass in any order.
func (p *printer) sample(x *plan.Sequence, lines, tests, fields []string) (string, *emit.Cannot) {
	if len(fields) == 0 || x.MaxSpan != nil || p.at+1 < len(p.came) {
		return "", emit.No(plan.NotMapped, "sequence")
	}
	name := p.unused("sample_step")
	counts, found := make([]string, len(tests)), make([]string, len(tests))
	for i, test := range tests {
		counts[i] = "count(eval(" + test + ")) AS " + name + itoa(i+1)
		found[i] = name + itoa(i+1) + ">0"
	}
	p.note(x.Span, plan.NoteSequenceMatching, sampleNote)
	return strings.Join(append(lines, "stats "+strings.Join(counts, ", ")+" BY "+strings.Join(fields, " "), "where "+strings.Join(found, " AND ")), p.br()), nil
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
