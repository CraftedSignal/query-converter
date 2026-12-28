package converter

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAssignmentSnapshotIntrinsicMetadataRetainsInputValue(t *testing.T) {
	query := `index=ALPHA | eval x="payload" | eval index=json_object("0",x,"1",index) | eval x=json_extract_exact(index,"1") | eval index=json_extract_exact(index,"0") | table index x`
	want := `Source | extend index="alpha" | extend x="payload" | extend index=x, x=index | project index, x`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
	if r.Status != "warning" || r.Output != want {
		t.Fatalf("batch intrinsic old value lost: %+v", r)
	}
	expected := []planRow{{"index": "payload", "x": "alpha"}}
	assertPlanRows(t, snapshotSyntaxRows(t, "spl", query, []planRow{{"index": "alpha", "id": float64(7)}}), expected)
	assertPlanRows(t, snapshotSyntaxRows(t, "kql", r.Output, []planRow{{"index": "unrelated-target", "id": float64(7)}}), expected)
}
func TestAssignmentSnapshotModeSensitiveWalkers(t *testing.T) {
	field := func(name string) *scalarExpr {
		return &scalarExpr{kind: "field", text: name, language: "spl", valueType: scalarType{nullable: true}}
	}
	number := func(v string) *scalarExpr {
		return &scalarExpr{kind: "number", text: v, language: "spl", valueType: scalarType{kind: "number"}}
	}
	batch := queryStage{kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: []fieldAssignment{{"index", number("7")}, {"x", field("index")}}}
	p := parsedSource{complete: true, selector: selector{kind: "spl", name: "alpha"}, stages: []queryStage{batch}}
	before, _ := json.Marshal(p.stages[0].assignments)
	w := splMetadataWork{remaining: limits.SemanticProofNodes, text: MaxSourceBytes, active: map[*queryStage]bool{}, scalarActive: map[*scalarExpr]bool{}, filterActive: map[*filter]bool{}}
	proof := w.needs(p, 0, 0)
	if proof.sourceRead&splIndexMetadata == 0 {
		t.Fatal("snapshot reverse demand killed original metadata read")
	}
	result := w.lower(p, proof, 0)
	last := result.stages[len(result.stages)-1]
	if last.assignmentPolicy != assignmentSnapshot || last.assignments[1].value.valueType.kind != "string" || last.assignments[1].value.valueType.nullable {
		t.Fatalf("snapshot RHS inferred after prior output publication: %+v", last)
	}
	after, _ := json.Marshal(p.stages[0].assignments)
	if string(before) != string(after) {
		t.Fatal("metadata changed caller scalar annotations")
	}

	work := func() *splStringUnionWork {
		return &splStringUnionWork{remaining: limits.SemanticProofNodes, text: MaxSourceBytes, active: map[*queryStage]bool{}, filters: map[*filter]bool{}, scalars: map[*scalarExpr]bool{}}
	}
	state := newSPLStringUnionState()
	state.scope.write("v")
	state.kinds["v"], state.present["v"], state.stringWitness["v"] = "string", true, true
	snapshot := queryStage{kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: []fieldAssignment{{"v", number("7")}, {"x", field("v")}}}
	s := work().advance(state, snapshot)
	if s.kinds["v"] != "number" || s.stringWitness["v"] || s.kinds["x"] != "string" || !s.present["x"] || !s.stringWitness["x"] {
		t.Fatalf("snapshot witness publication lost input: %+v", s)
	}
	if work().hazardsUnobservedAfter([]queryStage{snapshot}, map[string]bool{"v": true}) {
		t.Fatal("old value read hidden by simultaneous output kill")
	}
	state = newSPLStringUnionState()
	state.scope.remove("a")
	state.scope.write("b")
	state.kinds["b"], state.present["b"], state.stringWitness["b"] = "string", true, true
	snapshot.assignments = []fieldAssignment{{"a", field("b")}, {"b", field("a")}}
	s = work().advance(state, snapshot)
	if !s.scope.absent["b"] || s.kinds["a"] != "string" || !s.present["a"] || s.present["b"] {
		t.Fatalf("snapshot missing copy became sequential: %+v", s)
	}
	p.stages = []queryStage{{kind: "project", fields: []string{"b"}}, snapshot}
	missing := lowerSPLMissingCopies(p)
	if missing.unsupported == "" {
		t.Fatal("nullable snapshot split into sequential copy stages")
	}
	p = parsedSource{complete: true, selector: selector{kind: "kql", name: "Events", mapped: []string{"Events"}}, stages: []queryStage{batch}}
	if !sameQuery(p, p, "kql") {
		t.Fatal("snapshot plan not equal to itself")
	}
	other := p
	other.stages = append([]queryStage(nil), p.stages...)
	other.stages[0].assignmentPolicy = ""
	if sameQuery(p, other, "kql") {
		t.Fatal("query equality ignored assignment policy")
	}

	// Exact proof owns detached clones; a valid DAG remains shared only in caller.
	value := number("2")
	source := parsedSource{complete: true, selector: selector{kind: "kql"}, stages: []queryStage{{kind: "assign", assignments: []fieldAssignment{{"a", number("1")}}}, {kind: "assign", assignments: []fieldAssignment{{"b", value}}}, {kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: []fieldAssignment{{"a", field("b")}, {"b", field("a")}}}}}
	orig := source.stages[2].assignments[0].value
	copy := prepareAssignmentSnapshots(context.Background(), source)
	if copy.unsupported != "" || copy.resource || copy.stages[2].assignments[0].value == orig || orig.valueType.kind != "" {
		t.Fatal("exact fact proof changed caller nodes or failed to detach")
	}
}

func TestAssignmentSnapshotDistinctPhysicalIndexValuesRemainStrings(t *testing.T) {
	query := `(index=alpha OR index=beta) | eval x="payload" | eval index=json_object("0",x,"1",index) | eval x=json_extract_exact(index,"1") | eval index=json_extract_exact(index,"0") | table index x`
	r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
	if r.Status != "warning" {
		t.Fatalf("source-set intrinsic strings refused %+v", r)
	}
	want := []planRow{{"index": "payload", "x": "alpha"}, {"index": "payload", "x": "beta"}, {"index": "payload", "x": "beta"}}
	data := map[string][]planRow{"Source_1": {{"index": "wrong-1"}}, "Source_2": {{"index": "wrong-2"}, {"index": "wrong-2"}}}
	assertPlanRows(t, snapshotSyntaxBag(t, "kql", r.Output, data), want)
}
func TestAssignmentSnapshotUnknownJSONProfilesRetainNativeSource(t *testing.T) {
	for _, query := range []string{
		`index=alpha | eval a=json_object("0",unknown,"1",1) | eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0")`,
		`index=alpha | eval a=json_object("0",null(),"1","") | eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0")`,
		`index=alpha | eval a=json_object("0",b,"1",a) | eval b=json_extract_exact(a,"1") | eval a=json_extract_exact(a,"0")`,
	} {
		t.Run(query, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
			if r.Output != "" || r.Status != "unsupported" {
				t.Fatalf("unknown/null/MV tuple profile emitted: %+v", r)
			}
			same := convertProven(Request{Source: "spl", Target: "spl", Query: query})
			if same.Output != query || same.Status != "success" {
				t.Fatalf("valid native JSON changed: %+v", same)
			}
		})
	}
}
