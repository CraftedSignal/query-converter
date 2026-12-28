package converter

import (
	kql "github.com/craftedsignal/kql-parser"
	spl "github.com/craftedsignal/spl-parser"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestSPLAbsentCopiesEraseDestinationsInAuthoredOrder(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`index=alpha | fields - a | eval b=a | table code`, `Source | project-away a | project-away b | project code`},
		{`index=alpha | fields - a | eval b=a,c=b`, `Source | project-away a | project-away b | project-away c`},
		{`index=alpha | fields - a | eval b=a,a=5,c=b,d=a`, `Source | project-away a | project-away b | extend a=5 | project-away c | extend d=a`},
		{`index=alpha | fields - a | eval b=5,b=a`, `Source | project-away a | extend b=5 | project-away b`},
		{`index=alpha | fields - a | eval a=a`, `Source | project-away a | project-away a`},
		{`index=alpha | table code | eval b=a`, `Source | project code | project-away b`},
		{`index=alpha | fields - a | eval a=5,b=a`, `Source | project-away a | extend a=5 | extend b=a`},
		{`index=alpha | union [search index=beta | fields - a | eval b=a]`, `Source_1 | union (Source_2 | project-away a | project-away b)`},
		{`index=alpha | fields - a | union [search index=beta | fields - a] | eval b=a`, `Source_1 | project-away a | union (Source_2 | project-away a) | project-away b`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("absent copy was not ordered deletion: %+v; want %q", r, tc.want)
			}
			if complete, d := CheckCompleteness("spl", tc.source); !complete {
				t.Fatalf("valid SPL became incomplete: %+v", d)
			}
			native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
			if native.Status != "success" || native.Output != tc.source {
				t.Fatalf("native source bytes changed: %+v", native)
			}
		})
	}
}

// Native parser bindings drive this evaluator independently from converter IR.
// A failed SPL lookup must erase a destination, including an old destination.
func TestSPLAbsentCopiesMatchMissingNullEmptyZeroRows(t *testing.T) {
	for _, source := range []string{`index=alpha | fields - a | eval b=a,c=b`, `index=alpha | fields - a | eval b=a,a=5,c=b,d=a`, `index=alpha | fields - a | eval b=5,b=a`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output == "" {
			t.Fatalf("missing target: %+v", r)
		}
		for _, value := range []any{nil, "", float64(0), "identity"} {
			input := planRow{"a": value, "b": "old b", "c": "old c", "outside": value, "_raw": "retained"}
			got := missingCopyNativeRow(t, "kql", r.Output, input)
			want := planRow{"outside": value, "_raw": "retained"}
			if strings.Contains(source, "a=5,c=b,d=a") {
				want["a"], want["d"] = float64(5), float64(5)
			}
			if strings.Contains(source, "b=5,b=a") {
				want["c"] = "old c"
			}
			sourceRow := missingCopyNativeRow(t, "spl", source, input)
			if !reflect.DeepEqual(sourceRow, want) || !reflect.DeepEqual(got, want) {
				t.Fatalf("%q input=%v SPL=%v KQL=%v want=%v target=%s", source, input, sourceRow, got, want, r.Output)
			}
		}
	}
}

func TestSPLAbsentCopiesDoNotGuessUnknownOrComputedValues(t *testing.T) {
	source := `index=alpha | fields - a | eval b=unknown`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Status != "warning" || r.Output != `Source | project-away a | extend b=unknown` {
		t.Fatalf("unknown schema became absent: %+v", r)
	}
	for _, source := range []string{`index=alpha | fields - a | eval b=a+1`, `index=alpha | fields - a | eval b=null()`, `index=alpha | fields - a | eval b=opaque(a)`, `index=alpha | fields - a | eval b=a | unsupported_command x`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("unmodeled source became output: %+v", r)
		}
		for _, d := range r.Diagnostics {
			if d.Code == "invalid-source" {
				t.Fatalf("SPL missing expression mislabeled invalid: %+v", r)
			}
		}
	}
	source = `Events | project-away a | extend b=a`
	r = convertProven(Request{Source: "kql", Target: "spl", Query: source})
	if r.Output != "" || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "invalid-source" {
		t.Fatalf("KQL missing read was folded: %+v", r)
	}
}

func missingCopyNativeRow(t *testing.T, language, text string, input planRow) planRow {
	t.Helper()
	row := clonePlanRow(input)
	type binding struct {
		field, expression string
		ordinal           int
	}
	type stage struct{ id, command, source string }
	stages := []stage{}
	bindings := map[string][]binding{}
	if language == "spl" {
		q := spl.AnalyzeQuery(text)
		if len(q.Errors) > 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
			t.Fatalf("native SPL: %+v", q)
		}
		for _, s := range q.Dataflow.Stages {
			stages = append(stages, stage{s.ID, s.Command, s.Source})
		}
		for _, b := range q.Dataflow.Bindings {
			bindings[b.StageID] = append(bindings[b.StageID], binding{b.Field, b.Expression, b.Ordinal})
		}
	} else {
		q := kql.AnalyzeQuery(text)
		if len(q.Errors) > 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
			t.Fatalf("native KQL: %+v", q)
		}
		for _, s := range q.Dataflow.Stages {
			stages = append(stages, stage{s.ID, s.Command, s.Source})
		}
		for _, b := range q.Dataflow.Bindings {
			bindings[b.StageID] = append(bindings[b.StageID], binding{b.Field, b.Expression, b.Ordinal})
		}
	}
	for _, s := range stages {
		switch s.command {
		case "search":
		case "fields", "project-away":
			names := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s.source), s.command))
			if s.command == "fields" {
				names = strings.TrimSpace(strings.TrimPrefix(names, "-"))
			}
			for _, name := range strings.Fields(strings.ReplaceAll(names, ",", " ")) {
				delete(row, name)
			}
		case "eval", "extend":
			ordered := bindings[s.id]
			slices.SortFunc(ordered, func(a, b binding) int { return a.ordinal - b.ordinal })
			snapshot := clonePlanRow(row)
			for _, b := range ordered {
				lookup := row
				if language == "kql" {
					lookup = snapshot
				}
				expression := strings.TrimSpace(b.expression)
				value, exists := lookup[expression]
				if number, err := strconv.ParseFloat(expression, 64); err == nil {
					value, exists = number, true
				}
				if language == "spl" && (!exists || value == nil) {
					delete(row, b.field)
				} else {
					if !exists {
						t.Fatalf("unknown KQL input %q", expression)
					}
					row[b.field] = value
				}
			}
		default:
			t.Fatalf("unmodeled row stage %q in %s", s.command, text)
		}
	}
	return row
}

func TestSPLAbsentCopyProofPreservesInputAndCompletenessGates(t *testing.T) {
	const source = `index=alpha | fields - a | union [search index=beta | fields - a | eval b=a] | eval b=a,c=b`
	p := parseWithTimeout("spl", source)
	snapshot := parseWithTimeout("spl", source)
	if !p.complete || p.unsupported != "" {
		t.Fatalf("fixture is not fully owned: %+v", p)
	}
	first := lowerSPLMissingCopies(p)
	second := lowerSPLMissingCopies(p)
	if !reflect.DeepEqual(p, snapshot) || !reflect.DeepEqual(first, second) {
		t.Fatal("lowering mutated caller-owned branch/stage values")
	}
	for _, alter := range []func(*parsedSource){func(p *parsedSource) { p.complete = false }, func(p *parsedSource) { p.unsupported = "unowned stage" }, func(p *parsedSource) { p.invalid = "invalid source" }, func(p *parsedSource) { p.selector.kind = "kql" }} {
		original := snapshot
		alter(&original)
		got := lowerSPLMissingCopies(original)
		if !reflect.DeepEqual(got, original) {
			t.Fatal("a partial, invalid or non-SPL source was normalized into support")
		}
	}
}

func TestSPLAbsentCopyProofUsesExistingSemanticWorkBudget(t *testing.T) {
	original := limits.SemanticProofNodes
	limits.SemanticProofNodes = 2
	defer func() { limits.SemanticProofNodes = original }()
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `index=alpha | fields - a | eval b=a`})
	if r.Output != "" || r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("proof budget must be nonreportable no-output: %+v", r)
	}
}

func TestSPLAbsentCopyProofStopsRecursiveInternalOwnership(t *testing.T) {
	p := parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: make([]queryStage, 1)}
	p.stages[0] = queryStage{kind: "union", branches: make([]parsedSource, 1)}
	p.stages[0].branches[0] = p
	defer func() {
		if _, ok := recover().(*conversionResourceError); !ok {
			t.Fatal("recursive ownership must stop within the existing proof resource contract")
		}
	}()
	_ = lowerSPLMissingCopies(p)
}
