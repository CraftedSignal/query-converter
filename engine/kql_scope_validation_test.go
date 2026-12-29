package converter

import (
	"strings"
	"testing"
)

// Every rejected read refers to a name absent from a closed input schema.
// EXTEND's comma assignments read one input snapshot, so b=a cannot make b
// available to c=b in that same authored stage.
func TestKQLClosedScopeReadsAreInvalidAtPublicBoundaries(t *testing.T) {
	for _, query := range []string{
		`Events | project a | extend b=c`,
		`Events | project a | extend b=abs(c)`,
		`Events | project a | extend b=a,c=b`,
		`Events | project a | where c == 1`,
		`Events | project a | where a == c`,
		`Events | project a | where isnull(c)`,
		`Events | project a | sort by c asc`,
		`Events | project a | project c`,
		`Events | project a,b | project-away b | extend c=b`,
		`Events | project-away c | extend b=c`,
		`Events | project-away c | extend c=1,b=c`,
		`Events | project-rename b=c | extend x=c`,
		`Events | project-rename b=c | extend c=1,x=c`,
		`Events | project a | union (Other | project a | sort by a asc | take 1) | extend b=c`,
		`Events | project a | union (Other | project a | sort by a asc | take 1) | extend b=a_nonsense`,
		`Events | project a | union (Other | project b | sort by b asc | take 1) | extend c=a_string`,
		`Events | project-away a_nonsense | union (Other | project-away a_nonsense) | extend b=a_nonsense`,
		`Events | project key,a | join kind=inner (Other | project key,b | sort by key asc | take 1) on key | extend c=z`,
		`Events | project a | summarize n=sum(c)`,
		`Events | summarize n=count() | extend b=a`,
		`Events | summarize n=count() by a | where c == 1`,
		`union (Events | project a | extend b=c),(Other | project a)`,
		`Events | project key,a | join kind=inner (Other | project key,b | extend c=a) on key`,
		`let selected=Events | project a; selected | extend b=c`,
	} {
		t.Run(query, func(t *testing.T) {
			for _, target := range []string{"spl", "eql", "fql", "leql", "sigma"} {
				r := convertProven(Request{Source: "kql", Target: target, Query: query})
				if r.Status != "error" || r.Output != "" || r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "invalid-source" {
					t.Errorf("invalid closed-scope read reached %s conversion/reporting: %+v", target, r)
				}
			}
			if complete, d := CheckCompleteness("kql", query); complete || len(d) != 1 || d[0].Code != "invalid-source" {
				t.Errorf("invalid closed-scope read became complete/reportable: %v, %+v", complete, d)
			}
			if native := convertProven(Request{Source: "kql", Target: "kql", Query: query}); native.Status != "success" || native.Output != query || native.Reportable {
				t.Errorf("exact native preservation changed: %+v", native)
			}
		})
	}
}

func TestKQLClosedScopeRetainsLegalSnapshotAndSeparateStageReads(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`Events | project a | extend b=a | extend c=b | project c`, `search index=YOUR_INDEX | table a | eval b=a | eval c=b | table c`},
		{`Events | project a | extend b=a,c=a`, `search index=YOUR_INDEX | table a | eval b=a | eval c=a`},
		{`Events | extend b=c`, `search index=YOUR_INDEX | eval b=c`},
		{`Events | summarize n=count() | extend b=n`, `search index=YOUR_INDEX | stats count AS n | eval b=n`},
		{`Events | project a,b | project-rename c=b | extend d=c`, `search index=YOUR_INDEX | table a b | rename b AS c | eval d=c`},
		{`Events | project-away c | extend c=1 | extend b=c`, `search index=YOUR_INDEX | fields - c | eval c=1 | eval b=c`},
		{`Events | project-rename b=c | extend c=1 | extend x=c`, `search index=YOUR_INDEX | rename c AS b | eval c=1 | eval x=c`},
		{`Events | project a,c | project-away c | extend c=1 | extend b=c`, `search index=YOUR_INDEX | table a c | fields - c | eval c=1 | eval b=c`},
		{`Events | project key,a | join kind=inner (Other | project key,b | sort by key asc | take 1) on key | extend c=key1`, `search index=YOUR_INDEX_1 | table key a | join type=inner max=0 key [ search index=YOUR_INDEX_2 | table key b | sort 0 -key | reverse | head 1 | eval key1=key ] | eval c=key1`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: f.query})
			if r.Status != "warning" || r.Output != f.want || r.Reportable {
				t.Fatalf("legal typed read changed: %+v; want %q", r, f.want)
			}
			if complete, d := CheckCompleteness("kql", f.query); !complete {
				t.Fatalf("legal typed read became incomplete: %+v", d)
			}
		})
	}
}

func TestSPLClosedScopeMissingReadsKeepNativeNullSemantics(t *testing.T) {
	for _, fixture := range []struct {
		query, want string
		rows        []planRow
	}{
		{`search index=events | table a | eval b=c`, `Source | project a | project-away b`, []planRow{{"a": float64(1)}}},
		{`search index=events | fields - c | eval b=c`, `Source | project-away c | project-away b`, []planRow{{"a": float64(1), "x": "old x", "key": "k", "z": float64(12), "outside": "keep"}}},
		{`search index=events | rename c AS b | eval x=c`, `Source | project-away b | project-rename b=c | project-away x`, []planRow{{"a": float64(1), "b": float64(9), "key": "k", "z": float64(12), "outside": "keep"}}},
		{`search index=events | table a | append [search index=other | sort 0 +a | head 1 | table a] | eval b=c`, `Source_1 | project a | union (Source_2 | sort by a asc nulls last | take 1 | project a) | project-away b`, []planRow{{"a": float64(1)}, {"a": float64(2)}}},
		{`search index=events | table a | append [search index=other | sort 0 +a | head 1 | table a] | eval b=a_nonsense`, `Source_1 | project a | union (Source_2 | sort by a asc nulls last | take 1 | project a) | project-away b`, []planRow{{"a": float64(1)}, {"a": float64(2)}}},
		{`search index=events | table a | append [search index=other | sort 0 +b | head 1 | table b] | eval c=a_string`, `Source_1 | project a | union (Source_2 | sort by b asc nulls last | take 1 | project b) | project-away c`, []planRow{{"a": float64(1)}, {"b": float64(5)}}},
		{`search index=events | eval a=1 | table a | append [search index=other | eval a=2 | sort 0 +a | head 1 | table a] | eval b=a_string`, `Source_1 | extend a=1 | project a | union (Source_2 | extend a=2 | sort by a asc | take 1 | project a) | project-away b`, []planRow{{"a": float64(1)}, {"a": float64(2)}}},
		{`search index=events | table key a | join type=inner max=0 key [search index=other | sort 0 +key | head 1 | table key b] | eval c=z`, `Source_1 | project key, a | join kind=inner (Source_2 | sort by key asc nulls last | take 1 | project key, b) on key | project-away key1 | project-away c`, []planRow{{"key": "k", "a": float64(1), "b": float64(5)}}},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: fixture.query})
			if fixture.want == "" {
				if r.Status != "error" || r.Output != "" || !r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "target-validation" {
					t.Fatalf("unknown derived column became a guessed deletion: %+v", r)
				}
			} else {
				if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
					t.Fatalf("proved absent COPY failed faithful deletion: %+v; want %q", r, fixture.want)
				}
				// These final rows are hand-authored, including old destination values
				// and columns unmentioned by the drop/copy pair.
				left := []planRow{{"a": float64(1), "c": float64(9), "b": "old b", "x": "old x", "key": "k", "z": float64(12), "outside": "keep"}}
				data := map[string][]planRow{"Source": left, "Source_1": left, "Source_2": {{"a": float64(2), "b": float64(5), "key": "k"}}}
				target := parseWithTimeout("kql", r.Output)
				assertPlanRows(t, runPlanOracle(t, target, data), fixture.rows)
				// Independently exercise the authored final SPL COPY against the
				// explicit post-prefix rows. An existing destination must vanish.
				last := strings.TrimSpace(fixture.query[strings.LastIndex(fixture.query, "|")+1:])
				destination := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(last, "eval "), "=", 2)[0])
				sourceRows := []planRow{}
				for _, row := range fixture.rows {
					input := clonePlanRow(row)
					input[destination] = "old destination"
					sourceRows = append(sourceRows, missingCopyNativeRow(t, "spl", "index=fixture | "+last, input))
				}
				assertPlanRows(t, sourceRows, fixture.rows)
			}
			for _, d := range r.Diagnostics {
				if d.Code == "invalid-source" {
					t.Fatalf("legal SPL source was labeled invalid: %+v", r)
				}
			}
			if complete, d := CheckCompleteness("spl", fixture.query); !complete {
				t.Fatalf("legal SPL source became incomplete: %+v", d)
			}
			if native := convertProven(Request{Source: "spl", Target: "spl", Query: fixture.query}); native.Status != "success" || native.Output != fixture.query {
				t.Fatalf("native source bytes changed: %+v", native)
			}
		})
	}
}

func TestKQLUnionScopeRetainsPossibleTypeAndCollisionDerivedColumns(t *testing.T) {
	// Kusto UNION outer can synthesize type suffixes and then add numeric
	// suffixes to avoid collisions. Unknown table column types do not prove
	// these candidate names absent, even when both branches project the bases.
	for _, query := range []string{
		`Events | project a | union (Other | project a | sort by a asc | take 1) | extend b=a_string`,
		`Events | project a,a_long | union (Other | project a,a_long | sort by a asc | take 1) | extend b=a_long1`,
		`Events | project a_string | union (Other | project a_string | sort by a_string asc | take 1) | extend b=a_string_string`,
		`Events | project a,a_long | union (Other | project a,a_long | sort by a asc | take 1) | union (Third | project a,a_long | sort by a asc | take 1) | extend b=a_long1`,
		`Events | project-away a_string | union (Other | project-away a_string) | extend b=a_string`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" || r.Status != "unsupported" || !r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "unsupported-semantics" {
			t.Fatalf("candidate-only UNION name lacks a faithful explicit mapping: %q: %+v", query, r)
		}
		if !strings.Contains(r.Diagnostics[0].Message, "UNION-derived column") || !strings.Contains(r.Diagnostics[0].Message, "schema mapping") {
			t.Fatalf("candidate-only column lost its precise mapping requirement: %+v", r)
		}
		for _, d := range r.Diagnostics {
			if d.Code == "invalid-source" {
				t.Fatalf("unknown UNION type/collision profile was treated as absent: %q: %+v", query, r)
			}
		}
		if complete, d := CheckCompleteness("kql", query); !complete {
			t.Fatalf("possible UNION-derived column was treated as absent: %q: %+v", query, d)
		}
		if native := convertProven(Request{Source: "kql", Target: "kql", Query: query}); native.Status != "success" || native.Output != query {
			t.Fatalf("possible UNION-derived source lost exact native preservation: %+v", native)
		}
	}
}

func TestKQLPartialScopePlansDoNotInventInvalidity(t *testing.T) {
	for _, query := range []string{
		`Events | project a | project-rename b=c`,
		`Events | project a | extend b=opaque_function(c)`,
		`Events | project a | extend c=tostring(a) | extend b=c`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("partial plan became executable: %+v", r)
		}
		for _, d := range r.Diagnostics {
			if d.Code == "invalid-source" {
				t.Fatalf("partial plan supplied no complete read proof: %+v", r)
			}
		}
	}
}
