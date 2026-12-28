package converter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	spl "github.com/craftedsignal/spl-parser"
)

func TestAssignmentSnapshotExactRowsAndProfiles(t *testing.T) {
	initial := planRow{"id": float64(17), "code": float64(9), "__snapshot_0": "untouched", "__query_converter_snapshot_0": planRow{"nested": "untouched"}}
	for _, tc := range []struct {
		name, query string
		values      planRow
	}{
		{"swap", `Events | extend a=5,b=-2 | extend a=b,b=a`, planRow{"a": float64(-2), "b": float64(5)}},
		{"absolute operand", `Events | extend a=5,b=-2 | extend a=abs(b),b=a`, planRow{"a": float64(2), "b": float64(5)}},
		{"reserved WHERE field", `Events | extend ["where"]=1,b=2 | extend ["where"]=b,b=["where"]`, planRow{"where": float64(2), "b": float64(1)}},
		{"reserved AND field", `Events | extend ["and"]=1,b=2 | extend ["and"]=b,b=["and"]`, planRow{"and": float64(2), "b": float64(1)}},
		{"case-distinct keyword fields", `Events | extend ["and"]="001",["AND"]="1" | extend ["and"]=["AND"],["AND"]=["and"]`, planRow{"and": "1", "AND": "001"}},
		{"three cycle", `Events | extend a=1,b=2,c=3 | extend a=b,b=c,c=a`, planRow{"a": float64(2), "b": float64(3), "c": float64(1)}},
		{"two cycles", `Events | extend a=1,b=2,c=3,d=4 | extend a=b,b=a,c=d,d=c`, planRow{"a": float64(2), "b": float64(1), "c": float64(4), "d": float64(3)}},
		{"001 strings", `Events | extend a="001",b="1" | extend a=b,b=a`, planRow{"a": "1", "b": "001"}},
		{"exact boundary", `Events | extend a=9007199254740991,b=-1 | extend a=a+b,b=a`, planRow{"a": float64(9007199254740990), "b": float64(9007199254740991)}},
		{"flat dotted holder", `Events | extend ["left.key"]="001",right="other" | extend ["left.key"]=right,right=["left.key"]`, planRow{"left.key": "other", "right": "001"}},
		{"literal metacharacters", `Events | extend a="A|β\\\"",b="{\"n\":1}" | extend a=b,b=a`, planRow{"a": `{"n":1}`, "b": "A|β\\\""}},
		{"string concatenation", `Events | extend a="001",b="x" | extend a=strcat(a,b),b=a`, planRow{"a": "001x", "b": "001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expected := clonePlanRow(initial)
			for k, v := range tc.values {
				expected[k] = v
			}
			r := convertProven(Request{Source: "kql", Target: "spl", Query: tc.query})
			if r.Status != "warning" {
				t.Fatalf("proved snapshot refused: %+v", r)
			}
			assertPlanRows(t, snapshotSyntaxRows(t, "kql", tc.query, []planRow{initial, initial}), []planRow{expected, expected})
			assertPlanRows(t, snapshotSyntaxRows(t, "spl", r.Output, []planRow{initial, initial}), []planRow{expected, expected})
			back := convertProven(Request{Source: "spl", Target: "kql", Query: r.Output})
			if back.Status != "warning" {
				t.Fatalf("whole region not recovered: %+v", back)
			}
			assertPlanRows(t, snapshotSyntaxRows(t, "kql", back.Output, []planRow{initial}), []planRow{expected})
		})
	}
	for _, query := range []string{
		`Events | extend a=b,b=a`,
		`Events | extend a=9007199254740992,b=0 | extend a=b,b=a`,
		`Events | extend a=9007199254740991,b=1 | extend a=(a+b)-b,b=a`,
		`Events | extend a=4503599627370496,b=2 | extend a=(a*b)-a,b=a`,
		`Events | extend a=true,b=false | extend a=b,b=a`,
		`Events | extend a=1.5,b=2 | extend a=b,b=a`,
		`Events | take 0 | extend a=b,b=a`,
	} {
		t.Run(query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
			if r.Status != "unsupported" || r.Output != "" {
				t.Fatalf("unproved tuple emitted: %+v", r)
			}
			same := convertProven(Request{Source: "kql", Target: "kql", Query: query})
			if same.Output != query || same.Status != "success" {
				t.Fatalf("valid native source changed: %+v", same)
			}
		})
	}
}

const snapshotOwnedFixture = `index=alpha | eval a=5,b=-2 | eval a=json_object("0",a+b,"1",a+1) | eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0") | table a b`

func TestAssignmentSnapshotOriginalNativeRegionOwnership(t *testing.T) {
	base := spl.AnalyzeQuery(snapshotOwnedFixture)
	if base.ExpressionIncomplete || len(base.Errors) > 0 || base.Dataflow == nil || !base.Dataflow.Complete {
		t.Fatalf("fixture native-incomplete: %+v", base)
	}
	before, _ := json.Marshal(base)
	regions, err := splAssignmentSnapshotRegions(context.Background(), base)
	if err != nil || len(regions) != 1 || regions[2].count != 3 {
		t.Fatalf("owned region not reconstructed: %+v %v", regions, err)
	}
	after, _ := json.Marshal(base)
	if string(before) != string(after) {
		t.Fatal("native model mutated")
	}
	for _, tc := range []struct {
		name   string
		change func(*spl.SemanticQuery)
	}{
		{"stage source payload", func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Source += `, ignored=1` }},
		{"binding expression payload", func(q *spl.SemanticQuery) {
			for i := range q.Dataflow.Bindings {
				if q.Dataflow.Bindings[i].StageID == q.Dataflow.Stages[2].ID {
					q.Dataflow.Bindings[i].Expression += `+1`
				}
			}
		}},
		{"pack input bypasses prefix", func(q *spl.SemanticQuery) {
			pack := &q.Dataflow.Stages[2]
			root := q.Dataflow.Scopes[0].ID
			pack.Inputs[0].ScopeID = root
			for i := range q.Dataflow.Bindings {
				if q.Dataflow.Bindings[i].StageID == pack.ID {
					q.Dataflow.Bindings[i].InputScopeID = root
				}
			}
			for i := range q.Dataflow.Scopes {
				if q.Dataflow.Scopes[i].ID == pack.OutputScopeID {
					q.Dataflow.Scopes[i].ParentID = root
				}
			}
		}},
		{"binding ordinal", func(q *spl.SemanticQuery) {
			for i := range q.Dataflow.Bindings {
				if q.Dataflow.Bindings[i].StageID == q.Dataflow.Stages[2].ID {
					q.Dataflow.Bindings[i].Ordinal = 1
				}
			}
		}},
		{"binding stage", func(q *spl.SemanticQuery) {
			for i := range q.Dataflow.Bindings {
				if q.Dataflow.Bindings[i].StageID == q.Dataflow.Stages[2].ID {
					q.Dataflow.Bindings[i].StageID = "another"
				}
			}
		}},
		{"copied binding", func(q *spl.SemanticQuery) { q.Dataflow.Bindings = append(q.Dataflow.Bindings, q.Dataflow.Bindings[2]) }},
		{"duplicate stage ID", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].ID = q.Dataflow.Stages[2].ID }},
		{"unowned input scope", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Inputs[0].ScopeID = "another" }},
		{"nonlocal input", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Inputs[0].QueryPath = "subsearches/0" }},
		{"scope edge", func(q *spl.SemanticQuery) {
			id := q.Dataflow.Stages[3].OutputScopeID
			for i := range q.Dataflow.Scopes {
				if q.Dataflow.Scopes[i].ID == id {
					q.Dataflow.Scopes[i].ParentID = "another"
				}
			}
		}},
		{"scope output binding", func(q *spl.SemanticQuery) {
			id := q.Dataflow.Stages[3].OutputScopeID
			for i := range q.Dataflow.Scopes {
				if q.Dataflow.Scopes[i].ID == id {
					q.Dataflow.Scopes[i].BindingIDs = nil
				}
			}
		}},
		{"ordinal stage gap", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].PipeStage += 2 }},
		{"hidden stage", func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Command = "where" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q spl.SemanticQuery
			if err := json.Unmarshal(before, &q); err != nil {
				t.Fatal(err)
			}
			tc.change(&q)
			if _, err := splAssignmentSnapshotRegions(context.Background(), &q); err == nil {
				t.Fatal("unowned region accepted")
			}
		})
	}
	for _, text := range []string{
		strings.Replace(snapshotOwnedFixture, `json_extract_exact(a,"1")`, `json_extract_exact(a,"missing")`, 1),
		strings.Replace(snapshotOwnedFixture, `json_extract_exact(a,"1")`, `json_extract_exact(b,"1")`, 1),
		strings.Replace(snapshotOwnedFixture, `json_extract_exact(a,"1")`, `json_extract_exact("a","1")`, 1),
		strings.Replace(snapshotOwnedFixture, `json_extract_exact(a,"1")`, `json_extract_exact(a+1,"1")`, 1),
		strings.Replace(snapshotOwnedFixture, `"1",a+1`, `"0",a+1`, 1),
		strings.Replace(snapshotOwnedFixture, `json_object("0",a+b,"1",a+1)`, `json_object("0",a+b,"1",a+1,"2",17)`, 1),
		strings.Replace(snapshotOwnedFixture, `| eval b=json_extract_exact(a,"1")`, `| table a b | eval b=json_extract_exact(a,"1")`, 1),
		strings.Replace(snapshotOwnedFixture, `| eval a=json_extract_exact(a,"0")`, "", 1),
		strings.Replace(snapshotOwnedFixture, `"1",a+1`, `dynamicKey,a+1`, 1),
		strings.Replace(snapshotOwnedFixture, `eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0")`, `eval a=json_extract_exact(a,"0") | eval b=json_extract_exact(a,"1")`, 1),
		strings.Replace(snapshotOwnedFixture, `eval b=json_extract_exact(a,"1")`, `eval b=json_extract_exact(a,"1"),extra=1`, 1),
	} {
		t.Run(text, func(t *testing.T) {
			native := spl.AnalyzeQuery(text)
			if native.ExpressionIncomplete || len(native.Errors) > 0 || native.Dataflow == nil || !native.Dataflow.Complete {
				t.Fatalf("authored malformed-envelope source is native complete: %+v", native)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: text})
			if r.Status != "unsupported" || r.Output != "" {
				t.Fatalf("partial/changed region emitted: %+v", r)
			}
			same := convertProven(Request{Source: "spl", Target: "spl", Query: text})
			if same.Status != "success" || same.Output != text {
				t.Fatalf("valid native JSON source changed: %+v", same)
			}
		})
	}
}
func TestAssignmentSnapshotResourcesAndImmutability(t *testing.T) {
	ctx := withSPLSearchCoverage(context.Background())
	budget := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
	child, cancel := context.WithCancel(ctx)
	cancel()
	nodes, bytes := budget.nodes, budget.bytes
	_, err := splAssignmentSnapshotRegions(child, spl.AnalyzeQuery(snapshotOwnedFixture))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("child cancellation ignored %v", err)
	}
	if budget.nodes != nodes || budget.bytes != bytes {
		t.Fatal("canceled child spent/reset parent budget")
	}
	deadline, stop := context.WithDeadline(ctx, time.Unix(1, 0))
	defer stop()
	_, err = splAssignmentSnapshotRegions(deadline, spl.AnalyzeQuery(snapshotOwnedFixture))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired child deadline ignored: %v", err)
	}
	if budget.nodes != nodes || budget.bytes != bytes {
		t.Fatal("expired child changed parent budget")
	}
	budget.nodes = 4
	_, err = splAssignmentSnapshotRegions(ctx, spl.AnalyzeQuery(snapshotOwnedFixture))
	var resource *conversionResourceError
	if !errors.As(err, &resource) {
		t.Fatalf("shared node budget ignored %v", err)
	}
	ctx = withSPLSearchCoverage(context.Background())
	ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget).bytes = 8
	_, err = splAssignmentSnapshotRegions(ctx, spl.AnalyzeQuery(snapshotOwnedFixture))
	if !errors.As(err, &resource) {
		t.Fatalf("shared text budget ignored %v", err)
	}
	value := &scalarExpr{kind: "number", text: "1"}
	cycle := &scalarExpr{kind: "binary", text: "+"}
	cycle.args = []*scalarExpr{cycle, value}
	plan := parsedSource{complete: true, selector: selector{kind: "kql"}, stages: []queryStage{{kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: []fieldAssignment{{"a", cycle}, {"b", value}}}}}
	result := prepareAssignmentSnapshots(context.Background(), plan)
	if !result.resource {
		t.Fatal("scalar cycle not bounded")
	}
	if cycle.args[0] != cycle || plan.stages[0].assignments[0].value != cycle {
		t.Fatal("caller scalar graph mutated")
	}
}

func TestAssignmentSnapshotRepeatedHolderTextBudget(t *testing.T) {
	holder := strings.Repeat("h", 512)
	number := func(v string) *scalarExpr {
		return &scalarExpr{kind: "number", text: v, valueType: scalarType{kind: "number"}, language: "kql"}
	}
	ref := func(v string) *scalarExpr {
		return &scalarExpr{kind: "field", text: v, valueType: scalarType{kind: "number"}, language: "kql"}
	}
	assignments := []fieldAssignment{{holder, ref("b")}, {"b", ref(holder)}}
	for i := 0; i < 38; i++ {
		assignments = append(assignments, fieldAssignment{fmt.Sprintf("v%d", i), number("3")})
	}
	p := parsedSource{complete: true, selector: selector{kind: "kql", name: "Events"}, stages: []queryStage{{kind: "assign", assignments: []fieldAssignment{{holder, number("1")}}}, {kind: "assign", assignments: []fieldAssignment{{"b", number("2")}}}, {kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: assignments}}}
	ctx := withSPLSearchCoverage(context.Background())
	ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget).bytes = 16000
	result := prepareAssignmentSnapshots(ctx, p)
	if !result.resource {
		t.Fatal("snapshot holder repeated in every extraction was not charged before rendering")
	}
}

func TestAssignmentSnapshotOwnedScalarDepthIsResourceBounded(t *testing.T) {
	// Native extraction is not an allowance to recurse through an unbounded
	// consumer scalar before its own depth proof. These are private bounded AST
	// probes, distinct from upstream parser incompleteness controls.
	for _, text := range []string{strings.Repeat("-", 200) + "1", strings.Repeat("1+", 200) + "1"} {
		w := splSnapshotRegionsWork{coverage: newSPLSearchCoverage(context.Background())}
		ts, err := w.coverage.lex(text)
		if err != nil {
			t.Fatal(err)
		}
		_, err = w.scalar(ts)
		var resource *conversionResourceError
		if !errors.As(err, &resource) {
			t.Fatalf("deep owned scalar was not classified resource-limited: %v", err)
		}
	}
}
