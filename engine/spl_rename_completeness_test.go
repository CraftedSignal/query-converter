package converter

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

func TestSPLCommonRenameSourceCompletenessEvidence(t *testing.T) {
	const source = `search index=a | eval v="001" | union [search index=b | table code] | rename v AS w | where w=1 | table code`
	q := spl.AnalyzeQuery(source)
	complete, d := CheckCompleteness("spl", source)
	target := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	same := convertProven(Request{Source: "spl", Target: "spl", Query: source})
	evidence, _ := json.Marshal(map[string]any{"source": source, "native": q, "complete": complete, "diagnostics": d, "target": target, "same_native": same})
	t.Logf("RENAME_COMPLETENESS_EVIDENCE %s", evidence)
	if q == nil || len(q.Errors) != 0 || q.Dataflow == nil || !q.ExpressionIncomplete || q.Dataflow.Complete {
		t.Fatal("fixture no longer demonstrates the flat/native-lineage limitation")
	}
	expected := []string{`search index=a`, `eval v="001"`, `union [search index=b | table code]`, `rename v AS w`, `where w=1`, `table code`}
	if len(q.Dataflow.Stages) != len(expected) || len(q.Subsearches) != 1 {
		t.Fatal("original stage/branch coverage changed")
	}
	for i, s := range q.Dataflow.Stages {
		if strings.TrimSpace(s.Source) != expected[i] {
			t.Fatalf("original source extent %d=%q", i, s.Source)
		}
	}
	if len(q.Subsearches[0].Dataflow.Stages) != 2 || strings.TrimSpace(q.Subsearches[0].Dataflow.Stages[0].Source) != `search index=b` || strings.TrimSpace(q.Subsearches[0].Dataflow.Stages[1].Source) != `table code` {
		t.Fatal("original child extent changed")
	}
	if !complete || target.Status != "unsupported" || target.Output != "" || !target.Reportable {
		t.Fatalf("valid complete source was conflated with target profile: complete=%v target=%+v", complete, target)
	}
	if same.Status != "success" || same.Output != source || same.Reportable {
		t.Fatal("proved complete native source bytes lost")
	}
	raw, _ := json.Marshal(q)
	for _, damage := range []func(*spl.SemanticQuery){
		func(p *spl.SemanticQuery) { p.Errors = append(p.Errors, "original syntax error") },
		func(p *spl.SemanticQuery) {
			d := p.Dataflow.Diagnostics[0]
			d.Code = "unknown_semantics"
			p.Dataflow.Diagnostics = append(p.Dataflow.Diagnostics, d)
		},
		func(p *spl.SemanticQuery) {
			d := p.Dataflow.Diagnostics[0]
			d.StageID = "foreign"
			p.Dataflow.Diagnostics = append(p.Dataflow.Diagnostics, d)
		},
	} {
		var p spl.SemanticQuery
		_ = json.Unmarshal(raw, &p)
		damage(&p)
		before, _ := json.Marshal(&p)
		parsed := sourceFromSPLContext(context.Background(), &p)
		after, _ := json.Marshal(&p)
		if parsed.complete {
			t.Fatal("syntax/unknown/foreign diagnostic acquired completeness")
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("diagnostic control mutated native model")
		}
	}
	for _, bad := range []string{`search index=a | eval v="001" | union [search index=b | table code] | rename v AS w | where w=`, `search index=a | rename v AS w | where w=)`} {
		c, _ := CheckCompleteness("spl", bad)
		r := convertProven(Request{Source: "spl", Target: "kql", Query: bad})
		if c || r.Output != "" || r.Reportable {
			t.Fatalf("draft/error became reportable: %+v", r)
		}
	}
}
