package kql

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const whatSequence = "sequence"

// maxRuns bounds the steps that "with runs" is written out into.
const maxRuns = 100

// sequence writes an ordered sequence whose steps share their keys: scan keeps
// one pending match for each step and lets a newer one replace it, as the
// source does. The other forms are not written.
func (c *speller) sequence(x *plan.Sequence) ([]string, *emit.Cannot) {
	no := func() ([]string, *emit.Cannot) { return nil, emit.No(plan.NotMapped, whatSequence) }
	if !x.Ordered || x.Until != nil || c.takesSequenceName(x) {
		return no()
	}
	var steps []plan.Expr
	var names []string
	for _, step := range x.Steps {
		runs := 1
		if step.Runs != "" {
			n, err := strconv.Atoi(step.Runs)
			if err != nil || n < 1 || n > maxRuns {
				return no()
			}
			runs = n
		}
		if step.Missing || len(step.By) > 0 {
			return no()
		}
		for run := range runs {
			steps = append(steps, step.Cond)
			name := seqPrefix + strconv.Itoa(len(steps))
			if run > 0 {
				name += seqRun
			}
			names = append(names, name)
		}
	}
	if len(steps) < 2 || len(steps) > maxRuns {
		return no()
	}

	var lines []string
	keys := make([]string, len(x.By))
	have := make([]string, len(x.By))
	for i, name := range x.By {
		keys[i] = c.column(name, x.Span)
		have[i] = "isnotempty(" + keys[i] + ")"
	}
	key := ""
	if len(keys) > 0 {
		lines = append(lines, "where "+strings.Join(have, " and "))
		key = keys[0]
	}
	if len(keys) > 1 {
		key = seqKey
		lines = append(lines, "extend "+seqKey+" = tostring(pack_array("+strings.Join(keys, ", ")+"))")
	}

	at := c.timeName(x.Span)
	rules := make([]string, len(steps))
	for i, cond := range steps {
		test := c.condition(cond)
		if i > 0 && x.MaxSpan != nil {
			test = combine(lvlAnd, []frag{test, leveled(at+" - "+seqPrefix+"1."+at+" <= "+c.value(x.MaxSpan), lvlTest)})
		}
		rules[i] = "step " + names[i] + ": " + test.String() + " => " + seqStep + " = " + strconv.Itoa(i+1) + ";"
	}
	scan := []string{
		"sort by " + at + " asc",
		"scan with_match_id=" + seqID + " declare (" + seqStep + ": long) with (",
	}
	by := seqID
	if key == "" {
		lines = append(lines, scan[0], scan[1]+"\n    "+strings.Join(rules, "\n    ")+"\n)")
	} else {
		by = key + ", " + seqID
		lines = append(lines, "partition hint.strategy=native by "+key+" (\n    "+scan[0]+"\n    | "+scan[1]+"\n        "+strings.Join(rules, "\n        ")+"\n    )\n)")
	}
	lines = append(lines,
		"summarize "+seqStep+" = max("+seqStep+"), "+seqEvents+" = make_list(pack_all()) by "+by,
		"where "+seqStep+" == "+strconv.Itoa(len(steps)))
	c.w.Note(x.Span, plan.NoteSequenceMatching, "Written with scan: an event that matches a step again before the next step is found is listed too, and each row is one sequence with its events in %s.", seqEvents)
	return lines, nil
}

// takesSequenceName reports whether the query has a column with a name that
// the written sequence makes itself.
func (c *speller) takesSequenceName(x *plan.Sequence) bool {
	names := []string{seqKey, seqID, seqStep, seqEvents}
	for i := range x.Steps {
		names = append(names, seqPrefix+strconv.Itoa(i+1))
	}
	taken := false
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		reads := plan.StageReads(st)
		for _, e := range plan.StageExprs(st) {
			reads = append(reads, plan.Reads(e)...)
		}
		for _, name := range reads {
			taken = taken || slices.Contains(names, name)
		}
	})
	return taken
}
