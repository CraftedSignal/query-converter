package kql_test

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// What is written from another language reads back to a plan that is written
// the same way again.
func TestTranslationsAreFixedPoints(t *testing.T) {
	for _, query := range []string{
		`not event.action == event.action`,
		`sequence [process where not user.name == user.name] [file where file.name != "a"]`,
		`any where not file.path[3] == dns.question.name[2] | tail 172 | unique_count dns.question.name`,
		`process where not source.ip[1] == destination.ip[2] | unique_count source.ip`,
	} {
		out := translate.Translate(plan.EQL, plan.KQL, query, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s\n%s", query, out.SelfCheck, out.Text)
		}
		if strings.Contains(out.Text, "isnotnull(") {
			t.Errorf("%s: a test that isnotempty implies:\n%s", query, out.Text)
		}
	}
}

// A member can be missing where its column is not: the rows a negated ordering
// keeps are those without the member.
func TestNegatedMemberKeepsMissing(t *testing.T) {
	q := &plan.Query{Lang: plan.SPL, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{
		&plan.Filter{Cond: &plan.Not{X: &plan.Cmp{Op: plan.Lt, L: &plan.Index{X: plan.F("a"), Key: &plan.Lit{Kind: plan.Int, Text: "1"}}, R: &plan.Lit{Kind: plan.Int, Text: "5"}}}},
	}}}
	text := translate.Write(plan.KQL, q).Text
	if !strings.Contains(text, "isempty(a[1])") && !strings.Contains(text, "isempty((a)[1])") {
		t.Errorf("want the member tested, got %s", text)
	}
}

// The block that numbers the rows is read back after steps that are folded
// only once the pipeline is whole (an aggregation per row).
func TestDedupAfterFoldedStepsReadsBack(t *testing.T) {
	const query = `index=dns | rare limit=20 query_type by src_ip | where count < 5`
	if out := translate.Translate(plan.SPL, plan.KQL, query, nil); out.SelfCheck != "" {
		t.Errorf("self-check %s", out.SelfCheck)
	}
}
