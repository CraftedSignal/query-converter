package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

const (
	arrow     = " → "
	totalName = "total"
	// none labels a conversion that has no tier or no fidelity: a failure, an
	// error or an unfinished source.
	none = "none"

	topCarried  = 40
	topBlockers = 15
	// maxBlockerPairs: a run of more pairs prints the blockers of the bar
	// pairs only; the report file has all of them.
	maxBlockerPairs = 6
	maxExamples     = 10
	topDifferences  = 12
	notCompared     = "not-compared"
	// gradeProven is the row of the read-back counts that holds the answers
	// of the proven subset; they are graded exact or notes like the others.
	gradeProven  = "proven"
	carriedRunes = 100
	sourceRunes  = 200

	releaseBar = 0.02
)

// barPairs are the pairs the release bar is set on.
var barPairs = []string{plan.KQL + arrow + plan.SPL, plan.SPL + arrow + plan.KQL}

var (
	statuses   = []string{"success", "warning", "partial", "incomplete", "empty", "error", failurePanic, failureTimeout}
	tiers      = []string{"1", "2", none}
	fidelities = []string{translate.Exact, translate.Notes, translate.Partial, translate.Unread, none}
)

// tally counts the conversions of one pair, or of all. Shares are filled in
// after counting; every share but NativeSteps is of Conversions.
type tally struct {
	Pair        string         `json:"pair"`
	Conversions int            `json:"conversions"`
	Output      int            `json:"output"`
	Status      map[string]int `json:"status"`
	Tier        map[string]int `json:"tier"`
	Fidelity    map[string]int `json:"fidelity"`
	Steps       int            `json:"steps"`
	Native      int            `json:"nativeSteps"`
	// Lossy counts conversions that carry at least one part with a lossy reason.
	Lossy int `json:"lossyCarried"`
	// Unread counts the ones of them in which every lossy part is one the
	// reader could not read: a source that is no query of its language, or a
	// gap of the reader.
	Unread int `json:"lossyUnreadableOnly"`
	// Agreement counts the tier-two results with text by grade and by
	// whether the text, read back by the target's reader, is the same query
	// as the source: translate.Same, translate.Differs or notCompared. A run
	// that reads back the proven subset counts its answers under gradeProven.
	Agreement map[string]map[string]int `json:"agreement"`
	// Alone counts the answers of the proven subset that were read back, by
	// that reading and by the grade the total translation gives the same
	// conversion when it answers alone.
	Alone      map[string]map[string]int `json:"provenAlone,omitempty"`
	SelfChecks int                       `json:"selfChecks"`
	// Regraded counts conversions that were graded exact or notes although
	// they carry a lossy part or show no output; they count as partial.
	Regraded int `json:"regraded"`
	// Display counts the conversions graded exact or notes that keep a step
	// as text because it only changes how results are shown, by the kind of
	// the step (a chart, the columns, the order, computed columns). A
	// conversion counts once for each kind it keeps.
	Display map[string]int `json:"display"`

	Shares shares `json:"shares"`
}

type shares struct {
	Output       float64            `json:"output"`
	ExactOrNotes float64            `json:"exactOrNotes"`
	LossyCarried float64            `json:"lossyCarried"`
	NativeSteps  float64            `json:"nativeSteps"`
	Status       map[string]float64 `json:"status"`
	Tier         map[string]float64 `json:"tier"`
	Fidelity     map[string]float64 `json:"fidelity"`
}

func newTally(pair string) *tally {
	return &tally{Pair: pair, Status: map[string]int{}, Tier: map[string]int{}, Fidelity: map[string]int{}, Agreement: map[string]map[string]int{}, Display: map[string]int{}}
}

type carriedRow struct {
	Count   int    `json:"count"`
	Reason  string `json:"reason"`
	What    string `json:"what"`
	Source  string `json:"source"`
	Example string `json:"example"`
}

// blockerRow says how many queries of one pair a kind of part keeps partial.
type blockerRow struct {
	Reason string `json:"reason"`
	What   string `json:"what"`
	// Queries have a part of this kind. For Sole of them it is the only kind:
	// translating it makes them complete.
	Queries int `json:"queries"`
	Sole    int `json:"sole"`
}

type countRow struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// differenceRow is one kind of difference between a source and its
// translation read back: the step the source has and the step the result has
// in the first line that differs.
type differenceRow struct {
	Kind    string `json:"kind"`
	Count   int    `json:"count"`
	Grade   string `json:"grade"`
	Source  string `json:"source"`
	Example string `json:"example"`
}

type example struct {
	Pair    string `json:"pair"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

type runInfo struct {
	Corpora string `json:"corpora,omitempty"`
	// Corpus lists the files of a run that did not read the directory.
	Corpus []string `json:"corpus,omitempty"`
	Source string   `json:"source,omitempty"`
	Target string   `json:"target,omitempty"`
	// Engine is the engine that was measured, OneTarget is set when each query went
	// into one other language only.
	Engine       string         `json:"engine,omitempty"`
	OneTarget    bool           `json:"oneTarget,omitempty"`
	Sample       int            `json:"sample"`
	Workers      int            `json:"workers"`
	Queries      map[string]int `json:"queries"`
	SkippedLines int            `json:"skippedLines"`
	Seconds      float64        `json:"seconds"`
}

type report struct {
	Run   runInfo  `json:"run"`
	Pairs []*tally `json:"pairs"`
	Total *tally   `json:"total"`
	// Carried holds the top lossy carried parts and Notes the note codes, both
	// by target language. Errors counts the codes of error answers.
	Carried map[string][]carriedRow `json:"carried"`
	// Blockers, by pair: the kinds of lossy parts by the queries they hold
	// back, the sole blockers first.
	Blockers map[string][]blockerRow `json:"blockers"`
	Notes    map[string][]countRow   `json:"notes"`
	Errors   []countRow              `json:"errors"`
	// Differences, by pair: the kinds of difference between a source and its
	// translation read back, most frequent first.
	Differences map[string][]differenceRow `json:"differences"`

	SelfChecks        map[string]int `json:"selfChecks"`
	SelfCheckNames    []countRow     `json:"selfCheckNames"`
	SelfCheckExamples []example      `json:"selfCheckExamples"`
	Panics            int            `json:"panics"`
	Timeouts          int            `json:"timeouts"`
	EngineFailures    int            `json:"engineFailures"`
	FailureExamples   []example      `json:"failureExamples"`
}

type carriedKey struct{ reason, what, source string }

// summary counts conversions as they come. They are added in the order of
// the jobs: an example in the report is the first of its kind.
type summary struct {
	r           *report
	pairs       map[string]*tally
	carried     map[string]map[carriedKey]*carriedRow
	blockers    map[string]map[carriedKey]*blockerRow
	checkNames  map[string]int
	notes       map[string]map[string]int
	errorCodes  map[string]int
	differences map[string]map[string]*differenceRow
	// kinds are the differences of each pair by the place where the two
	// queries part; nil when the run writes no differences file.
	kinds map[string]*kindTable
	// selfChecked lists every conversion that did not pass its own check
	// (pair, check, query), for the differences file.
	selfChecked []string
	// readProven: the answers of the proven subset were read back as well.
	readProven bool
}

func newSummary(kinds, readProven bool) *summary {
	s := &summary{
		readProven: readProven,
		r: &report{
			Total: newTally(totalName), Carried: map[string][]carriedRow{}, Notes: map[string][]countRow{},
			SelfChecks: map[string]int{}, SelfCheckExamples: []example{}, FailureExamples: []example{},
		},
		pairs:       map[string]*tally{},
		carried:     map[string]map[carriedKey]*carriedRow{},
		blockers:    map[string]map[carriedKey]*blockerRow{},
		checkNames:  map[string]int{},
		notes:       map[string]map[string]int{},
		errorCodes:  map[string]int{},
		differences: map[string]map[string]*differenceRow{},
	}
	if kinds {
		s.kinds = map[string]*kindTable{}
	}
	return s
}

func (s *summary) add(j job, got result) {
	r, pairs, carried, blockers, checkNames, notes, errorCodes, differences := s.r, s.pairs, s.carried, s.blockers, s.checkNames, s.notes, s.errorCodes, s.differences
	{
		response := got.response
		name := j.query.Lang + arrow + j.target
		pair := pairs[name]
		if pair == nil {
			pair = newTally(name)
			pairs[name] = pair
		}

		lossy, unread := false, true
		kinds := map[carriedKey]bool{}
		shown := map[string]bool{}
		for _, part := range response.Carried {
			if plan.Reason(part.Reason) == plan.Display {
				shown[part.What] = true
			}
			if !plan.Reason(part.Reason).Lossy() {
				continue
			}
			lossy = true
			// A part a fixed-shape language keeps only because an earlier
			// step is carried is a consequence, never the blocker.
			if part.What != emit.AfterCarried {
				kinds[carriedKey{reason: part.Reason, what: part.What}] = true
				unread = unread && plan.Reason(part.Reason) == plan.Unreadable
			}
			key := carriedKey{part.Reason, part.What, part.Language}
			if carried[j.target] == nil {
				carried[j.target] = map[carriedKey]*carriedRow{}
			}
			row := carried[j.target][key]
			if row == nil {
				row = &carriedRow{Reason: key.reason, What: key.what, Source: key.source, Example: short(part.Text, carriedRunes)}
				carried[j.target][key] = row
			}
			row.Count++
		}
		for kind := range kinds {
			if blockers[name] == nil {
				blockers[name] = map[carriedKey]*blockerRow{}
			}
			row := blockers[name][kind]
			if row == nil {
				row = &blockerRow{Reason: kind.reason, What: kind.what}
				blockers[name][kind] = row
			}
			row.Queries++
			if len(kinds) == 1 {
				row.Sole++
			}
		}
		for _, note := range response.Notes {
			if notes[j.target] == nil {
				notes[j.target] = map[string]int{}
			}
			notes[j.target][note.Code]++
		}

		status, tier, fidelity := response.Status, fmt.Sprint(response.Tier), response.Fidelity
		if got.failure != "" {
			status = got.failure
		}
		if response.Tier == 0 {
			tier = none
		}
		if fidelity == "" {
			fidelity = none
		}
		regraded := (fidelity == translate.Exact || fidelity == translate.Notes) && (lossy || response.Output == "")
		if regraded {
			fidelity = translate.Partial
		}

		failed := func(message string) {
			if len(r.FailureExamples) < maxExamples {
				r.FailureExamples = append(r.FailureExamples, example{Pair: name, Source: short(j.query.Query, sourceRunes), Message: message})
			}
		}
		switch got.failure {
		case failurePanic:
			r.Panics++
			failed(failurePanic + ": " + got.message)
		case failureTimeout:
			r.Timeouts++
			failed(failureTimeout + ": " + got.message)
		}
		if response.Status == "error" {
			for _, d := range response.Diagnostics {
				if d.Severity == "error" {
					errorCodes[d.Code]++
				}
			}
			if hasCode(response, codeEngineFailure) {
				r.EngineFailures++
				failed(codeEngineFailure)
			}
		}
		selfChecked := false
		for _, d := range response.Diagnostics {
			if d.Code != codeSelfCheck {
				continue
			}
			selfChecked = true
			r.SelfChecks[name]++
			checkNames[got.selfCheck]++
			if s.kinds != nil {
				s.selfChecked = append(s.selfChecked, name+"\t"+got.selfCheck+"\t"+strings.ReplaceAll(j.query.Query, "\n", " ⏎ "))
			}
			if len(r.SelfCheckExamples) < maxExamples {
				r.SelfCheckExamples = append(r.SelfCheckExamples, example{Pair: name, Source: short(j.query.Query, sourceRunes), Message: d.Message})
			}
		}

		agreement, grade := "", fidelity
		switch {
		case response.Output == "" || selfChecked:
		case response.Tier == tierProven && s.readProven:
			grade = gradeProven
			fallthrough
		case response.Tier == tierTotal:
			if agreement = got.agreement; agreement == "" {
				agreement = notCompared
			}
		}
		if agreement == translate.Differs {
			kind := differenceKind(got.difference) + " (" + grade + ")"
			if differences[name] == nil {
				differences[name] = map[string]*differenceRow{}
			}
			row := differences[name][kind]
			if row == nil {
				row = &differenceRow{Kind: kind, Grade: grade, Source: short(j.query.Query, sourceRunes), Example: got.difference}
				differences[name][kind] = row
			}
			row.Count++
			s.kind(name, grade, j.query.Query, got)
		}

		for _, t := range []*tally{pair, r.Total} {
			if agreement != "" {
				if t.Agreement[grade] == nil {
					t.Agreement[grade] = map[string]int{}
				}
				t.Agreement[grade][agreement]++
				if grade == gradeProven {
					if t.Alone == nil {
						t.Alone = map[string]map[string]int{}
					}
					if t.Alone[agreement] == nil {
						t.Alone[agreement] = map[string]int{}
					}
					t.Alone[agreement][got.alone]++
				}
			}
			t.Conversions++
			t.Status[status]++
			t.Tier[tier]++
			t.Fidelity[fidelity]++
			t.Steps += got.steps
			t.Native += got.native
			if response.Output != "" {
				t.Output++
			}
			if lossy {
				t.Lossy++
				if unread {
					t.Unread++
				}
			}
			if selfChecked {
				t.SelfChecks++
			}
			if regraded {
				t.Regraded++
			}
			if fidelity == translate.Exact || fidelity == translate.Notes {
				for what := range shown {
					t.Display[what]++
				}
			}
		}
	}
}

// report closes the count.
func (s *summary) report() *report {
	r, pairs, carried, blockers, checkNames, notes, errorCodes, differences := s.r, s.pairs, s.carried, s.blockers, s.checkNames, s.notes, s.errorCodes, s.differences
	for _, source := range languages {
		for _, target := range languages {
			if t := pairs[source+arrow+target]; t != nil {
				t.fill()
				r.Pairs = append(r.Pairs, t)
			}
		}
	}
	r.Total.fill()
	for target, rows := range carried {
		var list []carriedRow
		for _, row := range rows {
			list = append(list, *row)
		}
		slices.SortFunc(list, func(a, b carriedRow) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.What, b.What), cmp.Compare(a.Source, b.Source))
		})
		r.Carried[target] = list[:min(len(list), topCarried)]
	}
	r.Blockers = map[string][]blockerRow{}
	for pair, rows := range blockers {
		var list []blockerRow
		for _, row := range rows {
			list = append(list, *row)
		}
		slices.SortFunc(list, func(a, b blockerRow) int {
			return cmp.Or(cmp.Compare(b.Sole, a.Sole), cmp.Compare(b.Queries, a.Queries), cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.What, b.What))
		})
		r.Blockers[pair] = list
	}
	r.Differences = map[string][]differenceRow{}
	for pair, rows := range differences {
		var list []differenceRow
		for _, row := range rows {
			list = append(list, *row)
		}
		slices.SortFunc(list, func(a, b differenceRow) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Kind, b.Kind))
		})
		r.Differences[pair] = list
	}
	r.SelfCheckNames = ranked(checkNames)
	for target, counts := range notes {
		r.Notes[target] = ranked(counts)
	}
	r.Errors = ranked(errorCodes)
	return r
}

// differenceKind names a difference by the step of the source and the step
// of the result in the first line that differs ("filter / filter").
func differenceKind(difference string) string {
	step := func(line string) string {
		_, rest, _ := strings.Cut(line, ": ")
		word, _, _ := strings.Cut(rest, " ")
		return word
	}
	source, result, _ := strings.Cut(difference, "\n")
	return step(source) + " / " + step(result)
}

const (
	// maxKinds is how many kinds of difference one pair keeps apart; what
	// comes after is counted together.
	maxKinds = 5000
	// topKinds is how many of them the differences file shows for a pair.
	topKinds = 200
	// kindToken, kindBefore and kindAfter cut what the file shows of a line.
	kindToken, kindBefore, kindAfter = 40, 60, 160
	kindRunes                        = 300
)

// kindRow is one kind of difference with its shortest query.
type kindRow struct {
	count                       int
	source, result, query, text string
}

type kindTable struct {
	rows  map[string]*kindRow
	total int
	// more counts the differences beyond maxKinds kinds.
	more int
}

// kind counts a read-back difference by the place where the line of the
// source and the line of the result part: the grade, the two steps and the
// two tokens there.
func (s *summary) kind(pair, grade, query string, got result) {
	if s.kinds == nil {
		return
	}
	table := s.kinds[pair]
	if table == nil {
		table = &kindTable{rows: map[string]*kindRow{}}
		s.kinds[pair] = table
	}
	table.total++
	a, b, _ := strings.Cut(got.difference, "\n")
	_, a, _ = strings.Cut(a, ": ")
	_, b, _ = strings.Cut(b, ": ")
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	token := func(line string) string {
		start := min(at, len(line))
		for start > 0 && !strings.ContainsRune(" ([{", rune(line[start-1])) {
			start--
		}
		if start > 0 && line[start-1] == '(' {
			start--
		}
		end := min(at, len(line))
		for end < len(line) && !strings.ContainsRune(" )]},", rune(line[end])) {
			end++
		}
		return line[start:min(end, start+kindToken)]
	}
	stepA, _, _ := strings.Cut(a, " ")
	stepB, _, _ := strings.Cut(b, " ")
	name := fmt.Sprintf("[%s] %s / %s | %s <> %s", grade, stepA, stepB, token(a), token(b))
	row := table.rows[name]
	if row == nil {
		if len(table.rows) >= maxKinds {
			table.more++
			return
		}
		row = &kindRow{}
		table.rows[name] = row
	}
	row.count++
	if row.query == "" || len(query) < len(row.query) {
		from := max(0, at-kindBefore)
		row.source, row.result = a[min(from, len(a)):min(len(a), at+kindAfter)], b[min(from, len(b)):min(len(b), at+kindAfter)]
		row.query, row.text = query, got.response.Output
	}
}

// kindsText is the differences file: for every pair its kinds of difference,
// the most frequent first.
func (s *summary) kindsText(pairs []*tally) string {
	var b strings.Builder
	line := func(text string) string {
		text = strings.ReplaceAll(text, "\n", " ⏎ ")
		if runes := []rune(text); len(runes) > kindRunes {
			return string(runes[:kindRunes]) + "…"
		}
		return text
	}
	for _, pair := range pairs {
		table := s.kinds[pair.Pair]
		if table == nil {
			continue
		}
		names := slices.Sorted(maps.Keys(table.rows))
		slices.SortStableFunc(names, func(x, y string) int { return cmp.Compare(table.rows[y].count, table.rows[x].count) })
		fmt.Fprintf(&b, "=== %s: %d differences, %d kinds\n", pair.Pair, table.total, len(names))
		for _, name := range names[:min(len(names), topKinds)] {
			row := table.rows[name]
			fmt.Fprintf(&b, "%5d  %s\n       source: …%s\n       result: …%s\n       query:  %s\n       text:   %s\n", row.count, name, row.source, row.result, line(row.query), line(row.text))
		}
		if more := len(names) - topKinds; more > 0 {
			fmt.Fprintf(&b, "       and %d more kinds\n", more)
		}
		if table.more > 0 {
			fmt.Fprintf(&b, "       and %d differences of kinds beyond the first %d\n", table.more, maxKinds)
		}
	}
	if len(s.selfChecked) > 0 {
		slices.Sort(s.selfChecked)
		fmt.Fprintf(&b, "=== translations that did not pass their own check: %d (pair, check, query)\n%s\n", len(s.selfChecked), strings.Join(s.selfChecked, "\n"))
	}
	return b.String()
}

func ranked(counts map[string]int) []countRow {
	rows := []countRow{}
	for _, code := range slices.Sorted(maps.Keys(counts)) {
		rows = append(rows, countRow{code, counts[code]})
	}
	slices.SortStableFunc(rows, func(a, b countRow) int { return cmp.Compare(b.Count, a.Count) })
	return rows
}

func share(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

func (t *tally) fill() {
	of := func(counts map[string]int, keys []string) map[string]float64 {
		out := map[string]float64{}
		for _, key := range keys {
			out[key] = share(counts[key], t.Conversions)
		}
		return out
	}
	t.Shares = shares{
		Output:       share(t.Output, t.Conversions),
		ExactOrNotes: share(t.Fidelity[translate.Exact]+t.Fidelity[translate.Notes], t.Conversions),
		LossyCarried: share(t.Lossy, t.Conversions),
		NativeSteps:  share(t.Native, t.Steps),
		Status:       of(t.Status, statuses),
		Tier:         of(t.Tier, tiers),
		Fidelity:     of(t.Fidelity, fidelities),
	}
}

// broken reports whether the run must fail.
func (r *report) broken() bool {
	return r.Panics+r.Timeouts+r.EngineFailures+r.Total.SelfChecks > 0
}

// short collapses white space and cuts after limit characters.
func short(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// percent never rounds a share that is not all or nothing to 0% or 100%.
func percent(part, whole int) string {
	if whole == 0 {
		return "n/a"
	}
	p := 100 * share(part, whole)
	switch {
	case part > 0 && p < 0.05:
		return "<0.1%"
	case part < whole && p >= 99.95:
		return ">99.9%"
	}
	return fmt.Sprintf("%.1f%%", p)
}

func table(w io.Writer, header []string, rows [][]string) {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range append([][]string{header}, rows...) {
		fmt.Fprintln(t, "  "+strings.Join(row, "\t"))
	}
	t.Flush()
}

func (r *report) print(w io.Writer) {
	all := append(slices.Clone(r.Pairs), r.Total)
	queries := 0
	for _, n := range r.Run.Queries {
		queries += n
	}
	fmt.Fprintf(w, "coverage: %d queries, %d conversions, %d workers, %.1fs, %d corpus lines skipped\n", queries, r.Total.Conversions, r.Run.Workers, r.Run.Seconds, r.Run.SkippedLines)
	if r.Run.Engine != "" {
		fmt.Fprintf(w, "  engine: %s\n", r.Run.Engine)
	}
	if r.Run.OneTarget {
		fmt.Fprintf(w, "  each query into one other language, taken in turn\n")
	}
	for _, name := range r.Run.Corpus {
		fmt.Fprintf(w, "  corpus: %s\n", name)
	}
	for _, lang := range languages {
		if n := r.Run.Queries[lang]; n > 0 {
			fmt.Fprintf(w, "  %-6s %d queries\n", lang, n)
		}
	}

	// section prints one table with a row per pair and the total.
	section := func(title string, header []string, cells func(*tally) []string) {
		fmt.Fprintf(w, "\n%s\n", title)
		var rows [][]string
		for _, t := range all {
			rows = append(rows, append([]string{t.Pair, fmt.Sprint(t.Conversions)}, cells(t)...))
		}
		table(w, append([]string{"pair", "n"}, header...), rows)
	}
	columns := func(keys []string, counts func(*tally) map[string]int) func(*tally) []string {
		return func(t *tally) []string {
			var cells []string
			for _, key := range keys {
				cells = append(cells, percent(counts(t)[key], t.Conversions))
			}
			return cells
		}
	}
	section("1a. Output, fidelity and native steps (steps: tier two only)",
		append([]string{"output"}, append(slices.Clone(fidelities), "native steps", "steps", "native%")...),
		func(t *tally) []string {
			cells := append([]string{percent(t.Output, t.Conversions)}, columns(fidelities, func(t *tally) map[string]int { return t.Fidelity })(t)...)
			return append(cells, fmt.Sprint(t.Native), fmt.Sprint(t.Steps), percent(t.Native, t.Steps))
		})
	section("1b. Status", statuses, columns(statuses, func(t *tally) map[string]int { return t.Status }))
	section("1c. Tier", tiers, columns(tiers, func(t *tally) map[string]int { return t.Tier }))

	fmt.Fprintf(w, "\n2. Headline\n")
	total := r.Total
	fmt.Fprintf(w, "  conversions with output:       %s (%d of %d)\n", percent(total.Output, total.Conversions), total.Output, total.Conversions)
	exact := total.Fidelity[translate.Exact] + total.Fidelity[translate.Notes]
	fmt.Fprintf(w, "  conversions exact or notes:    %s (%d of %d)\n", percent(exact, total.Conversions), exact, total.Conversions)
	fmt.Fprintf(w, "  regraded to partial:           %d\n", total.Regraded)
	if len(total.Display) > 0 {
		whats := slices.Sorted(maps.Keys(total.Display))
		var cells []string
		for _, what := range whats {
			cells = append(cells, fmt.Sprintf("%s %d", what, total.Display[what]))
		}
		fmt.Fprintf(w, "  exact or notes with a step kept as display only, by kind: %s\n", strings.Join(cells, ", "))
	}
	for _, name := range barPairs {
		i := slices.IndexFunc(r.Pairs, func(t *tally) bool { return t.Pair == name })
		if i < 0 {
			fmt.Fprintf(w, "  %s with a lossy part:   not run\n", name)
			continue
		}
		t := r.Pairs[i]
		translated := t.Fidelity[translate.Exact] + t.Fidelity[translate.Notes]
		verdict := "not met"
		// The bar is met only if what is not translated, for any reason,
		// stays under it: a failed conversion carries no part.
		if share(t.Conversions-translated, t.Conversions) < releaseBar {
			verdict = "met"
		}
		fmt.Fprintf(w, "  %s with a lossy part:   %s (%d of %d); not exact or notes: %s; bar under %.0f%%: %s\n",
			name, percent(t.Lossy, t.Conversions), t.Lossy, t.Conversions,
			percent(t.Conversions-translated, t.Conversions), 100*releaseBar, verdict)
		fmt.Fprintf(w, "    of these, with only parts the reader could not read: %d; the others: %s (%d of %d)\n",
			t.Unread, percent(t.Lossy-t.Unread, t.Conversions), t.Lossy-t.Unread, t.Conversions)
	}

	fmt.Fprintf(w, "\n3. Carried parts with a lossy reason, by target (top %d; count of parts)\n", topCarried)
	for _, target := range languages {
		rows := r.Carried[target]
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n  to %s\n", target)
		var cells [][]string
		for _, row := range rows {
			cells = append(cells, []string{fmt.Sprint(row.Count), row.Reason, row.What, row.Source, row.Example})
		}
		table(w, []string{"count", "reason", "what", "source", "example"}, cells)
	}
	if len(r.Carried) == 0 {
		fmt.Fprintln(w, "  none")
	}

	fmt.Fprintf(w, "\n3b. What keeps a query partial, by pair (top %d; sole: queries in which it is the only kind of lossy part)\n", topBlockers)
	for _, t := range r.Pairs {
		rows := r.Blockers[t.Pair]
		if len(rows) == 0 || (len(r.Pairs) > maxBlockerPairs && !slices.Contains(barPairs, t.Pair)) {
			continue
		}
		fmt.Fprintf(w, "\n  %s: %d of %d queries have a lossy part\n", t.Pair, t.Lossy, t.Conversions)
		var cells [][]string
		for _, row := range rows[:min(len(rows), topBlockers)] {
			cells = append(cells, []string{fmt.Sprint(row.Sole), fmt.Sprint(row.Queries), row.Reason, row.What})
		}
		table(w, []string{"sole", "queries", "reason", "what"}, cells)
		if more := len(rows) - topBlockers; more > 0 {
			fmt.Fprintf(w, "  and %d more kinds (all are in the JSON output)\n", more)
		}
	}

	fmt.Fprintf(w, "\n4. Note codes, by target\n")
	for _, target := range languages {
		for _, row := range r.Notes[target] {
			fmt.Fprintf(w, "  %-6s %7d  %s\n", target, row.Count, row.Code)
		}
	}
	if len(r.Notes) == 0 {
		fmt.Fprintln(w, "  none")
	}

	examples := func(list []example) {
		for _, e := range list {
			fmt.Fprintf(w, "  %s: %s\n    %s\n", e.Pair, e.Message, e.Source)
		}
	}
	fmt.Fprintf(w, "\n5. Self-check diagnostics (bar: zero): %d\n", r.Total.SelfChecks)
	for _, t := range r.Pairs {
		if n := r.SelfChecks[t.Pair]; n > 0 {
			fmt.Fprintf(w, "  %-14s %d\n", t.Pair, n)
		}
	}
	for _, row := range r.SelfCheckNames {
		fmt.Fprintf(w, "  %7d  %s\n", row.Count, row.Code)
	}
	examples(r.SelfCheckExamples)

	fmt.Fprintf(w, "\n5b. Read back: is the translated text, read by the target's own reader, the same query as the source without its carried parts? (tier two, results with text)\n")
	var agreed [][]string
	for _, t := range all {
		row := []string{t.Pair}
		for _, grade := range []string{translate.Exact, translate.Notes, translate.Partial} {
			counts := t.Agreement[grade]
			compared := counts[translate.Same] + counts[translate.Differs]
			row = append(row, fmt.Sprintf("%d of %d", counts[translate.Same], compared), fmt.Sprint(counts[translate.Differs]), fmt.Sprint(counts[notCompared]))
		}
		agreed = append(agreed, row)
	}
	table(w, []string{"pair", "exact: same", "differs", "not compared", "notes: same", "differs", "not compared", "partial: same", "differs", "not compared"}, agreed)
	if len(r.Total.Agreement[gradeProven]) > 0 {
		fmt.Fprintf(w, "\n  The answers of the proven subset, read the same way (not compared: a part of the source or of the answer is not read)\n")
		var proven [][]string
		for _, t := range all {
			counts := t.Agreement[gradeProven]
			compared := counts[translate.Same] + counts[translate.Differs]
			proven = append(proven, []string{t.Pair, fmt.Sprintf("%d of %d", counts[translate.Same], compared), fmt.Sprint(counts[translate.Differs]), fmt.Sprint(counts[notCompared])})
		}
		table(w, []string{"pair", "same", "differs", "not compared"}, proven)
		fmt.Fprintf(w, "\n  The same answers by the grade of the total translation alone (answers read the same / read differently / not compared)\n")
		var alone [][]string
		for _, t := range all {
			row := []string{t.Pair}
			for _, grade := range []string{translate.Exact, translate.Notes, translate.Partial, translate.Unread, ""} {
				row = append(row, fmt.Sprintf("%d / %d / %d", t.Alone[translate.Same][grade], t.Alone[translate.Differs][grade], t.Alone[notCompared][grade]))
			}
			alone = append(alone, row)
		}
		table(w, []string{"pair", "exact", "notes", "partial", "unread", "no grade"}, alone)
	}
	for _, t := range r.Pairs {
		rows := r.Differences[t.Pair]
		if len(rows) == 0 || (len(r.Pairs) > maxBlockerPairs && !slices.Contains(barPairs, t.Pair)) {
			continue
		}
		fmt.Fprintf(w, "\n  %s: kinds of difference (source step / result step, grade)\n", t.Pair)
		for _, row := range rows[:min(len(rows), topDifferences)] {
			fmt.Fprintf(w, "  %6d  %s\n          %s\n          %s\n", row.Count, row.Kind, strings.ReplaceAll(row.Example, "\n", "\n          "), row.Source)
		}
		if more := len(rows) - topDifferences; more > 0 {
			fmt.Fprintf(w, "  and %d more kinds (all are in the JSON output)\n", more)
		}
	}

	fmt.Fprintf(w, "\n6. Failures: %d panics, %d timeouts, %d engine failures\n", r.Panics, r.Timeouts, r.EngineFailures)
	examples(r.FailureExamples)
	fmt.Fprintf(w, "  error codes of answers with status error:\n")
	for _, row := range r.Errors {
		fmt.Fprintf(w, "  %7d  %s\n", row.Count, row.Code)
	}
	if len(r.Errors) == 0 {
		fmt.Fprintln(w, "  none")
	}

	verdict := "PASS"
	if r.broken() {
		verdict = "FAIL (exit code 1)"
	}
	fmt.Fprintf(w, "\nresult: %s\n", verdict)
}
