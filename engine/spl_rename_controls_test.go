package converter

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSPLRenameProofKeepsCurrentContextAndSharedBudgets(t *testing.T) {
	q := spl.AnalyzeQuery(`search index=alpha | fields - x | rename x AS z | table id`)
	raw, _ := json.Marshal(q)
	base := withSPLRenameProof(withSPLSearchCoverage(context.Background()))
	canceled, cancel := context.WithCancel(base)
	cancel()
	expired, done := context.WithDeadline(base, time.Now().Add(-time.Second))
	defer done()
	for _, ctx := range []context.Context{canceled, expired} {
		_, _, err := ownedSPLRenameStage(ctx, q, 2)
		if !errors.Is(err, ctx.Err()) {
			t.Fatalf("current derived context lost: %v / %v", err, ctx.Err())
		}
		p := sourceFromSPLContext(ctx, q)
		if p.complete || !p.resource {
			t.Fatal("canceled whole source became complete")
		}
	}
	for _, kind := range []string{"nodes", "text"} {
		t.Run(kind, func(t *testing.T) {
			ctx := withSPLRenameProof(withSPLSearchCoverage(context.Background()))
			budget := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
			if kind == "nodes" {
				budget.nodes = 1
			} else {
				budget.bytes = 1
			}
			_, _, err := ownedSPLRenameStage(ctx, q, 2)
			var resource *conversionResourceError
			if !errors.As(err, &resource) {
				t.Fatalf("shared budget not enforced: %v", err)
			}
		})
	}
	after, _ := json.Marshal(q)
	if !reflect.DeepEqual(raw, after) {
		t.Fatal("proof mutated original native model")
	}
}

func TestSPLRenamePendingObligationsNeverReachEmission(t *testing.T) {
	original := parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{{kind: "rename", renamePolicy: renameSPLExact, renameUnbound: []bool{true}, assignments: []fieldAssignment{{field: "z", value: &scalarExpr{kind: "field", text: "x"}}}}, {kind: "project", fields: []string{"id"}}}}
	before := original
	before.stages = append([]queryStage(nil), original.stages...)
	before.stages[0].assignments = append([]fieldAssignment(nil), original.stages[0].assignments...)
	valueCopy := *original.stages[0].assignments[0].value
	before.stages[0].assignments[0].value = &valueCopy
	if err := validateQuery(original, "kql"); err == nil {
		t.Fatal("unresolved absence policy reached renderer")
	}
	got := lowerSPLMissingCopies(original)
	if got.unsupported == "" {
		t.Fatal("open unmentioned x was inferred absent")
	}
	if !reflect.DeepEqual(before, original) {
		t.Fatal("lowering mutated caller plan")
	}
	for _, damage := range []func(*parsedSource){
		func(p *parsedSource) { p.stages[0].renameUnbound = nil },
		func(p *parsedSource) { p.stages[0].renamePolicy = "unknown" },
		func(p *parsedSource) {
			p.stages[0].assignments[0].value = &scalarExpr{kind: "field", text: "x", args: []*scalarExpr{{kind: "number", text: "1"}}}
		},
	} {
		p := original
		p.stages = append([]queryStage(nil), original.stages...)
		p.stages[0].assignments = append([]fieldAssignment(nil), p.stages[0].assignments...)
		damage(&p)
		if lowerSPLMissingCopies(p).unsupported == "" {
			t.Fatal("malformed pending rename accepted")
		}
	}
}

func TestSPLRenameAbsencePlanCyclesAndPreallocationAreBounded(t *testing.T) {
	cycle := parsedSource{complete: true, selector: selector{kind: "spl"}, stages: make([]queryStage, 1)}
	cycle.stages[0] = queryStage{kind: "union", branches: []parsedSource{cycle}}
	for _, run := range []func(){
		func() { lowerSPLMissingCopies(cycle) },
		func() {
			w := splMissingCopyWork{remaining: 2, active: map[*queryStage]bool{}}
			w.plan(parsedSource{complete: true, stages: make([]queryStage, 10)}, 0)
		},
	} {
		func() {
			defer func() {
				if _, ok := recover().(*conversionResourceError); !ok {
					t.Fatal("missing typed bounded proof refusal")
				}
			}()
			run()
		}()
	}
}

func TestSPLRenameSourcePoliciesAndNativeBoundariesRemainSeparate(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`search index=alpha | fields - x | rename x AS index | table id`, `Source | project-away x | project-away index | project id`},
		{`search index=alpha | fields - x | rename x AS index | eval seen=index | table id`, `Source | project-away x | project-away index | project-away seen | project id`},
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
		if r.Output != tc.want || r.Status != "warning" {
			t.Fatalf("deleted metadata was revived: %+v", r)
		}
		if complete, d := CheckCompleteness("spl", tc.source); !complete {
			t.Fatalf("valid SPL became incomplete: %+v", d)
		}
		same := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
		if same.Output != tc.source || same.Status != "success" {
			t.Fatal("native bytes changed")
		}
		sigma := convertProven(Request{Source: "spl", Target: "sigma", Query: tc.source})
		if sigma.Output != "" {
			t.Fatal("native deletion stage dropped from Sigma")
		}
	}
	kql := convertProven(Request{Source: "kql", Target: "spl", Query: `Events | project-away x | project-rename z=x`})
	if kql.Output != "" {
		t.Fatal("SPL absent rename policy applied to invalid KQL")
	}
	for _, source := range []string{`search index=alpha | fields - x | rename x AS | table id`, `search index=alpha | fields - x | rename x AS z | opaque z | table id`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatal("source error/opaque stage was bypassed")
		}
	}
}

func TestSPLRenameCommonSuffixAbsenceDoesNotGuessRestoredOrOpenInputs(t *testing.T) {
	for _, source := range []string{
		`search index=alpha | fields - a_string | union [search index=beta | fields - a_string | eval a_string=7] | rename a_string AS z | table id`,
		`search index=alpha | fields - a_string | union [search index=beta] | rename a_string AS z | table id`,
		`search index=alpha | fields - a_string | union [search index=beta | fields - A_string] | rename a_string AS z | table id`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("restored/open/case-distinct field was declared absent: %+v", r)
		}
	}
}
