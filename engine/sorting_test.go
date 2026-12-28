package converter

import (
	"strings"
	"testing"
)

func TestSortNullPoliciesMatchAuthoredOutputs(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"spl", "kql", `search index=a | sort 0 +x`, `Source | sort by x asc nulls last`},
		{"kql", "spl", `T | sort by x asc`, `search index=YOUR_INDEX | sort 0 -x | reverse`},
		{"kql", "spl", `T | sort by x asc, y asc`, `search index=YOUR_INDEX | sort 0 -x, -y | reverse`},
		{"kql", "spl", `T | sort by x desc`, `search index=YOUR_INDEX | sort 0 -x`},
		{"kql", "spl", `T | sort by x asc nulls last`, `search index=YOUR_INDEX | sort 0 +x`},
		{"kql", "spl", `T | sort by x desc nulls first`, `search index=YOUR_INDEX | sort 0 +x | reverse`},
		{"spl", "kql", `search index=a | sort 0 -x | reverse`, `Source | sort by x asc`},
		{"kql", "spl", `T | project x,y | sort by x asc,y desc`, `search index=YOUR_INDEX | table x y | eval __qc_sort_null_1=if(isnull(x), 1, 0) | sort 0 -__qc_sort_null_1, +x, -y | fields - __qc_sort_null_1`},
		{"kql", "spl", `T | project x,y,z | sort by x asc,y asc,z desc`, `search index=YOUR_INDEX | table x y z | eval __qc_sort_null_1=if(isnull(x), 1, 0), __qc_sort_null_2=if(isnull(y), 1, 0) | sort 0 -__qc_sort_null_1, +x, -__qc_sort_null_2, +y, -z | fields - __qc_sort_null_1 __qc_sort_null_2`},
		{"kql", "spl", `T | project __qc_sort_null_1,x,y | sort by x asc,y desc`, `search index=YOUR_INDEX | table __qc_sort_null_1 x y | eval __qc_sort_null_2=if(isnull(x), 1, 0) | sort 0 -__qc_sort_null_2, +x, -y | fields - __qc_sort_null_2`},
		{"kql", "spl", `T | where isnotnull(x) | sort by x asc,y desc`, `search index=YOUR_INDEX | where NOT (isnull(x)) | sort 0 +x, -y`},
		{"spl", "kql", `search index=a | table x y | eval __qc_sort_null_1=if(isnull(x),1,0) | sort 0 -__qc_sort_null_1,+x,-y | fields - __qc_sort_null_1`, `Source | project x, y | sort by x asc, y desc`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Status != "warning" || r.Output != f.want {
				t.Fatalf("sort null policy: %+v; want %q", r, f.want)
			}
		})
	}
}

func TestSortNullHelpersRequireKnownInputSchema(t *testing.T) {
	// An unmentioned input field can collide with any invented helper name.
	// Uniform null order can use reverse without modifying event fields;
	// mixed policies need a known schema before allocating rank helpers.
	r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | sort by x asc,y desc`})
	if r.Output != "" || r.Status != "unsupported" {
		t.Fatalf("unknown input fields could be overwritten by helpers: %+v", r)
	}
	for _, query := range []string{
		`search index=a | eval __qc_sort_null_1=if(isnull(x),1,0) | sort 0 -__qc_sort_null_1,+x,-y | fields - __qc_sort_null_1`,
		`search index=a | table x y __qc_sort_null_1 | eval __qc_sort_null_1=if(isnull(x),1,0) | sort 0 -__qc_sort_null_1,+x,-y | fields - __qc_sort_null_1`,
		`search index=a | table x y | eval __qc_sort_null_1=if(isnull(x),2,0) | sort 0 -__qc_sort_null_1,+x,-y | fields - __qc_sort_null_1`,
		`search index=a | table x y | eval __qc_sort_null_1=if(isnull(x),1,0) | sort 0 -__qc_sort_null_1,+x,-y`,
		`search index=a | table x y | eval rank=if(isnull(z),1,0) | sort 0 -rank,+z,-y | fields - rank`,
		`search index=a | table x y | sort 0 +z,-y`,
	} {
		if r := convertProven(Request{Source: "spl", Target: "kql", Query: query}); r.Output != "" {
			t.Fatalf("unsafe or partial null-rank envelope was erased: %q: %+v", query, r)
		}
	}
	// A restored aggregate key is part of the closed schema too. Treating the
	// physical helper envelope as its logical schema would miss this column
	// and erase an authored overwrite/drop during sort normalization.
	query := strings.ReplaceAll(groupedCountSPL, "host", "__qc_sort_null_1") + ` | eval __qc_sort_null_1=if(isnull(n),1,0) | sort 0 -__qc_sort_null_1,+n | fields - __qc_sort_null_1`
	if r := convertProven(Request{Source: "spl", Target: "kql", Query: query}); r.Output != "" {
		t.Fatalf("restored aggregate key was overwritten and then hidden: %+v", r)
	}
}
