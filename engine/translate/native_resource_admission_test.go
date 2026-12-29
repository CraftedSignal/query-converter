package translate

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func resourcePlan(text string, span plan.Span, lang string, carrier, syntaxFailure bool, nested bool) *plan.Query {
	resource := &plan.Opaque{Span: span, Lang: lang, Text: text[span.Start:span.End], Reason: plan.Resource, What: "native-expansion", Carrier: carrier, SyntaxFailure: syntaxFailure}
	root := &plan.Pipeline{Span: plan.Span{Start: 0, End: len(text)}, Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"T"}}}
	if nested {
		root.Stages = []plan.Stage{&plan.Join{Span: plan.Span{Start: 0, End: len(text)}, Right: &plan.Pipeline{Span: span, Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"U"}}, Stages: []plan.Stage{resource}}}}
	} else {
		root.Stages = []plan.Stage{resource}
	}
	return &plan.Query{Lang: plan.KQL, Text: text, Root: root}
}

func TestNativeResourceAdmissionUsesTypedReasonAtRootAndNestedSpan(t *testing.T) {
	text := "T | where x == 1 | join (U | where y == 2) on id"
	span := plan.Span{Start: 25, End: 37}
	for _, nested := range []bool{false, true} {
		q := resourcePlan(text, span, plan.KQL, false, false, nested)
		failure := Admit(q)
		if failure == nil || !failure.ResourceFailure() || failure.Reason != plan.Resource || failure.Span != span {
			t.Fatalf("nested=%t failure=%+v; want typed resource at exact byte span %+v", nested, failure, span)
		}
		out := TranslatePlan(q, plan.SPL, nil)
		if out.SourceFailure == nil || !out.SourceFailure.ResourceFailure() || out.Text != "" || len(out.Carried) != 0 || len(out.Places) != 0 {
			t.Fatalf("nested=%t outcome=%+v; resource must block target writing", nested, out)
		}
	}
}

func TestNativeResourceAdmissionExcludesCarrierAndForeignLanguageFacts(t *testing.T) {
	text := "T | where x == 1"
	span := plan.Span{Start: 4, End: len(text)}
	for _, tc := range []struct {
		name    string
		lang    string
		carrier bool
	}{
		{name: "carrier", lang: plan.KQL, carrier: true},
		{name: "foreign language", lang: plan.SPL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := resourcePlan(text, span, tc.lang, tc.carrier, false, false)
			if failure := Admit(q); failure != nil {
				t.Fatalf("excluded resource became a source failure: %+v", failure)
			}
		})
	}
}

func TestNativeResourceAdmissionDoesNotRequireSyntaxFailure(t *testing.T) {
	text := "T | where x == 1"
	span := plan.Span{Start: 4, End: len(text)}
	q := resourcePlan(text, span, plan.KQL, false, false, false)
	if failure := Admit(q); failure == nil {
		t.Fatal("typed resource without SyntaxFailure was not admitted")
	}
}

func TestExistingUnreadableAndReaderFailureAdmissionOwnership(t *testing.T) {
	text := "T | where x == 1"
	span := plan.Span{Start: 4, End: len(text)}
	for _, tc := range []struct {
		name          string
		reason        plan.Reason
		what          string
		syntaxFailure bool
		engineFailure bool
	}{
		{name: "syntax", reason: plan.Unreadable, syntaxFailure: true},
		{name: "reader failure", reason: plan.Unreadable, what: readerFailureWhat, engineFailure: true},
		{name: "reader coverage", reason: plan.Unreadable, what: readerCoverageWhat, engineFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := resourcePlan(text, span, plan.KQL, false, tc.syntaxFailure, false)
			opaque := q.Root.Stages[0].(*plan.Opaque)
			opaque.Reason, opaque.What = tc.reason, tc.what
			failure := Admit(q)
			if failure == nil || failure.Span != span || failure.EngineFailure() != tc.engineFailure || failure.ResourceFailure() {
				t.Fatalf("existing ownership changed: %+v", failure)
			}
		})
	}
}

func TestNativeResourceAdmissionPreservesFurtherStatementSpan(t *testing.T) {
	text := "T | where true\nU | where false"
	start := strings.Index(text, "U |")
	localSpan := plan.Span{Start: 0, End: len(text) - start}
	statement := &plan.Opaque{Span: plan.Span{Start: start, End: len(text)}, Lang: plan.KQL, What: plan.WhatStatement}
	q := &plan.Query{Lang: plan.KQL, Text: text,
		Blocks: []*plan.Opaque{statement},
		Root:   &plan.Pipeline{Span: plan.Span{Start: 0, End: start - 1}, Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"T"}}},
	}
	original := languages[plan.KQL]
	defer func() { languages[plan.KQL] = original }()
	languages[plan.KQL] = Language{Read: func(next string) *plan.Query {
		return resourcePlan(next, localSpan, plan.KQL, false, false, false)
	}}

	failure := Admit(q)
	want := plan.Span{Start: start + localSpan.Start, End: start + localSpan.End}
	if failure == nil || !failure.ResourceFailure() || failure.Span != want {
		t.Fatalf("further statement resource span=%+v; want %+v", failure, want)
	}
}
