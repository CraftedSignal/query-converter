package leql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/translate"
)

// Translations into LEQL, written by hand from the Rapid7 pages named per
// case. "components" is Components for Building a Query.
func TestWrite(t *testing.T) {
	long := `.{1000}.{1000}.{1,}`
	for _, c := range []struct {
		lang, query, want string
		notes             []string // notes that must be there
	}{
		// No length function; RE2 (components, regular expressions) counts
		// characters. RE2 repeats at most 1000 times at once.
		{"kql", `T | where strlen(a) > 100`, `where(a = /^(?:(?s).{101,})$/)`, nil},
		{"kql", `T | where strlen(a) >= 2001`, `where(a = /^(?:(?s)` + long + `)$/)`, nil},
		{"kql", `T | where strlen(a) <= 100`, `where(a = /^(?:(?s).{0,100})$/)`, nil},
		{"kql", `T | where strlen(a) < 5`, `where(a = /^(?:(?s).{0,4})$/)`, nil},
		{"kql", `T | where strlen(a) == 3`, `where(a = /^(?:(?s).{3})$/)`, nil},
		// Array items by number (components: key.0 = value).
		{"kql", `T | where a[1] == "x"`, `where(a.1 = "x")`, nil},
		// The last entries are the first in the other time order (Log Search
		// glossary, sort; components, limit). EQL lists oldest first (its
		// reader says so in the plan), SPL newest first.
		{"eql", `any where a == 1 | tail 5`, `where(a = 1) sort(desc) limit(5)`, nil},
		{"spl", `a=1 | tail 5`, `where(a = 1) sort(asc) limit(5)`, []string{"row-order"}},
		// Two limits in a row are the smaller one.
		{"spl", `a=1 | sort - _time | head 7`, `where(a = 1) sort(desc) limit(7)`, nil},
		// "Has text" alone says the key is there (components: key != "").
		{"eql", `any where not a[2] regex~ ""`, `where(a.2 != "")`, nil},
		// One row per combination: a grouping, which also counts (components,
		// groupby). 40 groups unless limit() says more (components, limit).
		{"kql", `T | distinct a, b`, `groupby(a, b) calculate(count)`, []string{"result-shape", "group-limit"}},
		{"kql", `T | summarize count() by a`, `groupby(a) calculate(count)`, []string{"group-limit"}},
		{"kql", `T | summarize count() by a | take 10`, `groupby(a) calculate(count) limit(10)`, nil},
	} {
		got := translate.Translate(c.lang, "leql", c.query, nil)
		if got.Text != c.want {
			var kept []string
			for _, k := range got.Carried {
				kept = append(kept, k.What)
			}
			t.Errorf("%s %s\n got %s (kept %s)\nwant %s", c.lang, c.query, got.Text, strings.Join(kept, ","), c.want)
			continue
		}
		var codes []string
		for _, n := range got.Notes {
			codes = append(codes, n.Code)
		}
		for _, want := range c.notes {
			if !slices.Contains(codes, want) {
				t.Errorf("%s %s: notes %v, want %s", c.lang, c.query, codes, want)
			}
		}
		if c.notes == nil && slices.Contains(codes, "group-limit") {
			t.Errorf("%s %s: notes %v, no group-limit wanted", c.lang, c.query, codes)
		}
	}
}
