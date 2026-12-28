package converter

import (
	"context"
	"encoding/json"
	"errors"
	spl "github.com/craftedsignal/spl-parser"
	"strings"
	"testing"
)

const snapshotArrayFixture = `index=alpha | eval a=1,b=2 | eval a=json_array(b,a) | eval b=json_extract(a,"{1}") | eval a=json_extract(a,"{0}")`

func TestAssignmentArrayCanonicalRowsAndRecovery(t *testing.T) {
	const source = `Events | extend a=1,b=2 | extend a=b,b=a`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: source})
	want := `search index=YOUR_INDEX | eval a=1 | eval b=2 | eval a=json_array(b, a) | eval b=json_extract(a, "{1}") | eval a=json_extract(a, "{0}")`
	if r.Status != "warning" || r.Output != want {
		t.Fatalf("array exact output: %+v; want %s", r, want)
	}
	rows := []planRow{{"id": "same", "open": planRow{"nullable": nil}}, {"id": "same", "open": planRow{"nullable": nil}}}
	expected := []planRow{{"id": "same", "open": planRow{"nullable": nil}, "a": float64(2), "b": float64(1)}, {"id": "same", "open": planRow{"nullable": nil}, "a": float64(2), "b": float64(1)}}
	assertPlanRows(t, snapshotSyntaxRows(t, "kql", source, rows), expected)
	assertPlanRows(t, snapshotSyntaxRows(t, "spl", r.Output, rows), expected)
	back := convertProven(Request{Source: "spl", Target: "kql", Query: r.Output})
	if back.Status != "warning" {
		t.Fatalf("array recovery: %+v", back)
	}
	assertPlanRows(t, snapshotSyntaxRows(t, "kql", back.Output, rows), expected)
}
func TestAssignmentArrayOriginalOwnership(t *testing.T) {
	q := spl.AnalyzeQuery(snapshotArrayFixture)
	before, _ := json.Marshal(q)
	regions, err := splAssignmentSnapshotRegions(context.Background(), q)
	if err != nil || len(regions) != 1 || regions[2].count != 3 {
		t.Fatalf("array owned region: %+v %v", regions, err)
	}
	after, _ := json.Marshal(q)
	if string(before) != string(after) {
		t.Fatal("caller native model mutated")
	}
}
func TestAssignmentArrayRejectsPartialMembersAndPaths(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(snapshotArrayFixture, "json_array(b,a)", "json_array(b,a,999)", 1),
		strings.Replace(snapshotArrayFixture, "json_array(b,a)", "json_array(b,a,opaque(1))", 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"[1]"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{-1}"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{01}"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{2}"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{0}"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{1}.x"`, 1),
		strings.Replace(snapshotArrayFixture, `"{1}"`, `"{1}","{0}"`, 1),
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: bad})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("partial array emitted: %s %+v", bad, r)
		}
	}
}
func TestAssignmentArrayReaderConsumesEveryMemberBeforeRows(t *testing.T) {
	x, e := snapshotRowExpression(`json_array("001","é雪","")`)
	if e != nil {
		t.Fatal(e)
	}
	value, e := x.value(planRow{})
	if e != nil || value != `["001","é雪",""]` {
		t.Fatalf("array string value: %v %v", value, e)
	}
	for _, text := range []string{`json_extract(a,"[0]")`, `json_extract(a,"{0}","{1}")`, `json_array(1,opaque(1))`, `json_array(json_array(1,2),3)`, `json_array(json_object("x",1),3)`} {
		if _, e := snapshotRowExpression(text); e == nil {
			t.Fatalf("reader accepted unmodeled source %s", text)
		}
	}
}

func TestAssignmentArrayOwnerMutationsAndSharedResources(t *testing.T) {
	original := spl.AnalyzeQuery(snapshotArrayFixture)
	data, _ := json.Marshal(original)
	for _, mutate := range []func(*spl.SemanticQuery){
		func(q *spl.SemanticQuery) { q.Dataflow.Bindings[2].InputScopeID = "foreign" },
		func(q *spl.SemanticQuery) { q.Dataflow.Bindings[2].Ordinal = 1 },
		func(q *spl.SemanticQuery) { q.Dataflow.Stages[2].Source += ",dead=999" },
		func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].Inputs[0].ScopeID = "foreign" },
		func(q *spl.SemanticQuery) { q.Dataflow.Scopes[5].ParentID = "foreign" },
		func(q *spl.SemanticQuery) { q.Dataflow.Stages[3].PipeStage++ },
	} {
		var bad spl.SemanticQuery
		if err := json.Unmarshal(data, &bad); err != nil {
			t.Fatal(err)
		}
		mutate(&bad)
		if _, err := splAssignmentSnapshotRegions(context.Background(), &bad); err == nil {
			t.Fatal("forged array ownership accepted")
		}
	}
	ctx := withSPLSearchCoverage(context.Background())
	budget := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
	nodes, text := budget.nodes, budget.bytes
	child, cancel := context.WithCancel(ctx)
	cancel()
	_, err := splAssignmentSnapshotRegions(child, original)
	if !errors.Is(err, context.Canceled) || budget.nodes != nodes || budget.bytes != text {
		t.Fatal("canceled child altered shared budget", err)
	}
	budget.nodes = 1
	_, err = splAssignmentSnapshotRegions(ctx, original)
	var resource *conversionResourceError
	if !errors.As(err, &resource) {
		t.Fatal("node resource not preserved", err)
	}
	ctx = withSPLSearchCoverage(context.Background())
	ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget).bytes = 8
	_, err = splAssignmentSnapshotRegions(ctx, original)
	if !errors.As(err, &resource) {
		t.Fatal("text resource not preserved", err)
	}
	after, _ := json.Marshal(original)
	if string(data) != string(after) {
		t.Fatal("caller native model altered")
	}
}
