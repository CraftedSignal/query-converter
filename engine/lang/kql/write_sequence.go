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
	var own [][]string // the step's own key fields
	for _, step := range x.Steps {
		runs := 1
		if step.Runs != "" {
			n, err := strconv.Atoi(step.Runs)
			if err != nil || n < 1 || n > maxRuns {
				return no()
			}
			runs = n
		}
		if step.Missing || len(step.By) != len(x.Steps[0].By) {
			return no()
		}
		for run := range runs {
			steps = append(steps, step.Cond)
			name := seqPrefix + strconv.Itoa(len(steps))
			if run > 0 {
				name += seqRun
			}
			names = append(names, name)
			own = append(own, step.By)
		}
	}
	if len(steps) < 2 || len(steps) > maxRuns {
		return no()
	}

	lines, key, stepKeys := c.sequenceKeys(x, own)

	at := c.timeName(x.Span)
	rules := make([]string, len(steps))
	for i, cond := range steps {
		test := c.condition(cond)
		if i > 0 && x.MaxSpan != nil {
			test = combine(lvlAnd, []frag{test, leveled(at+" - "+seqPrefix+"1."+at+" <= "+c.value(x.MaxSpan), lvlTest)})
		}
		if stepKeys != nil {
			test = combine(lvlAnd, []frag{test, leveled(seqKey+" == "+stepKeys[i], lvlTest)})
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

// sequenceKeys writes the steps before the scan that make its key: the shared
// field, the shared fields as one value, or, where the steps have keys of
// their own, one row of each event under each key it can have; stepKeys then
// holds the key each step takes an event under.
func (c *speller) sequenceKeys(x *plan.Sequence, own [][]string) (lines []string, key string, stepKeys []string) {
	shared := make([]string, len(x.By))
	for i, name := range x.By {
		shared[i] = c.column(name, x.Span)
	}
	if len(own[0]) > 0 {
		var distinct []string
		for _, names := range own {
			fields := slices.Clone(shared)
			for _, name := range names {
				fields = append(fields, c.column(name, x.Span))
			}
			value := keyValue(fields)
			stepKeys = append(stepKeys, value)
			if each := "pack_array(" + value + ")"; !slices.Contains(distinct, each) {
				distinct = append(distinct, each)
			}
		}
		all := distinct[0]
		if len(distinct) > 1 {
			all = "set_union(" + strings.Join(distinct, ", ") + ")"
		}
		return []string{"extend " + seqKey + " = " + all, "mv-expand " + seqKey + " to typeof(string)", "where isnotempty(" + seqKey + ")"}, seqKey, stepKeys
	}
	if len(shared) == 0 {
		return nil, "", nil
	}
	have := make([]string, len(shared))
	for i, name := range shared {
		have[i] = "isnotempty(" + name + ")"
	}
	lines = []string{"where " + strings.Join(have, " and ")}
	if len(shared) == 1 {
		return lines, shared[0], nil
	}
	return append(lines, "extend "+seqKey+" = tostring(pack_array("+strings.Join(shared, ", ")+"))"), seqKey, nil
}

// keyValue is the key that fields make for one step: empty where one of them
// has no value.
func keyValue(fields []string) string {
	if len(fields) == 1 {
		return "tostring(" + fields[0] + ")"
	}
	have := make([]string, len(fields))
	for i, name := range fields {
		have[i] = "isnotempty(" + name + ")"
	}
	return "iff(" + strings.Join(have, " and ") + ", tostring(pack_array(" + strings.Join(fields, ", ") + ")), \"\")"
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
