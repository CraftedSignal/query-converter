package converter

import (
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSnapshotKeywordFieldQuotingKeepsAcyclicRowsAndNativeIdentity(t *testing.T) {
	for _, tc := range []struct {
		query, want string
		row         planRow
	}{
		{`Events | extend ["and"]=1 | project ["and"]`, `search index=YOUR_INDEX | eval 'and'=1 | table 'and'`, planRow{"and": float64(1)}},
		{`Events | extend ["OR"]=1 | project ["OR"]`, `search index=YOUR_INDEX | eval 'OR'=1 | table 'OR'`, planRow{"OR": float64(1)}},
		{`Events | extend ["not"]=1 | project ["not"]`, `search index=YOUR_INDEX | eval 'not'=1 | table 'not'`, planRow{"not": float64(1)}},
		{`Events | extend ["in"]=1 | project ["in"]`, `search index=YOUR_INDEX | eval 'in'=1 | table 'in'`, planRow{"in": float64(1)}},
		{`Events | extend ["and"]=1 | project-away ["and"] | project id`, `search index=YOUR_INDEX | eval 'and'=1 | fields - 'and' | table id`, planRow{"id": float64(17)}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("acyclic field identity refused: %+v want %s", r, tc.want)
			}
			for _, d := range r.Diagnostics {
				if d.Code == "target-compatibility" {
					t.Fatal("acyclic assignment received tuple compatibility notice")
				}
			}
			native := spl.AnalyzeQuery(r.Output)
			if native.ExpressionIncomplete || len(native.Errors) != 0 || native.Dataflow == nil || !native.Dataflow.Complete {
				t.Fatalf("quoted native target is not complete %+v", native)
			}
			for _, b := range native.Dataflow.Bindings {
				if b.Field != "and" && b.Field != "OR" && b.Field != "not" && b.Field != "in" && b.Field != "id" {
					t.Fatalf("single quote became literal field identity %+v", b)
				}
			}
			initial := []planRow{{"id": float64(17)}}
			assertPlanRows(t, snapshotSyntaxRows(t, "kql", tc.query, initial), []planRow{tc.row})
			assertPlanRows(t, snapshotSyntaxRows(t, "spl", r.Output, initial), []planRow{tc.row})
			same := convertProven(Request{Source: "spl", Target: "spl", Query: r.Output})
			if same.Status != "success" || same.Output != r.Output {
				t.Fatalf("native quoted-field bytes changed %+v", same)
			}
		})
	}
}
func TestSnapshotKeywordJoinKeyOwnedLiteralIdentity(t *testing.T) {
	query := `Alpha | project ["and"],x | join kind=inner (Beta | sort by id asc nulls last | take 1 | project ["and"],y) on ["and"]`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Status != "warning" {
		t.Fatalf("literal keyword join key refused %+v", r)
	}
	native := spl.AnalyzeQuery(r.Output)
	if native.ExpressionIncomplete || len(native.Errors) != 0 || len(native.Joins) != 1 || len(native.Joins[0].JoinFields) != 1 || native.Joins[0].JoinFields[0] != "and" {
		t.Fatalf("native key is not exact and field %+v", native)
	}
	data := map[string][]planRow{"YOUR_INDEX_1": {{"and": float64(1), "x": float64(4)}}, "YOUR_INDEX_2": {{"and": float64(1), "y": float64(5), "id": float64(1)}}}
	want := []planRow{{"and": float64(1), "and1": float64(1), "x": float64(4), "y": float64(5)}}
	assertPlanRows(t, snapshotSyntaxBag(t, "spl", r.Output, data), want)
}
