package converter

import (
	"strings"
	"testing"
)

func TestSPLBooleanSourcePartitionsTranslateOwnedRows(t *testing.T) {
	// These outputs and bags are independently authored. Source data includes
	// duplicate matching rows and an unrelated physical index with matching data.
	data := map[string][]planRow{
		"alpha": {{"code": float64(1)}, {"code": float64(1)}, {"code": float64(2)}, {}},
		"beta":  {{"code": float64(1)}, {"code": float64(2)}, {"code": float64(2)}, {}},
		"other": {{"code": float64(1)}, {"code": float64(2)}},
	}
	for _, tc := range []struct {
		query, want string
		rows        []planRow
	}{
		{`(index=alpha code=1) OR (index=beta code=2) | table code`,
			`Source_1 | where code == 1 | union (Source_2 | where code == 2) | project code`,
			[]planRow{{"code": float64(1)}, {"code": float64(1)}, {"code": float64(2)}, {"code": float64(2)}}},
		{`(index=alpha OR index=beta) AND NOT index=beta code=1 | table code`,
			`Source | where code == 1 | project code`,
			[]planRow{{"code": float64(1)}, {"code": float64(1)}}},
		{`NOT (index!=alpha) code=1 | table code`,
			`Source | where code == 1 | project code`,
			[]planRow{{"code": float64(1)}, {"code": float64(1)}}},
		{`index=alpha NOT index=alpha | stats count AS n`,
			`Source | take 0 | summarize n=count()`,
			[]planRow{{"n": float64(0)}}},
		{`index=alpha index=beta | stats count AS n`,
			`Source | take 0 | summarize n=count()`,
			[]planRow{{"n": float64(0)}}},
		{`(index=alpha code=1) OR (index=beta code=2) | sort 0 +code | head 1 | table code`,
			`Source_1 | where code == 1 | union (Source_2 | where code == 2) | sort by code asc nulls last | take 1 | project code`,
			[]planRow{{"code": float64(1)}}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("finite source partition lost: %+v; want %q", r, tc.want)
			}
			mapped := map[string][]planRow{
				"Source": data["alpha"], "Source_1": data["alpha"], "Source_2": data["beta"],
				"Unrelated": data["other"],
			}
			assertPlanRows(t, runPlanOracle(t, parseWithTimeout("kql", r.Output), mapped), tc.rows)
			native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.query})
			if native.Status != "success" || native.Output != tc.query {
				t.Fatalf("native source bytes changed: %+v", native)
			}
		})
	}
}

func TestSPLBooleanSourcePartitionCannotInventUnmentionedSources(t *testing.T) {
	for _, query := range []string{
		`NOT index=alpha code=1 | table code`,
		`index!=alpha | table code`,
		`index=alpha OR code=1 | table code`,
		`index IN(alpha,*) code=1 | table code`,
		`(index=alpha code=1) OR (index=beta code=2) earliest=-1h | table code`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Output != "" || r.Status == "success" || r.Status == "warning" {
			t.Fatalf("unproved scope translated: %s: %+v", query, r)
		}
	}
}

func TestSPLBranchScopeProfileKeepsNativeCompleteness(t *testing.T) {
	for _, query := range []string{
		`(index=alpha code=1) OR code=2 | union [search index=gamma code=2] | table code`,
		`index=alpha code=1 | union [search index!=beta] | table code`,
		`index=alpha code=1 | union [search index=beta*] | table code`,
		`index!=alpha | union [search index=beta earliest=-1h] | table code`,
	} {
		t.Run(query, func(t *testing.T) {
			complete, diagnostics := CheckCompleteness("spl", query)
			if !complete {
				t.Fatalf("valid native source scope was relabeled as an unfinished draft: %+v", diagnostics)
			}
			native := convertProven(Request{Source: "spl", Target: "spl", Query: query})
			if native.Status != "success" || native.Output != query {
				t.Fatalf("complete native source bytes changed: %+v", native)
			}
			target := convertProven(Request{Source: "spl", Target: "kql", Query: query})
			if target.Status != "unsupported" || target.Output != "" || len(target.Diagnostics) != 1 || !strings.HasPrefix(target.Diagnostics[0].Message, "SPL source partition: ") {
				t.Fatalf("unproved finite scope needs its own capability diagnostic: %+v", target)
			}
		})
	}
}
