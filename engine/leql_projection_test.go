package converter

import "testing"

func TestLEQLSelectPreservesFiltersAndReturnedColumns(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "leql", `T | where x==1 | project x,y`, `select(x, y) where(x = 1)`},
		{"spl", "leql", `search index=a | where x=1 | table x y`, `select(x, y) where(x = 1)`},
		{"kql", "leql", `T | project x,y | where x==1`, `select(x, y) where(x = 1)`},
		{"kql", "leql", `T | where z==1 | project x,y`, `select(x, y) where(z = 1)`},
		{"kql", "leql", `T | where original==1 | project renamed=original`, `select(original as renamed) where(original = 1)`},
		{"spl", "leql", `search index=a | eval renamed=original | where renamed=1 | table renamed`, `select(original as renamed) where(original = 1)`},
		{"spl", "leql", `search index=a | table x y | where x=1 | fields - y`, `select(x) where(x = 1)`},
		{"leql", "kql", `select(x,y) where(x=1)`, `Source | where x == 1 | project x, y`},
		{"leql", "spl", `select(original as renamed) where(original=1)`, `search index=YOUR_INDEX | where original = 1 | eval renamed=original | table renamed`},
		{"leql", "kql", `select(x) where(x="*")`, `Source | where x == "*" | project x`},
		{"leql", "spl", `select(x) where(x="*")`, `search index=YOUR_INDEX | where x = "*" | table x`},
		{"leql", "kql", `select("where" as name) where(x=1)`, `Source | where x == 1 | extend name=["where"] | project name`},
		{"leql", "spl", `select(y as x,x as y) where(z=1)`, `search index=YOUR_INDEX | where z = 1 | eval __qc_select_source_1=y | eval __qc_select_source_2=x | eval x=__qc_select_source_1 | eval y=__qc_select_source_2 | table x y`},
		{"leql", "kql", `select(y as x,x as y,__qc_select_source_1) where(z=1)`, `Source | where z == 1 | extend __qc_select_source_2=["y"] | extend __qc_select_source_3=["x"] | extend x=["__qc_select_source_2"] | extend y=["__qc_select_source_3"] | project x, y, __qc_select_source_1`},
	} {
		t.Run(f.query+"->"+f.target, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Status != "warning" || r.Output != f.want {
				t.Fatalf("LEQL returned columns/filter changed: %+v; want %q", r, f.want)
			}
		})
	}
}

func TestLEQLNamedRegexCaptureCannotLoseItsGeneratedKey(t *testing.T) {
	query := `select(id) where(message=/id=(?P<id>\d+)/)`
	for _, target := range []string{"kql", "spl", "eql", "fql", "sigma"} {
		if r := convertProven(Request{Source: "leql", Target: target, Query: query}); r.Output != "" {
			t.Fatalf("capture-generated id became an ordinary existing input key: %s: %+v", target, r)
		}
	}
}

func TestLEQLNestedKeyIdentityRequiresExplicitMapping(t *testing.T) {
	for _, fixture := range []struct{ source, target, query string }{
		{"leql", "kql", `select(process.name as name) where(x=1)`},
		{"leql", "kql", `select("process.name" as name) where(x=1)`},
		{"leql", "spl", `select("process.name" as name) where(x=1)`},
		{"leql", "kql", `where(process.name=1)`},
		{"leql", "spl", `where(x==process.name)`},
		{"kql", "leql", `T | where x==1 | project ["process.name"]`},
		{"spl", "leql", `search index=a | where 'process.name'=1`},
	} {
		r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("nested and flat keys became interchangeable: %q: %+v", fixture.query, r)
		}
	}
	query := `select("process.name" as name) where(x=1)`
	if r := convertProven(Request{Source: "leql", Target: "leql", Query: query}); r.Status != "success" || r.Output != query {
		t.Fatalf("native key identity changed: %+v", r)
	}
}

func TestLEQLSelectCannotReadRemovedColumnsOrHideExecutionStages(t *testing.T) {
	for _, query := range []string{
		`search index=a | table x | where y=1`,
		`search index=a | table x | eval y=z | where y=1 | table y`,
		`search index=a | where x=1 | eval y=x+1 | table y`,
		`search index=a | where x=1 | sort 0 x | head 7 | table x`,
		`search index=a | where x=1 | eval y=x`,
	} {
		if r := convertProven(Request{Source: "spl", Target: "leql", Query: query}); r.Output != "" {
			t.Fatalf("a result stage or removed-column dependency disappeared: %q: %+v", query, r)
		}
	}
}
