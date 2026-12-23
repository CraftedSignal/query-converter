package converter

import "testing"

func TestUnmodeledTemporalPredicateCannotDisappearFromBooleanBranches(t *testing.T) {
	for _, query := range []string{
		`Events | where code==1 and TimeGenerated>ago(30d)`,
		`Events | where code==1 or TimeGenerated>ago(30d)`,
		`union (Events | where code==1 and TimeGenerated>ago(30d)),(Other | where code==2)`,
		`let a=Events | where code==1 and TimeGenerated>ago(30d); a | project code`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" {
			t.Fatalf("an unmodeled temporal atom must never become only the other predicate: %q: %+v", query, r)
		}
	}
}
