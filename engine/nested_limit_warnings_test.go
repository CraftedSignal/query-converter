package converter

import (
	"strings"
	"testing"
)

func TestNestedLimitedPlanRetainsTotalOrderWarning(t *testing.T) {
	for _, f := range []struct{ source, target, query string }{
		{"kql", "spl", `L | project key,a | join kind=inner (R | sort by record_id asc nulls last | take 3 | project key,b) on key`},
		{"spl", "kql", `search index=l | table key a | join type=left max=0 key [search index=r | sort 0 +record_id | head 3 | table key b]`},
		{"kql", "spl", `L | where x==1 | union (R | sort by record_id asc nulls last | take 3 | project x)`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Output == "" {
			t.Fatalf("authored bounded plan did not translate: %+v", r)
		}
		count := 0
		for _, d := range r.Diagnostics {
			if d.Code == "row-order" && strings.Contains(d.Message, "total order") && strings.Contains(d.Message, "tiebreakers") {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("nested limit requires one total-order warning: %+v", r)
		}
	}
}
