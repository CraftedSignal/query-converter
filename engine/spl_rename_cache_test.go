package converter

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSPLRenameSharedOriginalProofSupportsManyOwnedStages(t *testing.T) {
	// This is a linear source-owned schema chain, not expanded snapshot JSON or
	// overlapping pair semantics. Rechecking its entire graph per rename is not
	// necessary semantic work and must not consume a quadratic shared allowance.
	source := `search index=alpha | eval a=7`
	want := `Source | extend a=7`
	old := "a"
	for i := 0; i < 64; i++ {
		name := fmt.Sprintf("renamed_%d", i)
		source += " | rename " + old + " AS " + name
		want += " | project-away " + name + " | project-rename " + name + "=" + old
		old = name
	}
	source += " | table id " + old
	want += " | project id, " + old
	native := spl.AnalyzeQuery(source)
	if native == nil || native.ExpressionIncomplete || len(native.Errors) != 0 || native.Dataflow == nil || !native.Dataflow.Complete {
		t.Fatalf("original many-rename fixture has no complete native authority: %+v", native)
	}
	original, _ := json.Marshal(native)
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	t.Logf("source=%s\nexpected=%s\nresponse=%+v", source, want, r)
	if r.Status != "warning" || r.Output != want || r.Reportable {
		t.Fatalf("bounded owned renames recharged whole original graph: %+v", r)
	}
	rows := []planRow{{"id": float64(1), "renamed_63": "old"}, {"id": float64(1), "renamed_63": nil}, {"id": float64(2), "extra": "retained until table"}}
	expected := []planRow{{"id": float64(1), old: float64(7)}, {"id": float64(1), old: float64(7)}, {"id": float64(2), old: float64(7)}}
	for _, side := range []struct{ language, text string }{{"spl", source}, {"kql", r.Output}} {
		got, err := absentRenameSyntaxRows(side.language, side.text, rows)
		if err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s actual syntax rows=%v error=%v want=%v", side.language, got, err, expected)
		}
	}
	p := sourceFromSPLContext(context.Background(), native)
	after, _ := json.Marshal(native)
	if !reflect.DeepEqual(original, after) {
		t.Fatal("cache mutated original native model")
	}
	if !p.complete || p.resource || p.unsupported != "" {
		t.Fatalf("bounded original consumer failed: %+v", p)
	}
	same := convertProven(Request{Source: "spl", Target: "spl", Query: source})
	if same.Status != "success" || same.Output != source || !strings.Contains(same.Output, "renamed_63") {
		t.Fatal("many-rename native byte pass-through changed")
	}
}
