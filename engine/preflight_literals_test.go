package converter

import "testing"

func TestKQLVerbatimTrailingBackslashIsNotAnUnclosedQuote(t *testing.T) {
	query := `T | extend s=@"C:\" @"folder" | project s`
	if complete, d := CheckCompleteness("kql", query); !complete {
		t.Fatalf("valid verbatim literal falsely incomplete: %+v", d)
	}
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | eval s="C:\\folder" | table s` {
		t.Fatalf("verbatim value lost: %+v", r)
	}
	for _, draft := range []string{`T | extend s=@"C:\`, `T | where x ==`} {
		if complete, _ := CheckCompleteness("kql", draft); complete {
			t.Fatalf("unfinished draft accepted:%q", draft)
		}
	}
}
