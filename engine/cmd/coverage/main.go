// Command coverage is the scoreboard of the query converter: it converts
// every query of the corpora into the other languages and measures how much
// is translated natively and what is carried as text instead.
//
//	GOWORK=off go run ./cmd/coverage [-corpora DIR | -corpus LANG=FILE ...] [-source LANG] [-target LANG]
//	    [-sample N] [-one-target] [-engine convert|both|total] [-read-proven] [-out FILE] [-differences FILE]
//	    [-results FILE] [-workers N]
//
// It exits with 1 when a conversion panicked, timed out, failed in the engine
// or did not pass its self-check, and with 2 when it could not measure.
package main

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

const (
	defaultCorpora = "../docs/superpowers/evidence/corpora"
	corpusPattern  = "*.jsonl"
	compressed     = ".gz"
	// deadline is how long one call into the engine may take.
	deadline = 20 * time.Second
	// batch is how many conversions run before their results are counted: the
	// results of a run of any size take the memory of one batch.
	batch = 4096
	// progressEvery is how often a long run says on stderr how far it is.
	progressEvery = 30 * time.Second

	// The engines a run can measure: what Convert answers, the total
	// translation with no reading of the source beside it, and the order
	// before (the proven subset first).
	engineConvert = "convert"
	engineBoth    = "both"
	engineTotal   = "total"

	exitBroken  = 1
	exitNoStart = 2

	// tierProven and tierTotal are converter.Response.Tier.
	tierProven, tierTotal = 1, 2

	codeSelfCheck     = "self-check"
	codeEngineFailure = "engine-failure"
)

var languages = []string{plan.KQL, plan.SPL, plan.Sigma, plan.EQL, plan.LEQL, plan.FQL}

// files is a flag that may be given more than once.
type files []string

func (f *files) String() string     { return strings.Join(*f, ",") }
func (f *files) Set(v string) error { *f = append(*f, v); return nil }

type options struct {
	corpora, source, target, out, differences, results, engine string
	corpus                                                     files
	sample, workers                                            int
	oneTarget, readProven                                      bool
}

type query struct {
	Lang  string `json:"lang"`
	Query string `json:"query"`
}

type job struct {
	query  query
	target string
}

// result is what is measured of one conversion.
type result struct {
	response converter.Response
	// failure is "", failurePanic or failureTimeout; message explains a panic.
	failure, message string
	steps, native    int
	// selfCheck names the check the translation did not pass, "" when it
	// passed.
	selfCheck string
	// agreement and difference are translate.Outcome's: whether the text read
	// back is the same query as the source. For an answer of the proven
	// subset they are translate.Agree's, and set only when the run asks for
	// them.
	agreement, difference string
	// alone is answer.alone.
	alone string
}

const (
	failurePanic   = "panic"
	failureTimeout = "timeout"
)

func main() {
	var o options
	flag.StringVar(&o.corpora, "corpora", defaultCorpora, "directory of "+corpusPattern+` files with {"lang","query","src"} lines`)
	flag.Var(&o.corpus, "corpus", `LANG=FILE: a file of queries of one language instead of the directory, a JSON array or one object per line with the text under "query" or "rule", gzip when it ends in `+compressed+`; may be repeated`)
	flag.StringVar(&o.source, "source", "", "only this source language")
	flag.StringVar(&o.target, "target", "", "only this target language")
	flag.IntVar(&o.sample, "sample", 0, "take every k-th query so that about N remain per language (0: all)")
	flag.BoolVar(&o.oneTarget, "one-target", false, "convert each query into one other language, taken in turn, instead of into all")
	flag.StringVar(&o.engine, "engine", engineConvert, engineConvert+": what Convert answers; "+engineTotal+": the total translation alone, without the check of the source; "+engineBoth+": the proven subset answers first, as before")
	flag.BoolVar(&o.readProven, "read-proven", false, "also read back what the proven subset answers: is its text, as the total translation reads it, the same query as the source")
	flag.StringVar(&o.out, "out", "", "also write the numbers as JSON to this file")
	flag.StringVar(&o.differences, "differences", "", "also write every kind of read-back difference, with its shortest query, to this file")
	flag.StringVar(&o.results, "results", "", "also write one line for every conversion (pair, query, grade, parts kept as text, output) to this file, sorted: two runs compare line by line")
	flag.IntVar(&o.workers, "workers", runtime.NumCPU(), "parallel conversions")
	flag.Parse()
	os.Exit(run(o, os.Stdout, os.Stderr))
}

func run(o options, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "coverage:", err)
		return exitNoStart
	}
	for _, lang := range []string{o.source, o.target} {
		if lang != "" && !slices.Contains(languages, lang) {
			return fail(fmt.Errorf("unknown language %q (one of %v)", lang, languages))
		}
	}
	if o.workers < 1 || o.sample < 0 || flag.NArg() > 0 {
		return fail(errors.New("-workers must be at least 1, -sample at least 0, and there are no arguments"))
	}
	engines := converter.Total
	switch o.engine {
	case engineConvert:
	case engineBoth:
		engines = converter.ProvenFirst
	case engineTotal:
		engines = converter.TotalOnly
	default:
		return fail(fmt.Errorf("unknown engine %q (%s, %s or %s)", o.engine, engineConvert, engineTotal, engineBoth))
	}
	if o.readProven && engines != converter.ProvenFirst {
		return fail(fmt.Errorf("-read-proven reads the answers of the proven subset: it needs -engine %s", engineBoth))
	}
	queries, skipped, err := load(o)
	if err != nil {
		return fail(err)
	}
	var jobs []job
	turn := map[string]int{}
	for _, q := range queries {
		var targets []string
		for _, target := range languages {
			if target != q.Lang && (o.target == "" || o.target == target) {
				targets = append(targets, target)
			}
		}
		if o.oneTarget && len(targets) > 0 {
			targets = targets[turn[q.Lang]%len(targets):][:1]
			turn[q.Lang]++
		}
		for _, target := range targets {
			jobs = append(jobs, job{query: q, target: target})
		}
	}
	if len(jobs) == 0 {
		return fail(errors.New("no conversions to run"))
	}

	start := time.Now()
	sum := newSummary(o.differences != "", o.readProven)
	said := start
	var lines []string
	each := sum.add
	if o.results != "" {
		each = func(j job, got result) {
			sum.add(j, got)
			lines = append(lines, resultLine(j, got))
		}
	}
	convertAll(jobs, o.workers, engines, o.readProven, each, func(done int) {
		if now := time.Now(); now.Sub(said) >= progressEvery {
			said = now
			fmt.Fprintf(stderr, "coverage: %d of %d conversions, %.0f a second\n", done, len(jobs), float64(done)/now.Sub(start).Seconds())
		}
	})
	report := sum.report()
	report.Run = runInfo{
		Corpora: o.corpora, Corpus: o.corpus, Source: o.source, Target: o.target, Sample: o.sample, Workers: o.workers,
		OneTarget: o.oneTarget, Queries: map[string]int{}, SkippedLines: skipped, Seconds: time.Since(start).Seconds(),
	}
	if len(o.corpus) > 0 {
		report.Run.Corpora = ""
	}
	report.Run.Engine = o.engine
	for _, q := range queries {
		report.Run.Queries[q.Lang]++
	}
	report.print(stdout)

	if o.out != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(o.out, append(data, '\n'), 0o644)
		}
		if err != nil {
			return fail(err)
		}
	}
	if o.differences != "" {
		if err := os.WriteFile(o.differences, []byte(sum.kindsText(report.Pairs)), 0o644); err != nil {
			return fail(err)
		}
	}
	if o.results != "" {
		sort.Strings(lines)
		if err := os.WriteFile(o.results, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			return fail(err)
		}
	}
	if report.broken() {
		return exitBroken
	}
	return 0
}

// resultLine is one conversion as a line of the results file: the pair, the
// query and the output by their hashes, the grade, and the parts kept as
// text by reason and kind. Two runs over the same corpus differ in exactly
// the lines of the conversions that changed.
func resultLine(j job, got result) string {
	hash := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:6])
	}
	var parts []string
	for _, part := range got.response.Carried {
		parts = append(parts, part.Reason+":"+part.What)
	}
	sort.Strings(parts)
	grade := got.response.Fidelity
	if grade == "" {
		grade = none
	}
	if got.failure != "" {
		grade = got.failure
	}
	return strings.Join([]string{
		j.query.Lang + arrow + j.target, hash(j.query.Query), grade, got.agreement,
		strings.Join(parts, ","), hash(got.response.Output),
	}, "\t")
}

// load reads the corpora in file and line order. skipped counts the entries
// that hold no query of a supported language.
func load(o options) (queries []query, skipped int, err error) {
	byLang := map[string][]query{}
	add := func(q query) {
		if q.Query == "" || !slices.Contains(languages, q.Lang) {
			skipped++
			return
		}
		byLang[q.Lang] = append(byLang[q.Lang], q)
	}
	if len(o.corpus) > 0 {
		for _, entry := range o.corpus {
			lang, name, ok := strings.Cut(entry, "=")
			if !ok || name == "" || !slices.Contains(languages, lang) {
				return nil, 0, fmt.Errorf("-corpus %q: want LANG=FILE with one of %v", entry, languages)
			}
			if err := read(name, lang, add); err != nil {
				return nil, 0, err
			}
		}
	} else {
		names, err := filepath.Glob(filepath.Join(o.corpora, corpusPattern))
		if err != nil {
			return nil, 0, err
		}
		if len(names) == 0 {
			return nil, 0, fmt.Errorf("no %s files in %s", corpusPattern, o.corpora)
		}
		sort.Strings(names)
		for _, name := range names {
			if err := read(name, "", add); err != nil {
				return nil, 0, err
			}
		}
	}
	for _, lang := range languages {
		if o.source != "" && o.source != lang {
			continue
		}
		all, step := byLang[lang], 1
		if o.sample > 0 {
			step = max(1, (len(all)+o.sample/2)/o.sample)
		}
		for i := 0; i < len(all); i += step {
			queries = append(queries, all[i])
		}
	}
	return queries, skipped, nil
}

// read gives add the entries of one corpus file: a JSON array of objects or
// one object after another, compressed when the name ends in ".gz". The text
// of a query is under "query", that of a Sigma rule may be under "rule". lang
// is the language of every entry of the file; when it is empty each entry
// names its own under "lang".
func read(name, lang string, add func(query)) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	var in io.Reader = file
	if strings.HasSuffix(name, compressed) {
		unpacked, err := gzip.NewReader(file)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		defer unpacked.Close()
		in = unpacked
	}
	text := bufio.NewReaderSize(in, 1<<20)
	array := false
	for {
		next, err := text.Peek(1)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if !strings.ContainsRune(" \t\r\n", rune(next[0])) {
			array = next[0] == '['
			break
		}
		text.Discard(1)
	}
	entries := json.NewDecoder(text)
	if array {
		if _, err := entries.Token(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for !array || entries.More() {
		var entry struct {
			Lang  string `json:"lang"`
			Query string `json:"query"`
			Rule  string `json:"rule"`
		}
		err := entries.Decode(&entry)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: at byte %d: %w", name, entries.InputOffset(), err)
		}
		q := query{Lang: entry.Lang, Query: entry.Query}
		if q.Query == "" {
			q.Query = entry.Rule
		}
		if lang != "" {
			q.Lang = lang
		}
		add(q)
	}
	return nil
}

// convertAll runs the jobs on a pool and hands every result to each in the
// order of the jobs, so that the report does not depend on scheduling. After
// each batch it tells progress how many are done.
func convertAll(jobs []job, workers int, engines converter.Engines, readProven bool, each func(job, result), progress func(done int)) {
	results := make([]result, batch)
	for start := 0; start < len(jobs); start += batch {
		part := jobs[start:min(start+batch, len(jobs))]
		next := make(chan int)
		var group sync.WaitGroup
		for range workers {
			group.Add(1)
			go func() {
				defer group.Done()
				for i := range next {
					results[i] = convert(int64(start+i), part[i], engines, readProven)
				}
			}()
		}
		for i := range part {
			next <- i
		}
		close(next)
		group.Wait()
		for i, j := range part {
			each(j, results[i])
			results[i] = result{}
		}
		progress(start + len(part))
	}
}

// answer is what the engine returns for one conversion. agreement and
// difference are the read-back of an answer of the proven subset.
type answer struct {
	response              converter.Response
	made                  *translate.Outcome
	agreement, difference string
	// alone is the grade the total translation gives the same conversion
	// when it answers alone; set with the read-back of the proven subset.
	alone string
}

func convert(id int64, j job, engines converter.Engines, readProven bool) (r result) {
	var got answer
	got, r.failure, r.message = guarded(func() answer {
		response, made := converter.ConvertWith(converter.Request{ID: id, Source: j.query.Lang, Target: j.target, Query: j.query.Query}, engines)
		a := answer{response: response, made: made}
		if readProven && response.Tier == tierProven && response.Output != "" {
			// What the proven subset declares it says with the codes of its
			// diagnostics; the ones the plan knows loosen the comparison.
			var declared []string
			for _, d := range response.Diagnostics {
				declared = append(declared, d.Code)
			}
			a.agreement, a.difference = translate.Agree(j.query.Lang, j.query.Query, j.target, response.Output, declared...)
			alone, _ := converter.ConvertWith(converter.Request{ID: id, Source: j.query.Lang, Target: j.target, Query: j.query.Query}, converter.TotalOnly)
			a.alone = alone.Fidelity
		}
		return a
	})
	r.response = got.response
	r.agreement, r.difference, r.alone = got.agreement, got.difference, got.alone
	if r.failure != "" || r.response.Tier != tierTotal || got.made == nil {
		return r
	}
	out := got.made
	r.steps, r.native = out.Steps, out.Native
	r.agreement, r.difference = out.Agreement, out.Difference
	r.selfCheck = out.SelfCheck
	// A step is only native when the answer shows a translation that passed
	// its checks.
	switch r.response.Status {
	case "success", "warning", "partial":
		if hasCode(r.response, codeSelfCheck) {
			r.native = 0
		}
	default:
		r.native = 0
	}
	return r
}

// guarded runs call in its own goroutine and stops waiting at the deadline.
// The abandoned goroutine keeps running until the process ends.
func guarded[T any](call func() T) (value T, failure, message string) {
	type reply struct {
		value            T
		failure, message string
	}
	done := make(chan reply, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- reply{failure: failurePanic, message: fmt.Sprint(p)}
			}
		}()
		done <- reply{value: call()}
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case got := <-done:
		return got.value, got.failure, got.message
	case <-timer.C:
		return value, failureTimeout, "no answer after " + deadline.String()
	}
}

func hasCode(response converter.Response, code string) bool {
	return slices.ContainsFunc(response.Diagnostics, func(d converter.Diagnostic) bool { return d.Code == code })
}
