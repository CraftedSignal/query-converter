// Package langtest holds the checks every language package runs, so that the
// six languages are tested the same way.
//
//   - Reads: a file of query → expected plan, written before the reader.
//   - Corpus: the reader on the real queries of its language. Accounting must
//     hold on every one; the log lists what is not read yet.
//   - FixedPoint: the writer on the reader's output for the real queries.
//     Writing a reading must give text that reads back to the same plan and
//     writes to the same text.
package langtest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Case is one entry of a case file.
type Case struct {
	Name  string
	Input string
	Want  string
	Line  int
}

const (
	caseMark = "@@ case:"
	wantMark = "@@ plan"
)

// Cases reads a case file. Its format:
//
//	@@ case: <name>
//	<query, any number of lines>
//	@@ plan
//	<expected text, any number of lines>
//
// Line breaks at the end of both parts are dropped. Lines before the first
// case are a comment on the file.
func Cases(t testing.TB, path string) []Case {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("case file: %v", err)
	}
	var out []Case
	var current *Case
	var part *string
	flush := func() {
		if current != nil {
			current.Input = strings.TrimRight(current.Input, "\n")
			current.Want = strings.TrimRight(current.Want, "\n")
			out = append(out, *current)
		}
	}
	for i, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, caseMark):
			flush()
			current = &Case{Name: strings.TrimSpace(strings.TrimPrefix(line, caseMark)), Line: i + 1}
			part = &current.Input
		case strings.TrimRight(line, " ") == wantMark && current != nil:
			part = &current.Want
		case part != nil:
			*part += line + "\n"
		}
	}
	flush()
	if len(out) == 0 {
		t.Fatalf("%s holds no cases", path)
	}
	return out
}

// Reads checks a reader against a case file: the dump of the reading equals
// the expected text, and the reading accounts for the whole query.
func Reads(t *testing.T, path string, read func(string) *plan.Query) {
	t.Helper()
	for _, c := range Cases(t, path) {
		t.Run(c.Name, func(t *testing.T) {
			q := read(c.Input)
			if q == nil || q.Root == nil {
				t.Fatalf("%s:%d: the reader returned no plan", path, c.Line)
			}
			if q.Text != c.Input {
				t.Errorf("%s:%d: Query.Text is not the input", path, c.Line)
			}
			if got := strings.TrimRight(plan.Dump(q), "\n"); got != c.Want {
				t.Errorf("%s:%d\n query:\n%s\n got:\n%s\n want:\n%s", path, c.Line, c.Input, got, c.Want)
			}
			if !q.Draft {
				if err := plan.Coverage(q); err != nil {
					t.Errorf("%s:%d: %v", path, c.Line, err)
				}
			}
		})
	}
}

// Queries returns the real queries of one language. The corpus is a local,
// untracked directory of JSON lines {"lang","query","src"}; the test is
// skipped where it is absent. QC_CORPORA overrides its place.
func Queries(t testing.TB, lang string) []string {
	t.Helper()
	dir := os.Getenv("QC_CORPORA")
	if dir == "" {
		at, _ := os.Getwd()
		for i := 0; i < 8 && dir == ""; i++ {
			try := filepath.Join(at, "docs", "superpowers", "evidence", "corpora")
			if info, err := os.Stat(try); err == nil && info.IsDir() {
				dir = try
			}
			at = filepath.Dir(at)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if dir == "" || len(files) == 0 {
		t.Skip("no corpus here (set QC_CORPORA to a directory of *.jsonl files)")
	}
	sort.Strings(files)
	var out []string
	for _, name := range files {
		file, err := os.Open(name)
		if err != nil {
			t.Fatalf("corpus: %v", err)
		}
		reader := bufio.NewReaderSize(file, 1<<20)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 1 {
				var entry struct{ Lang, Query string }
				if json.Unmarshal(line, &entry) == nil && entry.Lang == lang && entry.Query != "" {
					out = append(out, entry.Query)
				}
			}
			if err != nil {
				break
			}
		}
		file.Close()
	}
	return out
}

// visit calls stage for every stage and expr for every expression of a
// pipeline, at any depth.
func visit(p *plan.Pipeline, stage func(plan.Stage), expr func(plan.Expr)) {
	if p == nil {
		return
	}
	if p.Source != nil {
		for _, arg := range p.Source.Args {
			plan.Walk(arg, expr)
		}
		for _, sub := range p.Source.Sub {
			visit(sub, stage, expr)
		}
	}
	for _, st := range p.Stages {
		stage(st)
		for _, e := range plan.StageExprs(st) {
			plan.Walk(e, expr)
		}
		for _, sub := range plan.SubPipelines(st) {
			visit(sub, stage, expr)
		}
	}
}

// Gap is one kind of thing a reader did not turn into plan nodes.
type Gap struct {
	Key     string // "<reason> <what>" or "fn <lang>:<name>"
	Count   int
	Example string
}

// gaps lists what a reading leaves as text or as a native call.
func gaps(q *plan.Query) (kept []Gap, calls []Gap) {
	add := func(list *[]Gap, key, example string) {
		for i := range *list {
			if (*list)[i].Key == key {
				(*list)[i].Count++
				return
			}
		}
		*list = append(*list, Gap{Key: key, Count: 1, Example: example})
	}
	opaque := func(o *plan.Opaque) {
		if o != nil && o.Reason.Lossy() && !o.Carrier {
			add(&kept, string(o.Reason)+" "+o.What, o.Text)
		}
	}
	for _, block := range q.Blocks {
		opaque(block)
	}
	pipes := []*plan.Pipeline{q.Root}
	for _, let := range q.Lets {
		opaque(let.Opaque)
		pipes = append(pipes, let.Table)
	}
	for _, p := range pipes {
		if p != nil && p.Source != nil {
			opaque(p.Source.Origin)
		}
		visit(p, func(st plan.Stage) {
			if o, ok := st.(*plan.Opaque); ok {
				opaque(o)
			}
			if agg, ok := st.(*plan.Aggregate); ok {
				for _, a := range agg.Aggs {
					if a.Fn == "" {
						add(&calls, "agg "+q.Lang+":"+a.Native, plan.DumpStage(st))
					}
				}
			}
		}, func(e plan.Expr) {
			switch x := e.(type) {
			case *plan.OpaqueExpr:
				if x.Reason.Lossy() {
					add(&kept, string(x.Reason)+" "+x.What+" (expression)", x.Text)
				}
			case *plan.Call:
				if x.Fn == "" {
					add(&calls, "fn "+x.Lang+":"+x.Native, plan.DumpExpr(x))
				}
			}
		})
	}
	return kept, calls
}

func merge(into map[string]*Gap, list []Gap) {
	for _, g := range list {
		if have := into[g.Key]; have != nil {
			have.Count += g.Count
			continue
		}
		copy := g
		into[g.Key] = &copy
	}
}

func ranked(m map[string]*Gap, limit int) []Gap {
	out := make([]Gap, 0, len(m))
	for _, g := range m {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func short(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 110 {
		text = text[:110] + "…"
	}
	return text
}

func safeRead(read func(string) *plan.Query, text string) (q *plan.Query, failure string) {
	defer func() {
		if r := recover(); r != nil {
			q, failure = nil, fmt.Sprint(r)
		}
	}()
	return read(text), ""
}

// Corpus runs a reader over the real queries of its language. It fails on a
// panic, on a reading that does not account for its whole text and on a
// reading that takes longer than a second. It logs how much is read into plan
// nodes and ranks what is not.
func Corpus(t *testing.T, lang string, read func(string) *plan.Query) {
	t.Helper()
	queries := Queries(t, lang)
	var drafts, full, steps, native, bad int
	var slowest time.Duration
	kept, calls := map[string]*Gap{}, map[string]*Gap{}
	for _, text := range queries {
		start := time.Now()
		q, failure := safeRead(read, text)
		took := time.Since(start)
		if took > slowest {
			slowest = took
		}
		switch {
		case failure != "":
			bad++
			if bad <= 5 {
				t.Errorf("panic: %s\n query: %s", failure, short(text))
			}
			continue
		case q == nil || q.Root == nil || q.Root.Source == nil:
			bad++
			if bad <= 5 {
				t.Errorf("no plan, no root or no source for: %s", short(text))
			}
			continue
		case took > time.Second:
			bad++
			t.Errorf("reading took %s: %s", took, short(text))
		}
		if q.Draft {
			drafts++
			continue
		}
		if err := plan.Coverage(q); err != nil {
			bad++
			if bad <= 5 {
				t.Errorf("%v\n query: %s", err, short(text))
			}
			continue
		}
		groups := plan.Groups(q.Root.Stages)
		steps += len(groups)
		for _, group := range groups {
			if o, ok := group[0].(*plan.Opaque); !ok || !o.Reason.Lossy() {
				native++
			}
		}
		k, c := gaps(q)
		if len(k) == 0 {
			full++
		}
		merge(kept, k)
		merge(calls, c)
	}
	share := func(part, whole int) string {
		if whole == 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.1f%%", 100*float64(part)/float64(whole))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "corpus %s: %d queries, %d failures, %d read as drafts, slowest read %s\n", lang, len(queries), bad, drafts, slowest.Round(time.Millisecond))
	fmt.Fprintf(&b, "  read completely: %d (%s)\n", full, share(full, len(queries)))
	fmt.Fprintf(&b, "  steps read into plan nodes: %d of %d (%s)\n", native, steps, share(native, steps))
	fmt.Fprintf(&b, "  kept as text, by construct (top 40):\n")
	for _, g := range ranked(kept, 40) {
		fmt.Fprintf(&b, "  %6d  %-34s %s\n", g.Count, g.Key, short(g.Example))
	}
	fmt.Fprintf(&b, "  calls without a canonical name (top 60):\n")
	for _, g := range ranked(calls, 60) {
		fmt.Fprintf(&b, "  %6d  %-34s %s\n", g.Count, g.Key, short(g.Example))
	}
	t.Log("\n" + b.String())
	if bad > 5 {
		t.Errorf("%d failures in total", bad)
	}
}

// testsInOrder dumps q with every row of filters in its root pipeline as one
// filter, whose tests stand in one fixed order.
func testsInOrder(q *plan.Query) string {
	if q.Root == nil {
		return plan.Dump(q)
	}
	var stages []plan.Stage
	var row []plan.Expr
	flush := func() {
		if len(row) == 0 {
			return
		}
		cond := plan.AndOf(row...)
		if and, ok := cond.(*plan.And); ok {
			items := append([]plan.Expr(nil), and.Items...)
			sort.Slice(items, func(i, j int) bool { return plan.DumpExpr(items[i]) < plan.DumpExpr(items[j]) })
			cond = &plan.And{Items: items}
		}
		stages, row = append(stages, &plan.Filter{Cond: cond}), nil
	}
	for _, st := range q.Root.Stages {
		if f, ok := st.(*plan.Filter); ok {
			row = append(row, f.Cond)
			continue
		}
		flush()
		stages = append(stages, st)
	}
	flush()
	root := *q.Root
	root.Stages = stages
	c := *q
	c.Root = &root
	return plan.Dump(&c)
}

// FixedPoint runs a writer over the reader's plans of the real queries of its
// own language. For a query the reader reads completely, the written text
// must be complete (nothing lossy carried), must read back to the same plan,
// and must write to the same text again.
//
// The writer is given what the driver gives it: no writer is handed the end
// of an order (plan.OrderKept). So the plan it has to give back is that one,
// and the ends are compared apart, as the driver compares them: the written
// text may end or keep an order only where no step reads it (plan.Canon). A
// lookup written as a join ends an order in Kusto; a limit behind it would
// take other rows.
//
// The same plan allows one difference: a writer may write the tests of one
// filter as several commands in a row, in an order of its own (SPL writes
// the tests that ignore letter case with search and the others with where).
// Tests in a row are one condition, whatever their order (testsInOrder).
func FixedPoint(t *testing.T, lang string, read func(string) *plan.Query, write func(*plan.Query) plan.Result) {
	t.Helper()
	var checked, carried, changed, reordered, unstable int
	report := func(count int, format string, args ...any) {
		if count <= 8 {
			t.Errorf(format, args...)
		}
	}
	for _, text := range Queries(t, lang) {
		q := read(text)
		if q.Draft {
			continue
		}
		if kept, _ := gaps(q); len(kept) > 0 {
			continue
		}
		checked++
		first := write(plan.OrderKept(q))
		if first.Lossy() || first.Text == "" {
			carried++
			what := ""
			for _, c := range first.Carried {
				if c.Reason.Lossy() {
					what = string(c.Reason) + " " + c.What + ": " + short(c.Text)
					break
				}
			}
			report(carried, "own language not written completely (%s)\n query: %s", what, short(text))
			continue
		}
		back := read(first.Text)
		given, again := plan.OrderKept(q), plan.OrderKept(back)
		if got, want := plan.Dump(again), plan.Dump(given); got != want && testsInOrder(again) != testsInOrder(given) {
			changed++
			report(changed, "written text reads back to another plan\n query: %s\n written: %s\n plan of the query:\n%s plan of the written text:\n%s", short(text), short(first.Text), want, got)
			continue
		}
		if got, want := plan.Canon(back, plan.Loose{}), plan.Canon(q, plan.Loose{}); got != want {
			reordered++
			report(reordered, "written text keeps or ends an order that a step reads where the query does not\n query: %s\n written: %s\n form of the query:\n%s form of the written text:\n%s", short(text), short(first.Text), want, got)
			continue
		}
		if second := write(again); second.Text != first.Text {
			unstable++
			report(unstable, "writing is not stable\n first:  %s\n second: %s", short(first.Text), short(second.Text))
		}
	}
	t.Logf("fixed point %s: %d queries checked, %d not written completely, %d read back differently, %d with another order, %d unstable", lang, checked, carried, changed, reordered, unstable)
}
