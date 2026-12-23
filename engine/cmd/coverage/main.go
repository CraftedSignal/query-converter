// Command coverage is the scoreboard of the query converter: it converts every
// query of the local corpora into every other language and measures how much
// is translated natively and what is carried as text instead.
//
//	GOWORK=off go run ./cmd/coverage [-corpora DIR] [-source LANG] [-target LANG] [-sample N] [-out FILE] [-workers N]
//
// It exits with 1 when a conversion panicked, timed out, failed in the engine
// or did not pass its self-check, and with 2 when it could not measure.
package main

import (
	"bufio"
	"bytes"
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
	"sync"
	"time"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

const (
	defaultCorpora = "../docs/superpowers/evidence/corpora"
	corpusPattern  = "*.jsonl"
	// deadline is how long one call into the engine may take.
	deadline = 20 * time.Second

	exitBroken  = 1
	exitNoStart = 2

	codeSelfCheck     = "self-check"
	checkTargetParser = "target-parser"
	codeEngineFailure = "engine-failure"
)

var languages = []string{plan.KQL, plan.SPL, plan.Sigma, plan.EQL, plan.LEQL, plan.FQL}

type options struct {
	corpora, source, target, out string
	sample, workers              int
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
	// back is the same query as the source.
	agreement, difference string
}

const (
	failurePanic   = "panic"
	failureTimeout = "timeout"
)

func main() {
	var o options
	flag.StringVar(&o.corpora, "corpora", defaultCorpora, "directory of "+corpusPattern+` files with {"lang","query","src"} lines`)
	flag.StringVar(&o.source, "source", "", "only this source language")
	flag.StringVar(&o.target, "target", "", "only this target language")
	flag.IntVar(&o.sample, "sample", 0, "take every k-th query so that about N remain per language (0: all)")
	flag.StringVar(&o.out, "out", "", "also write the numbers as JSON to this file")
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
	queries, skipped, err := load(o.corpora, o.source, o.sample)
	if err != nil {
		return fail(err)
	}
	var jobs []job
	for _, q := range queries {
		for _, target := range languages {
			if target != q.Lang && (o.target == "" || o.target == target) {
				jobs = append(jobs, job{query: q, target: target})
			}
		}
	}
	if len(jobs) == 0 {
		return fail(errors.New("no conversions to run"))
	}

	start := time.Now()
	results := convertAll(jobs, o.workers)
	report := summarize(jobs, results)
	report.Run = runInfo{
		Corpora: o.corpora, Source: o.source, Target: o.target, Sample: o.sample, Workers: o.workers,
		Queries: map[string]int{}, SkippedLines: skipped, Seconds: time.Since(start).Seconds(),
	}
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
	if report.broken() {
		return exitBroken
	}
	return 0
}

// load reads the corpora in file and line order. skipped counts the lines that
// hold no query of a supported language.
func load(dir, source string, sample int) (queries []query, skipped int, err error) {
	files, err := filepath.Glob(filepath.Join(dir, corpusPattern))
	if err != nil {
		return nil, 0, err
	}
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("no %s files in %s", corpusPattern, dir)
	}
	sort.Strings(files)
	byLang := map[string][]query{}
	for _, name := range files {
		file, err := os.Open(name)
		if err != nil {
			return nil, 0, err
		}
		reader := bufio.NewReader(file)
		for number := 1; ; number++ {
			line, readErr := reader.ReadBytes('\n')
			if readErr != nil && readErr != io.EOF {
				file.Close()
				return nil, 0, readErr
			}
			if len(bytes.TrimSpace(line)) > 0 {
				var q query
				if err := json.Unmarshal(line, &q); err != nil {
					file.Close()
					return nil, 0, fmt.Errorf("%s:%d: %w", name, number, err)
				}
				if q.Query == "" || !slices.Contains(languages, q.Lang) {
					skipped++
				} else {
					byLang[q.Lang] = append(byLang[q.Lang], q)
				}
			}
			if readErr == io.EOF {
				break
			}
		}
		file.Close()
	}
	for _, lang := range languages {
		if source != "" && source != lang {
			continue
		}
		all, step := byLang[lang], 1
		if sample > 0 {
			step = max(1, (len(all)+sample/2)/sample)
		}
		for i := 0; i < len(all); i += step {
			queries = append(queries, all[i])
		}
	}
	return queries, skipped, nil
}

// convertAll runs the jobs on a pool; results[i] belongs to jobs[i], so that
// the report does not depend on scheduling.
func convertAll(jobs []job, workers int) []result {
	results := make([]result, len(jobs))
	next := make(chan int)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range next {
				results[i] = convert(int64(i), jobs[i])
			}
		}()
	}
	for i := range jobs {
		next <- i
	}
	close(next)
	group.Wait()
	return results
}

func convert(id int64, j job) (r result) {
	r.response, r.failure, r.message = guarded(func() converter.Response {
		return converter.Convert(converter.Request{ID: id, Source: j.query.Lang, Target: j.target, Query: j.query.Query})
	})
	if r.failure != "" || r.response.Tier != 2 {
		return r
	}
	out, failure, message := guarded(func() translate.Outcome {
		return translate.Translate(j.query.Lang, j.target, j.query.Query, nil)
	})
	if failure != "" {
		return result{failure: failure, message: "translate.Translate: " + message}
	}
	r.steps, r.native = out.Steps, out.Native
	r.agreement, r.difference = out.Agreement, out.Difference
	// Translate ran here without the target parser, so a self-check that only
	// Convert reports is the parser's.
	if r.selfCheck = out.SelfCheck; r.selfCheck == "" && hasCode(r.response, codeSelfCheck) {
		r.selfCheck = checkTargetParser
	}
	// Translate runs here without the target parser. A step is only native
	// when Convert, which runs it, showed a translation.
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
