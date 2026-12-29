package converter

import "testing"

func TestKQLKeywordFieldsStayFieldIdentifiersAcrossStages(t *testing.T) {
	for _, tt := range []struct{ source, query, want string }{
		{"sigma", "detection:\n  s:\n    where: 1\n  condition: s\n", `Source | where ["where"] == 1`},
		{"spl", `search index=a | where 'true'=1`, `Source | where ["true"] == 1`},
		{"spl", `search index=a | eval where=1 | table where`, `Source | extend ["where"]=1 | project ["where"]`},
		{"spl", `search index=a | sort 0 +where | head 7`, `Source | sort by ["where"] asc nulls last | take 7`},
	} {
		r := convertProven(Request{Source: tt.source, Target: "kql", Query: tt.query})
		if r.Status != "warning" || r.Output != tt.want {
			t.Fatalf("keyword field changed meaning: %+v want%q", r, tt.want)
		}
	}
}
