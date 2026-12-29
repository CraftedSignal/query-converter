package converter

import (
	"context"
	"testing"
)

func TestComputedPipelineUsesTypedExpressions(t *testing.T) {
	for _, fixture := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | where x > 0 | extend name="x" | extend adjusted=x*2+1, label=strcat("id-", name) | project adjusted,label | where adjusted > 3`, `search index=YOUR_INDEX | where x > 0 | eval name="x" | eval adjusted=((x * 2) + 1) | eval label=("id-" . name) | table adjusted label | where adjusted > 3`},
		{"spl", "kql", `search index=a | eval y=x+1, z=y*2 | rename z AS total | table y total | where total>4`, `Source | extend y=(x + 1) | extend z=(y * 2) | project-away total | project-rename total=z | project y, total | where total > 4`},
		{"kql", "spl", `T | project user=name, score=x+1 | project-rename adjusted=score`, `search index=YOUR_INDEX | eval user=name | eval score=(x + 1) | table user score | rename score AS adjusted`},
		{"kql", "spl", `T | extend a=1,b=a+1 | project a,b`, `search index=YOUR_INDEX | eval b=(a + 1) | eval a=1 | table a b`},
		{"spl", "kql", `search index=a | eval name="X" | eval name=lower(name), size=len(name) | table name size`, `Source | extend name="X" | extend name=tolower(name) | extend size=strlen(name) | project name, size`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
			if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
				t.Fatalf("typed computed pipeline: %+v; want %q", r, fixture.want)
			}
		})
	}
}

func TestAggregationRetainsAliasesGroupsAndHaving(t *testing.T) {
	for _, fixture := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | where x > 0 and y > 0 | summarize n=count(), total=sum(x), mean=avg(y), lo=min(z), hi=max(z) by host | where n > 2 | sort by n desc, host asc`, `search index=YOUR_INDEX | where (x > 0 AND y > 0) | eval __qc_group_null_1=if(isnull(host), 1, 0), __qc_group_key_1=coalesce(host, "") | stats count AS n sum(x) AS total avg(y) AS mean min(z) AS lo max(z) AS hi by __qc_group_null_1, __qc_group_key_1 | eval total=coalesce(total, 0) | eval host=if(__qc_group_null_1 == 1, null(), __qc_group_key_1) | fields - __qc_group_null_1 __qc_group_key_1 | where n > 2 | sort 0 +n, -host | reverse`},
		{"spl", "kql", `search index=a | stats count AS n sum(x) AS total by host | where n>2 | table host n total`, `Source | where isnotnull(host) | summarize n=count(), total=iff(countif(isnotnull(x)) == 0, real(null), sum(x)) by host | where n > 2 | project host, n, total`},
		{"kql", "spl", `T | summarize count() | where count_ > 1`, `search index=YOUR_INDEX | stats count AS count_ | where count_ > 1`},
		{"spl", "kql", `search index=a | stats count | where count>1`, `Source | summarize count=count() | where count > 1`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
			if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
				t.Fatalf("aggregate pipeline: %+v; want %q", r, fixture.want)
			}
		})
	}
}

func TestTypedPlanNeverPassesOpaqueExpressionText(t *testing.T) {
	for _, fixture := range []struct{ source, query string }{
		{"kql", `T | extend x=unknown_function(y) | where x==1`},
		{"spl", `search index=a | eval x=unknown_function(y) | where x=1`},
		{"kql", `T | extend a=b,b=a | project a,b`},
	} {
		target := "spl"
		if fixture.source == "spl" {
			target = "kql"
		}
		r := convertProven(Request{Source: fixture.source, Target: target, Query: fixture.query})
		if r.Output != "" {
			t.Fatalf("opaque computation passed through: %s: %+v", fixture.query, r)
		}
	}
}

func TestStreamingUnionRetainsBranchLocalPipelines(t *testing.T) {
	for _, fixture := range []struct{ source, target, query, want string }{
		{"kql", "spl", `union T1,T1 | where x==1`, `search index=YOUR_INDEX | union [ search index=YOUR_INDEX ] | where x = 1`},
		{"kql", "spl", `T1 | union T2 | union T3 | where x==1`, `search index=YOUR_INDEX_1 | union [ search index=YOUR_INDEX_2 ] | union [ search index=YOUR_INDEX_3 ] | where x = 1`},
		{"kql", "spl", `union (T1 | where x==1 | extend y=x+1),(T2 | where x==2 | extend y=x*2) | where y>2`, `search index=YOUR_INDEX_1 | where x = 1 | eval y=(x + 1) | union [ search index=YOUR_INDEX_2 | where x = 2 | eval y=(x * 2) ] | where y > 2`},
		{"kql", "spl", `T1 | where x==1 | union (T2 | where x==2) | where y==3`, `search index=YOUR_INDEX_1 | where x = 1 | union [ search index=YOUR_INDEX_2 | where x = 2 ] | where y = 3`},
		{"spl", "kql", `| union [search index=a | where x=1] [search index=b | where x=2] | where y=3`, `Source_1 | where x == 1 | union (Source_2 | where x == 2) | where y == 3`},
		{"spl", "kql", `search index=a | eval y=x+1 | union [search index=b | where x=2 | eval y=x*2] | where y>2`, `Source_1 | extend y=(x + 1) | union (Source_2 | where x == 2 | extend y=(x * 2)) | where y > 2`},
	} {
		t.Run(fixture.query, func(t *testing.T) {
			r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
			if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
				t.Fatalf("branch scope lost: %+v; want %q", r, fixture.want)
			}
			if complete, d := CheckCompleteness(fixture.source, fixture.query); !complete {
				t.Fatalf("reconstructed source not complete: %+v", d)
			}
		})
	}
}

func TestSumDefaultsAreExplicitInTarget(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | summarize total=sum(x)`, `search index=YOUR_INDEX | stats sum(x) AS total | eval total=coalesce(total, 0)`},
		{"spl", "kql", `search index=a | stats sum(x) AS total`, `Source | summarize total=iff(countif(isnotnull(x)) == 0, real(null), sum(x))`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("sum default changed: %+v; want %q", r, f.want)
		}
	}
}

func TestBoundedJoinPreservesMultiplicityKeysAndFields(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T1 | project key,a | join kind=inner (T2 | sort by record_id asc | take 7 | project key,b) on key | where a==b`, `search index=YOUR_INDEX_1 | table key a | join type=inner max=0 key [ search index=YOUR_INDEX_2 | sort 0 -record_id | reverse | head 7 | table key b | eval key1=key ] | where a = b`},
		{"spl", "kql", `search index=a | table key a | join type=inner max=0 key [search index=b | sort 0 record_id | head 7 | table key b] | where a=b`, `Source_1 | project key, a | join kind=inner (Source_2 | sort by record_id asc nulls last | take 7 | project key, b) on key | project-away key1 | where a == b`},
		{"kql", "spl", `T1 | project key,a | join kind=leftouter (T2 | sort by record_id asc | take 7 | project key,b) on key`, `search index=YOUR_INDEX_1 | table key a | join type=left max=0 key [ search index=YOUR_INDEX_2 | sort 0 -record_id | reverse | head 7 | table key b | eval key1=key ]`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Status != "warning" || r.Output != f.want || r.Reportable {
				t.Fatalf("join fields/multiplicity changed: %+v; want %q", r, f.want)
			}
		})
	}
}

func TestNullableAverageAndEmptyAveragePolicy(t *testing.T) {
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=a | stats avg(x) AS mean by host`})
	want := `Source | where isnotnull(host) | summarize mean=iff(countif(isnotnull(x)) == 0, real(null), avg(x)) by host`
	if r.Status != "warning" || r.Output != want {
		t.Fatalf("nullable average changed: %+v; want %q", r, want)
	}
	r = convertProven(Request{Source: "kql", Target: "spl", Query: `T | summarize mean=avg(x)`})
	if r.Output != "" || r.Status != "unsupported" {
		t.Fatalf("KQL NaN default silently replaced with target null: %+v", r)
	}
}

func TestComputedNumericOutputUsesNativeSPLDecimals(t *testing.T) {
	r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | extend y=1e3+x | project y`})
	if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | eval y=(1000 + x) | table y` {
		t.Fatalf("scalar exponent policy: %+v", r)
	}
	r = convertProven(Request{Source: "kql", Target: "spl", Query: `T | extend y=1e999999999 | project y`})
	if r.Status != "error" || r.Output != "" || r.Reportable || len(r.Diagnostics) == 0 || r.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("scalar numeric resource limit lost: %+v", r)
	}
	r = convertProven(Request{Source: "spl", Target: "kql", Query: `search index=a | eval y=1e3+x | table y`})
	if r.Output != "" {
		t.Fatalf("opaque source exponent guessed as numeric: %+v", r)
	}
}

func TestBoundedAppendRetainsIndependentResultPipeline(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T1 | where x==1 | union (T2 | sort by record_id asc | take 7 | project x) | where x>0`, `search index=YOUR_INDEX_1 | where x = 1 | append [ search index=YOUR_INDEX_2 | sort 0 -record_id | reverse | head 7 | table x ] | where x > 0`},
		{"spl", "kql", `search index=a | where x=1 | append [search index=b | sort 0 record_id | head 7 | table x] | where x>0`, `Source_1 | where x == 1 | union (Source_2 | sort by record_id asc nulls last | take 7 | project x) | where x > 0`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Status != "warning" || r.Output != f.want || r.Reportable {
			t.Fatalf("bounded append changed: %+v; want %q", r, f.want)
		}
	}
}

func TestNestedPlanSharesCancellationAndNativeResourcePolicy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, language := range []string{"kql", "spl"} {
		p := parseSource(ctx, language, map[string]string{"kql": `union (T1 | where x==1),(T2 | where x==2)`, "spl": `| union [search index=a | where x=1] [search index=b | where x=2]`}[language])
		if p.complete || !p.resource {
			t.Fatalf("%s plan ignored shared cancellation: %+v", language, p)
		}
	}
}
