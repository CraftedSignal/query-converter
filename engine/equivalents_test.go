package converter

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// The equivalents file holds the same query in every language that can say
// it (testdata/equivalents.txt explains the format). It is the independent
// expectation of the second tier: every member is valid in its language, the
// members that can be read all read to the same plan, and every member
// translates to the text of every other.

type equivalent struct {
	lang, text     string
	line           int
	source, target bool
	draft, many    bool
	from           map[string]bool
	notes, gives   []string
	lossy          []string
}

type equivalenceClass struct {
	name    string
	members []equivalent
}

func loadEquivalents(t *testing.T) []equivalenceClass {
	t.Helper()
	raw, err := os.ReadFile("testdata/equivalents.txt")
	if err != nil {
		t.Fatal(err)
	}
	list := func(value string) []string {
		items := strings.Split(value, ",")
		sort.Strings(items)
		return items
	}
	var classes []equivalenceClass
	var body []string
	var current *equivalent
	flush := func() {
		if current == nil {
			return
		}
		current.text = strings.TrimRight(strings.Join(body, "\n"), "\n")
		class := &classes[len(classes)-1]
		class.members = append(class.members, *current)
		current, body = nil, nil
	}
	for i, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "@@ ") {
			body = append(body, line)
			continue
		}
		flush()
		body = nil
		head := strings.Fields(line[3:])
		if head[0] == "class:" {
			classes = append(classes, equivalenceClass{name: strings.Join(head[1:], " ")})
			continue
		}
		if len(classes) == 0 {
			t.Fatalf("equivalents.txt:%d: member before the first class", i+1)
		}
		m := equivalent{lang: head[0], line: i + 1, source: true, target: true}
		for _, flag := range head[1:] {
			key, value, _ := strings.Cut(flag, "=")
			switch key {
			case "source":
				m.target = false
			case "target":
				m.source = false
			case "draft":
				m.draft, m.target = true, false
			case "many":
				m.many = true
			case "from":
				m.from = map[string]bool{}
				for _, lang := range list(value) {
					m.from[lang] = true
				}
			case "notes":
				m.notes = list(value)
			case "gives":
				m.gives = list(value)
			case "partial":
				m.lossy = list(value)
			default:
				t.Fatalf("equivalents.txt:%d: unknown flag %q", i+1, flag)
			}
		}
		current = &m
	}
	flush()
	return classes
}

// alike is the plan of a member in the form that members of one class share:
// without the language, and without the markers that only one language can
// set where they change nothing (an optional EQL field, the evaluation order
// of a single assignment, the missing-key rule of an aggregate whose keys all
// have a value).
func alike(lang, text string) string {
	q := translate.Read(lang, text)
	for i, stage := range q.Root.Stages {
		switch s := stage.(type) {
		case *plan.Extend:
			if len(s.Sets) == 1 {
				s.Sequential = false
			}
		case *plan.Aggregate:
			present := true
			for _, key := range s.Keys {
				present = present && key.Value == nil && plan.Present(q.Root.Stages, i, key.Name)
			}
			if present {
				s.KeepMissing = false
			}
		}
	}
	dump := plan.Dump(q)
	_, dump, _ = strings.Cut(dump, "\n")
	dump = strings.ReplaceAll(dump, "$?", "$")
	return strings.ReplaceAll(dump, "block comment "+lang+" ", "block comment ")
}

func TestEquivalentsAreValid(t *testing.T) {
	for _, class := range loadEquivalents(t) {
		for _, m := range class.members {
			if err := accepts(m.lang, m.text); !m.draft && !m.many && err != nil {
				t.Errorf("%s (%s, line %d): the pinned parser does not accept (%v)\n%s", class.name, m.lang, m.line, err, m.text)
			}
		}
	}
}

func TestEquivalentsReadAlike(t *testing.T) {
	for _, class := range loadEquivalents(t) {
		var first *equivalent
		var want string
		for i := range class.members {
			m := &class.members[i]
			if !m.source {
				continue
			}
			if m.draft {
				if !translate.Read(m.lang, m.text).Draft {
					t.Errorf("%s (%s, line %d): not read as a draft\n%s", class.name, m.lang, m.line, m.text)
				}
				continue
			}
			got := alike(m.lang, m.text)
			if first == nil {
				first, want = m, got
				continue
			}
			if got != want {
				t.Errorf("%s: %s (line %d) and %s (line %d) read differently\n--- %s\n%s\n--- %s\n%s",
					class.name, first.lang, first.line, m.lang, m.line, first.lang, want, m.lang, got)
			}
		}
	}
}

func TestEquivalentsTranslate(t *testing.T) {
	writers := map[string]bool{}
	for _, lang := range translate.Languages() {
		writers[lang] = true
	}
	if len(writers) == 0 {
		t.Skip("no language has a writer yet")
	}
	// QC_SOURCE and QC_TARGET narrow the run to one source or target language.
	onlySource, onlyTarget := os.Getenv("QC_SOURCE"), os.Getenv("QC_TARGET")
	pairs, skipped := 0, map[string]int{}
	for _, class := range loadEquivalents(t) {
		for _, a := range class.members {
			if !a.source || a.draft || (onlySource != "" && a.lang != onlySource) {
				continue
			}
			for _, b := range class.members {
				if !b.target || b.lang == a.lang || (b.from != nil && !b.from[a.lang]) || (onlyTarget != "" && b.lang != onlyTarget) {
					continue
				}
				if !writers[b.lang] {
					skipped[b.lang]++
					continue
				}
				pairs++
				out := translate.Translate(a.lang, b.lang, a.text, accepts)
				wantNotes := append(append([]string(nil), a.gives...), b.notes...)
				sort.Strings(wantNotes)
				wantGrade := translate.Exact
				switch {
				case len(b.lossy) > 0:
					wantGrade = translate.Partial
				case len(wantNotes) > 0:
					wantGrade = translate.Notes
				}
				var gotNotes, gotLossy []string
				seen := map[string]bool{}
				for _, note := range out.Notes {
					if !seen[note.Code] {
						seen[note.Code] = true
						gotNotes = append(gotNotes, note.Code)
					}
				}
				for _, carried := range out.Carried {
					if carried.Reason.Lossy() {
						gotLossy = append(gotLossy, string(carried.Reason)+":"+carried.What)
					}
				}
				sort.Strings(gotNotes)
				sort.Strings(gotLossy)
				problem := ""
				switch {
				case out.SelfCheck != "":
					problem = "self-check failed: " + out.SelfCheck
				case out.Text != b.text:
					problem = "text differs"
				case out.Fidelity != wantGrade:
					problem = "graded " + out.Fidelity + ", want " + wantGrade
				case strings.Join(gotNotes, ",") != strings.Join(dedupe(wantNotes), ","):
					problem = "notes " + strings.Join(gotNotes, ",") + ", want " + strings.Join(wantNotes, ",")
				case strings.Join(gotLossy, ",") != strings.Join(b.lossy, ","):
					problem = "lossy parts " + strings.Join(gotLossy, ",") + ", want " + strings.Join(b.lossy, ",")
				}
				if problem != "" {
					t.Errorf("%s: %s (line %d) -> %s (line %d): %s\n--- got\n%s\n--- want\n%s",
						class.name, a.lang, a.line, b.lang, b.line, problem, out.Text, b.text)
				}
			}
		}
	}
	t.Logf("%d translations checked; skipped for a missing writer: %v", pairs, skipped)
}

func dedupe(sorted []string) []string {
	var out []string
	for i, item := range sorted {
		if i == 0 || item != sorted[i-1] {
			out = append(out, item)
		}
	}
	return out
}
