package kql_test

import (
	"fmt"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Kusto counts top-level elements, including null and nested values; a
// non-array yields null. Both spellings have the same documented definition.
// https://learn.microsoft.com/en-us/azure/data-explorer/kusto/query/arraylengthfunction
// Pin these results before lowering to SPL, whose multivalue representation
// cannot preserve empty, null, Boolean and nested array members in general.
func TestArrayLengthLiteralCardinality(t *testing.T) {
	const source = "source named [Events] origin source kql \"Events\"\n"
	const native = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval n="
	for _, name := range []string{"array_length", "arraylength"} {
		for _, c := range []struct{ argument, reading, value string }{
			{`dynamic([1, 2, 3, "four"])`, "4", "4"},
			{`dynamic([])`, "0", "0"},
			{`dynamic([null, "x"])`, "2", "2"},
			{`dynamic([[], null, true, {"x": 1}])`, "4", "4"},
			{`pack_array(true, false)`, "2", "2"},
			{`dynamic(null)`, "null", "null()"},
			{`dynamic(7)`, "null", "null()"},
			{`dynamic("x")`, "null", "null()"},
			{`dynamic({"x": 1})`, "null", "null()"},
			{`dynamic(true)`, "null", "null()"},
		} {
			query := fmt.Sprintf("Events | extend n = %s(%s)", name, c.argument)
			t.Run(query, func(t *testing.T) {
				q := kql.Read(query)
				wantPlan := "kql\n" + source + "extend n=" + c.reading + "\n"
				if got := plan.Dump(q); got != wantPlan {
					t.Errorf("plan:\n%s\nwant:\n%s", got, wantPlan)
				}
				if err := plan.Coverage(q); err != nil {
					t.Fatalf("source accounting: %v", err)
				}
				before := plan.Dump(q)
				written := spl.Write(plan.InlineLets(q).Query)
				if written.Text != native+c.value {
					t.Errorf("native SPL:\n%s\nwant:\n%s", written.Text, native+c.value)
				}
				if got := plan.Dump(q); got != before {
					t.Errorf("native writing mutated the source plan:\n%s", got)
				}
				if literal, ok := q.Root.Stages[0].(*plan.Extend).Sets[0].Value.(*plan.Lit); ok && (literal.Span.Start != len("Events | extend n = ") || literal.Span.End != len(query)) {
					t.Errorf("literal lost the full source call span: %+v", literal.Span)
				}
				response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
				if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" {
					t.Fatalf("unchecked or different result: %+v", outcome)
				}
				if response.Output != native+c.value || response.Status != "success" || response.Fidelity != "exact" {
					t.Errorf("response: %+v\nwant success/exact and output:\n%s", response, native+c.value)
				}
				if len(response.Carried) != 1 || response.Carried[0].Language != plan.KQL || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Text != "Events" || response.Carried[0].Start != 0 || response.Carried[0].End != len("Events") || response.Carried[0].Lossy {
					t.Errorf("carried parts: %+v, want only the original data source", response.Carried)
				}
			})
		}
	}
}

func TestArrayLengthAliasField(t *testing.T) {
	const query = `Events | extend n = arraylength(values)`
	const output = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval n=mvcount(values)"
	response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
	if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Output != output || response.Status != "success" || response.Fidelity != "exact" {
		t.Errorf("response: %+v\noutcome: %+v\nwant success/exact and output:\n%s", response, outcome, output)
	}
	if len(response.Carried) != 1 || response.Carried[0].Text != "Events" || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Lossy {
		t.Errorf("carried parts: %+v, want only the original data source", response.Carried)
	}
}

func TestArrayLengthAliasScalarBinding(t *testing.T) {
	query := `let n = arraylength(dynamic(["one", "two"])); Events | extend count = n`
	q := kql.Read(query)
	const want = "kql\nlet n = 2\nsource named [Events] origin source kql \"Events\"\nextend count=$n\n"
	if got := plan.Dump(q); got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}
	if err := plan.Coverage(q); err != nil {
		t.Fatalf("source accounting: %v", err)
	}
	response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
	const output = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval count=2"
	if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Output != output || response.Status != "success" || response.Fidelity != "exact" {
		t.Errorf("response: %+v\noutcome: %+v\nwant success/exact and output:\n%s", response, outcome, output)
	}
	if len(response.Carried) != 1 || response.Carried[0].Text != "Events" || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Lossy {
		t.Errorf("carried parts: %+v, want only the original data source", response.Carried)
	}
}

// Substitution must expose the same documented literal cardinality as writing
// the argument at the call site. Pin the source values before adding the
// post-substitution normalizer; round-trip equality alone can miss SPL's
// distinction between JSON text and a native multivalue field.
func TestArrayLengthBoundLiteralCardinality(t *testing.T) {
	const native = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval n="
	for _, name := range []string{"array_length", "arraylength"} {
		for _, c := range []struct{ value, reading, output string }{
			{`[]`, "0", "0"},
			{`[null]`, "1", "1"},
			{`[null, "x"]`, "2", "2"},
			{`[[1, 2], 3]`, "2", "2"},
			{`[[], null, true, {"x": 1}]`, "4", "4"},
			{`{"x": [1, null]}`, "null", "null()"},
			{`"x"`, "null", "null()"},
			{`7`, "null", "null()"},
			{`null`, "null", "null()"},
		} {
			query := fmt.Sprintf("let v = dynamic(%s); Events | extend n = %s(v)", c.value, name)
			t.Run(query, func(t *testing.T) {
				q := kql.Read(query)
				if err := plan.Coverage(q); err != nil {
					t.Fatalf("source accounting: %v", err)
				}
				before := plan.Dump(q)
				in := plan.InlineLets(q)
				wantPlan := "kql\nsource named [Events] origin source kql \"Events\"\nextend n=" + c.reading + "\n"
				if got := plan.Dump(in.Query); got != wantPlan || len(in.Unused) != 0 {
					t.Errorf("inlined plan:\n%s\nunused:%+v\nwant:\n%s", got, in.Unused, wantPlan)
				}
				if got := plan.Dump(q); got != before {
					t.Errorf("substitution mutated the reader's plan:\n%s", got)
				}
				response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
				if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Output != native+c.output || response.Status != "success" || response.Fidelity != "exact" || len(response.Notes) != 0 {
					t.Errorf("response: %+v\noutcome: %+v\nwant success/exact and output:\n%s", response, outcome, native+c.output)
				}
				if len(response.Carried) != 1 || response.Carried[0].Text != "Events" || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Lossy {
					t.Errorf("carried parts: %+v, want only the original data source", response.Carried)
				}
			})
		}
	}
}

func TestArrayLengthSubstitutionChains(t *testing.T) {
	const native = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| eval n=2"
	for _, query := range []string{
		`let v = dynamic([null, []]); let selected = v; Events | extend n = arraylength(selected)`,
		`let size = (values: dynamic) { arraylength(values) }; Events | extend n = size(dynamic([null, []]))`,
		`let size = (values: dynamic) { array_length(pack_array(arraylength(values), "x")) }; Events | extend n = size(dynamic([null, []]))`,
	} {
		t.Run(query, func(t *testing.T) {
			response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
			if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Output != native || response.Status != "success" || response.Fidelity != "exact" || len(response.Notes) != 0 {
				t.Errorf("response: %+v\noutcome: %+v\nwant success/exact and output:\n%s", response, outcome, native)
			}
			if len(response.Carried) != 1 || response.Carried[0].Text != "Events" || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Lossy {
				t.Errorf("carried parts: %+v, want only the original data source", response.Carried)
			}
		})
	}
}

func TestArrayLengthPreservesRuntimeAndFunctionRoles(t *testing.T) {
	for _, name := range []string{"array_length", "arraylength"} {
		for _, argument := range []string{`values`, `pack_array(*)`, `pack_array(values)`, `pack_array(Unknown())`} {
			query := fmt.Sprintf("Events | extend n = %s(%s)", name, argument)
			t.Run(query, func(t *testing.T) {
				q := kql.Read(query)
				extend, ok := q.Root.Stages[0].(*plan.Extend)
				if !ok || len(extend.Sets) != 1 {
					t.Fatalf("expected one assignment: %s", plan.Dump(q))
				}
				call, ok := extend.Sets[0].Value.(*plan.Call)
				if !ok || call.Fn != plan.FnArrayLen {
					t.Errorf("runtime-dependent call was folded: %#v", extend.Sets[0].Value)
				}
				if err := plan.Coverage(q); err != nil {
					t.Errorf("source accounting: %v", err)
				}
			})
		}
	}
	for _, query := range []string{
		`Events | extend n = arraylength()`,
		`Events | extend n = arraylength(values, other)`,
	} {
		q := kql.Read(query)
		extend, ok := q.Root.Stages[0].(*plan.Extend)
		if !ok || len(extend.Sets) != 1 {
			t.Fatalf("%s: expected one assignment", query)
		}
		call, ok := extend.Sets[0].Value.(*plan.Call)
		if !ok || call.Fn != "" || call.Native != "arraylength" {
			t.Errorf("%s: invalid arity or local declaration became a built-in: %#v", query, extend.Sets[0].Value)
		}
	}
	// The default builtin keeps function-position precedence over a local
	// declaration. Its independently specified empty-array cardinality is 0.
	{
		q := kql.Read(`let arraylength = (v: dynamic) { 17 }; Events | extend n = arraylength(dynamic([]))`)
		if len(q.Root.Stages) != 1 {
			t.Fatalf("builtin arraylength lost its assignment: %s", plan.Dump(q))
		}
		extend, ok := q.Root.Stages[0].(*plan.Extend)
		if !ok || len(extend.Sets) != 1 {
			t.Fatalf("builtin arraylength lost its assignment: %s", plan.Dump(q))
		}
		lit, ok := extend.Sets[0].Value.(*plan.Lit)
		if !ok || lit.Kind != plan.Int || lit.Text != "0" {
			t.Fatalf("builtin arraylength of [] = %#v; want integer 0", extend.Sets[0].Value)
		}
	}
	q := kql.Read(`Events | extend n = Arraylength(dynamic([]))`)
	value := q.Root.Stages[0].(*plan.Extend).Sets[0].Value
	if opaque, ok := value.(*plan.OpaqueExpr); !ok || opaque.Reason != plan.External {
		t.Errorf("saved function became a built-in: %#v", value)
	}
	// SPL's mvcount has its own native multivalue semantics. KQL's literal
	// cardinality normalization must not apply to a native SPL source.
	q = plan.InlineLets(spl.Read(`search index=events | eval n=mvcount(json_array())`)).Query
	value = q.Root.Stages[0].(*plan.Extend).Sets[0].Value
	if call, ok := value.(*plan.Call); !ok || call.Fn != plan.FnArrayLen {
		t.Errorf("native SPL cardinality was folded: %#v", value)
	}
}
