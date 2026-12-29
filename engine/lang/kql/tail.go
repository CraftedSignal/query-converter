package kql

// Kusto's take has no order of its own, and a reader states the order of its
// language wherever a step reads it: the last rows of an order nobody stated
// are not written. EQL "head" returns the earliest matches and "tail" the most
// recent ones (the EQL pipe reference); of sequences those are ordered here by
// their last event, which is taken out of the events a sequence holds
// (learn.microsoft.com/kusto/query/mv-apply-operator, top-operator).

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	whatTail = "tail"
	seqTime  = "seq_time" // the time of the last event of a sequence
	seqEvent = "seq_event"
)

// afterSequence reports whether the rows that reach the step at i are
// sequences: only steps that drop some of them stand between.
func afterSequence(stages []plan.Stage, i int, own bool) bool {
	for i--; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *plan.Dedup:
			// The first sequence of each key is a sequence still.
			if !keepsFirst(x, own) {
				return false
			}
		case *plan.Filter, *plan.Limit:
		case *plan.Aggregate:
			// What is added to every row leaves each row its sequence.
			if x.Scope != plan.PerRow {
				return false
			}
		case *plan.Sequence:
			return true
		default:
			return false
		}
	}
	return false
}

// sequenceTimes takes the time of the last event out of the events a sequence
// holds; at names the time of an event.
func sequenceTimes(at string) string {
	return "mv-apply " + seqEvent + " = " + seqEvents + " on (summarize " + seqTime + " = max(todatetime(" + seqEvent + "." + at + ")))"
}

// sequenceLimit writes the first n sequences, or the last ones, where at
// names the time of an event.
func sequenceLimit(n string, tail bool, at string) []string {
	times := sequenceTimes(at)
	if tail {
		return []string{times, "top " + n + " by " + seqTime + " desc", "sort by " + seqTime + " asc", "project-away " + seqTime}
	}
	return []string{times, "top " + n + " by " + seqTime + " asc", "project-away " + seqTime}
}

// limitedSequences reads that text, at the start of parts, after the stages
// before, and returns the limit and the number of parts it took, or 0.
func (p *parser) limitedSequences(parts [][2]int, before []plan.Stage) (plan.Stage, int) {
	if len(parts) < 3 || p.toks[parts[0][0]].text != "mv" || !afterSequence(append(slices.Clone(before), nil), len(before), true) {
		return nil, 0
	}
	top := p.sub(parts[1][0], parts[1][1])
	if top.done() || top.next().text != "top" || top.done() {
		return nil, 0
	}
	n := top.next().text
	for _, tail := range []bool{false, true} {
		size := 3
		if tail {
			size = 4
		}
		if len(parts) < size {
			break
		}
		have := p.toks[parts[0][0]:parts[size-1][1]]
		for _, at := range eventTimeNames {
			if p.sameTokens(have, sequenceLimit(n, tail, at)) {
				return &plan.Limit{Span: p.span(parts[0][0], parts[size-1][1]), N: n, Tail: tail}, size
			}
		}
	}
	return nil, 0
}
