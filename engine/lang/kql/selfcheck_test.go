package kql_test

import (
	"slices"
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

// time order, are not the end of the rows of another language.
func TestLatestByTimeIsNotATail(t *testing.T) {
	for _, query := range []string{
		`T | top 5 by TimeGenerated desc | sort by TimeGenerated asc`,
		`T | extend TimeGenerated = x | top 5 by TimeGenerated desc | sort by TimeGenerated asc`,
	} {
		text := translate.Translate(plan.KQL, plan.SPL, query, nil).Text
		if strings.Contains(text, "tail ") || !strings.Contains(text, "head 5") && !strings.Contains(text, "sort 5 -") {
			t.Errorf("%s\n%s", query, text)
		}
	}
}

// A step kept as text does not lose the rest of the query.
func TestDedupAfterACarriedStep(t *testing.T) {
	for _, query := range []string{
		`index=a | sort 0 t | streamstats window=5 count by k | dedup 2 h`,
		`index=a | sort 0 t | streamstats current=f last(x) as p | dedup 2 h`,
		`index=a | sort 0 t | streamstats window=5 count by k | streamstats current=f last(x) as p by k`,
	} {
		out := translate.Translate(plan.SPL, plan.KQL, query, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "NOT TRANSLATED") || !strings.Contains(out.Text, "sort by") {
			t.Errorf("%s: self-check %q\n%s", query, out.SelfCheck, out.Text)
		}
	}
}

// A dedup keeps the order of the rows it leaves.
func TestSecondDedupKeepsTheOrder(t *testing.T) {
	const query = `index=a | sort 0 t | dedup 2 h | dedup 2 u`
	out := translate.Translate(plan.SPL, plan.KQL, query, nil)
	if out.SelfCheck != "" || !strings.Contains(out.Text, "(sort by _row2 asc | take 2)") {
		t.Errorf("%s: self-check %q\n%s", query, out.SelfCheck, out.Text)
	}
}

// Kusto's take has no order of its own.
func TestFirstSequences(t *testing.T) {
	const sequence = `sequence by user.name [process where a == 1] [file where b == 2]`
	for pipe, want := range map[string][]string{
		"head 2": {"| mv-apply seq_event = seq_events on (summarize seq_time = max(todatetime(seq_event.TimeGenerated)))", "| top 2 by seq_time asc"},
		"tail 2": {"| top 2 by seq_time desc", "| sort by seq_time asc"},
	} {
		out := translate.Translate(plan.EQL, plan.KQL, sequence+" | "+pipe, nil)
		for _, part := range append(want, "| project-away seq_time") {
			if !strings.Contains(out.Text, part) {
				t.Errorf("%s: want %q in\n%s", pipe, part, out.Text)
			}
		}
		if strings.Contains(out.Text, "take 2") || out.SelfCheck != "" || out.Agreement != translate.Same {
			t.Errorf("%s: self-check %q, agreement %q\n%s\n%s", pipe, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		if !slices.ContainsFunc(out.Notes, func(n plan.Note) bool {
			return n.Code == "assumed-definition" && strings.Contains(n.Message, "last event")
		}) {
			t.Errorf("%s: no note on the order of sequences: %v", pipe, out.Notes)
		}
	}
}
