package converter

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

func nativeTestHasOpaque(exprs []plan.Expr) bool {
	found := false
	for _, expr := range exprs {
		plan.Walk(expr, func(expr plan.Expr) {
			if _, ok := expr.(*plan.OpaqueExpr); ok {
				found = true
			}
		})
	}
	return found
}

// Kusto scalar function bodies evaluate local declarations in order before
// evaluating the final expression. These expectations come from the Kusto
// user-defined-functions contract, independently of converter output.
func TestKQLNativeScalarFunctionPublicExpectations(t *testing.T) {
	cases := []struct {
		name, query, want string
	}{
		{
			name:  "ordered local threshold",
			query: `let IsPositive=(n:long){let threshold=0;n>threshold}; Events|where IsPositive(Score)`,
			want:  "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>0",
		},
		{
			name:  "chained local values",
			query: `let IsPositive=(n:long){let threshold=0;let adjusted=n+threshold;adjusted>threshold}; Events|where IsPositive(Score)`,
			want:  "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>0",
		},
		{
			name:  "literal default invocation",
			query: `let Above=(n:long,threshold:long=0){n>threshold}; Events|where Above(Score)`,
			want:  "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>0",
		},
		{
			name:  "existing simple function",
			query: `let Above=(n:long){n>0}; Events|where Above(Score)`,
			want:  "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Convert(Request{Source: "kql", Target: "spl", Query: tc.query})
			if got.Status != "success" || got.Fidelity != "exact" || got.Output != tc.want || got.Beside != "" {
				t.Fatalf("public conversion = %+v; want exact output %q", got, tc.want)
			}
		})
	}
}

func TestKQLNativeScalarFunctionBadArityHasNoOutput(t *testing.T) {
	queries := []string{
		`let Above=(n:long){n>0}; Events|where Above()`,
		`let Above=(n:long){n>0}; Events|where Above(Score,1)`,
		`let Outer=(n:long){let Inner=(x:long){x>0};Inner()}; Events|where Outer(Score)`,
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			q := translate.Read(plan.KQL, query)
			if q.Root == nil || q.Root.Source == nil || q.Root.Source.Kind != plan.SourceNone || len(q.Blocks) != 1 || len(q.Lets) != 0 || len(q.Notes) != 0 {
				t.Fatalf("invalid local arity was not represented atomically: %s", plan.Dump(q))
			}
			block := q.Blocks[0]
			if block.Reason != plan.InvalidSource || block.What != "native-function-arity" || block.Span != (plan.Span{Start: 0, End: len(query)}) || block.Text != query {
				t.Fatalf("invalid local arity block = %+v", block)
			}
			failure := translate.Admit(q)
			if failure == nil || !failure.InvalidSourceFailure() || failure.What != "native-function-arity" || failure.Span != block.Span {
				t.Fatalf("invalid local arity admission = %+v", failure)
			}
			for _, engines := range []Engines{Total, ProvenFirst, TotalOnly} {
				for _, target := range []string{plan.SPL, plan.KQL} {
					response, outcome := ConvertWith(Request{Source: plan.KQL, Target: target, Query: query}, engines)
					if response.Status != "error" || response.Output != "" || response.Beside != "" || response.Reportable || outcome == nil || outcome.SourceFailure == nil || !outcome.SourceFailure.InvalidSourceFailure() || outcome.SourceFailure.What != "native-function-arity" || outcome.Places != nil {
						t.Fatalf("invalid local arity escaped atomic admission with engines=%d target=%s: response=%+v outcome=%+v", engines, target, response, outcome)
					}
					if len(response.Diagnostics) != 1 || response.Diagnostics[0].Severity != "error" || response.Diagnostics[0].Code != "invalid-source" {
						t.Fatalf("invalid local arity diagnostic with engines=%d target=%s: %+v", engines, target, response.Diagnostics)
					}
				}
			}
		})
	}
}

func TestKQLNativeNestedArityFailureKeepsInvalidSourceOwner(t *testing.T) {
	queries := []string{
		`let H=(x:long){x}; let F=(x:long){let z=0; iff(true,H(),x)}; Events|extend v=F(Score)`,
		`let H=(x:long){x}; let F=(x:long){-H()}; Events|extend v=F(Score)`,
		`let H=(x:long){x}; let F=(x:long){case(true,H(),0)}; Events|extend v=F(Score)`,
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			q := translate.Read(plan.KQL, query)
			if q.Root == nil || q.Root.Source == nil || q.Root.Source.Kind != plan.SourceNone || len(q.Blocks) != 1 || len(q.Lets) != 0 || len(q.Notes) != 0 {
				t.Fatalf("nested invalid arity was not atomic: %s", plan.Dump(q))
			}
			block := q.Blocks[0]
			if block.Reason != plan.InvalidSource || block.What != "native-function-arity" || block.Span != (plan.Span{Start: 0, End: len(query)}) || block.Text != query {
				t.Fatalf("nested invalid arity block = %+v", block)
			}
			for _, engines := range []Engines{Total, ProvenFirst, TotalOnly} {
				for _, target := range []string{plan.SPL, plan.KQL} {
					response, outcome := ConvertWith(Request{Source: plan.KQL, Target: target, Query: query}, engines)
					if response.Status != "error" || response.Output != "" || response.Beside != "" || response.Reportable || outcome == nil || outcome.SourceFailure == nil || !outcome.SourceFailure.InvalidSourceFailure() || outcome.SourceFailure.What != "native-function-arity" || outcome.Places != nil {
						t.Fatalf("nested invalid arity escaped atomic admission with engines=%d target=%s: response=%+v outcome=%+v", engines, target, response, outcome)
					}
					if len(response.Diagnostics) != 1 || response.Diagnostics[0].Severity != "error" || response.Diagnostics[0].Code != "invalid-source" {
						t.Fatalf("nested invalid arity diagnostic with engines=%d target=%s: %+v", engines, target, response.Diagnostics)
					}
				}
			}
		})
	}
}

func TestKQLNativeCaseDefaultPreservesBooleanTruth(t *testing.T) {
	rows := []map[string]any{
		{"id": "negative", "Score": int64(-1)},
		{"id": "positive", "Score": int64(1)},
		{"id": "null", "Score": nil},
	}
	cases := []struct {
		name, predicate string
		kept            []string
	}{
		{name: "false default", predicate: `F(Score)==false`, kept: []string{"negative"}},
		{name: "true default", predicate: `F(Score)==true`, kept: []string{"positive"}},
		{name: "null default", predicate: `isnull(F(Score))`, kept: []string{"null"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query := `let F=(x:long){let p=x>0; case(false,true,p)}; Events|where ` + tc.predicate
			source := plan.InlineLets(translate.Read(plan.KQL, query)).Query
			filters := filterExprs(source)
			if len(source.Blocks) != 0 || nativeTestHasOpaque(filters) {
				t.Fatalf("CASE source lowering is incomplete: %s", plan.Dump(source))
			}
			if len(filters) != 1 {
				t.Fatalf("source plan has %d filters: %s", len(filters), plan.Dump(source))
			}
			if got := keptByPlan(filters, rows); !slices.Equal(got, tc.kept) {
				t.Fatalf("native CASE default keeps %v; want %v; source=%s", got, tc.kept, plan.Dump(source))
			}
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: query}, Total)
			if response.Status != "success" && response.Status != "warning" || outcome == nil || outcome.SourceFailure != nil || response.Output == "" {
				t.Fatalf("CASE conversion did not complete: response=%+v outcome=%+v", response, outcome)
			}
		})
	}
}

func TestKQLNativeQuotedIdentifierIdentity(t *testing.T) {
	queries := []string{
		`let F=(x:long){let y=['x']; y}; Events|where F(Score)>0`,
		`let ['F']=(x:long){x}; Events|where ['F'](Score)>0`,
		`let F=(['x']:long){x}; Events|where F(Score)>0`,
		`let F=(x:long){let ['H']=(y:long){y}; ['H'](x)}; Events|where F(Score)>0`,
	}
	rows := []map[string]any{
		{"id": "negative", "Score": int64(-1)},
		{"id": "zero", "Score": int64(0)},
		{"id": "null", "Score": nil},
		{"id": "positive", "Score": int64(1)},
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			source := plan.InlineLets(translate.Read(plan.KQL, query)).Query
			filters := filterExprs(source)
			if len(source.Blocks) != 0 || nativeTestHasOpaque(filters) {
				t.Fatalf("quoted identifier source lowering is incomplete: %s", plan.Dump(source))
			}
			if len(filters) != 1 {
				t.Fatalf("quoted identifier source has %d filters: %s", len(filters), plan.Dump(source))
			}
			if got := keptByPlan(filters, rows); !slices.Equal(got, []string{"positive"}) {
				t.Fatalf("quoted identifier source keeps %v; want [positive]; source=%s", got, plan.Dump(source))
			}
			reads := exprReads(filters)
			if !slices.Equal(reads, []string{"Score"}) {
				t.Fatalf("quoted identifier reads = %v; want only Score", reads)
			}
			for _, forbidden := range []string{"['x']", "['F']", "['H']"} {
				if strings.Contains(plan.Dump(source), forbidden) {
					t.Fatalf("quoted source spelling became an identifier: %q in %s", forbidden, plan.Dump(source))
				}
			}
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: query}, Total)
			if response.Status != "success" && response.Status != "warning" || outcome == nil || outcome.SourceFailure != nil || response.Output == "" {
				t.Fatalf("quoted identifier conversion did not complete: response=%+v outcome=%+v", response, outcome)
			}
		})
	}
}

func TestKQLNativeCompactBodyIdentityControls(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"compact", `let F=(x:long){x}; Events|extend v=F(Score)`},
		{"spaced", `let F=(x:long){ x }; Events|extend v=F(Score)`},
		{"quoted-formal-compact", `let F=(['x']:long){x}; Events|extend v=F(Score)`},
		{"quoted-formal-spaced", `let F=(['x']:long){ ['x'] }; Events|extend v=F(Score)`},
	}
	rows := []map[string]any{
		{"id": "negative", "Score": int64(-1)},
		{"id": "zero", "Score": int64(0)},
		{"id": "positive", "Score": int64(1)},
		{"id": "null", "Score": nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := plan.InlineLets(translate.Read(plan.KQL, tc.query)).Query
			if len(source.Blocks) != 0 || source.Root == nil || source.Root.Source == nil || source.Root.Source.Kind != plan.SourceNamed || source.Root.Source.Names[0] != "Events" {
				t.Fatalf("identity source lowering introduced a non-Events source: %s", plan.Dump(source))
			}
			var valueExpr plan.Expr
			for _, stage := range source.Root.Stages {
				if extend, ok := stage.(*plan.Extend); ok {
					for _, set := range extend.Sets {
						if set.Name == "v" {
							valueExpr = set.Value
						}
					}
				}
			}
			if valueExpr == nil || nativeTestHasOpaque([]plan.Expr{valueExpr}) {
				t.Fatalf("identity value is not closed: %s", plan.Dump(source))
			}
			if got := exprReads([]plan.Expr{valueExpr}); !slices.Equal(got, []string{"Score"}) {
				t.Fatalf("identity reads = %v; want [Score]", got)
			}
			for _, row := range rows {
				got := evalMode(valueExpr, row, true)
				want := row["Score"]
				if want == nil {
					if !got.unknown {
						t.Fatalf("identity row %s = %#v; want null", row["id"], got.v)
					}
					continue
				}
				if got.unknown || !reflect.DeepEqual(got.v, want) {
					t.Fatalf("identity row %s = %#v (unknown=%v); want %#v", row["id"], got.v, got.unknown, want)
				}
			}
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: tc.query}, Total)
			if response.Status != "success" && response.Status != "warning" || outcome == nil || outcome.SourceFailure != nil || response.Output == "" {
				t.Fatalf("identity conversion did not complete: response=%+v outcome=%+v", response, outcome)
			}
		})
	}
}

func TestKQLNativeCompactBodyPlaceholderNoninterference(t *testing.T) {
	cases := []struct {
		name, query string
		carried     int
	}{
		{"standalone-placeholder", `Events|extend v={x}`, 2},
		{"placeholder-inside-body-expression", `let F=(x:long){x+{x}}; Events|extend v=F(Score)`, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: tc.query}, Total)
			if response.Status != "error" || response.Output != "" || outcome == nil || outcome.SourceFailure != nil || len(outcome.Carried) != tc.carried {
				t.Fatalf("placeholder outcome changed: response=%+v outcome=%+v", response, outcome)
			}
			if strings.Contains(plan.Dump(translate.Read(plan.KQL, tc.query)), "$x") {
				t.Fatalf("placeholder token became field x: %s", plan.Dump(translate.Read(plan.KQL, tc.query)))
			}
		})
	}
}

func TestKQLNativeScalarFunctionNestedCallIntoDirectBody(t *testing.T) {
	const query = `let Normalize=(s:string){strcat(s,"!")}; let Check=(s:string){let cleaned=Normalize(s);cleaned=="abc!"}; Events|where Check(Name)`
	const want = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| where Name . \"!\" = \"abc!\""
	got := Convert(Request{Source: "kql", Target: "spl", Query: query})
	if got.Status != "success" || got.Fidelity != "exact" || got.Output != want || got.Beside != "" {
		t.Fatalf("nested direct-body call conversion = %+v; want exact output %q", got, want)
	}
}

// TestKQLNativeScalarRepairControls checks the independently authored IR shape
// and finite row expectations from repair-oracles-v3 against the returned
// source plan and target readback.
func TestKQLNativeScalarRepairControls(t *testing.T) {
	cases := []struct {
		name, query, expectedIR string
		rows                    []map[string]any
		kept                    []string
	}{
		{
			name:       "membership keeps operator and right side",
			query:      `let F=(b:bool){let unused=0;b in (false)}; Events|where F(Flag)`,
			expectedIR: "(in $Flag [false])",
			rows: []map[string]any{
				{"id": "true", "Flag": true}, {"id": "false", "Flag": false},
				{"id": "explicit-null", "Flag": nil}, {"id": "omitted-cell"},
			},
			kept: []string{"false"},
		},
		{
			name:       "nested capture survives same-spelling formal",
			query:      `let Use=(n:long){let captured=n;let Add=(n:long){captured+n};Add(2)}; Events|where Use(Score)>5`,
			expectedIR: "(gt (+ $Score 2) 5)",
			rows: []map[string]any{
				{"id": "four", "Score": int64(4)}, {"id": "five", "Score": int64(5)}, {"id": "six", "Score": int64(6)},
				{"id": "null", "Score": nil}, {"id": "omitted"},
			},
			kept: []string{"four", "five", "six"},
		},
		{
			name:       "inequality retains KQL null rules",
			query:      `let NotZero=(n:long){let zero=0;n!=zero}; Events|where NotZero(Score)`,
			expectedIR: "(not (eq $Score 0))",
			rows: []map[string]any{
				{"id": "zero", "Score": int64(0)}, {"id": "positive", "Score": int64(1)},
				{"id": "null", "Score": nil}, {"id": "missing"},
			},
			kept: []string{"positive", "null", "missing"},
		},
		{
			name:       "string inequality retains empty-string rule",
			query:      `let NonEmpty=(s:string){let empty="";s!=empty}; Events|where NonEmpty(Tag)`,
			expectedIR: "(not (isempty $Tag))",
			rows:       []map[string]any{{"id": "empty", "Tag": ""}, {"id": "text", "Tag": "x"}},
			kept:       []string{"text"},
		},
		{
			name:       "boolean argument retains false condition through negation",
			query:      `let Neg=(b:bool){let flag=b;not(flag)}; Events|where Neg(Score>0 and Flag)`,
			expectedIR: "(or (not! (gt $Score 0)) (not! $Flag))",
			rows: []map[string]any{
				{"id": "negative-true", "Score": int64(-1), "Flag": true}, {"id": "negative-null", "Score": int64(-1), "Flag": nil},
				{"id": "negative-missing", "Score": int64(-1)}, {"id": "positive-false", "Score": int64(1), "Flag": false},
				{"id": "positive-true", "Score": int64(1), "Flag": true},
			},
			kept: []string{"negative-true", "negative-null", "negative-missing", "positive-false"},
		},
		{
			name:       "legal prior functions capture outer binding despite inner shadow",
			query:      `let threshold=1; let Inc=(x:long){x+1}; let Add=(x:long){x+threshold}; let F=(n:long){let threshold=10;let a=Inc(n);let b=Add(a);b>1}; Events|where F(Score)`,
			expectedIR: "(gt (+ (+ $Score 1) 1) 1)",
			rows: []map[string]any{
				{"id": "negative-one", "Score": int64(-1)}, {"id": "zero", "Score": int64(0)}, {"id": "one", "Score": int64(1)},
				{"id": "two", "Score": int64(2)}, {"id": "null", "Score": nil},
			},
			kept: []string{"zero", "one", "two"},
		},
		{
			name:       "builtin abs wins over same-case local function",
			query:      `let abs=(x:long){let extra=100;x+extra}; let F=(n:long){let z=0;abs(n)}; Events|where F(Score)>1`,
			expectedIR: "(gt abs($Score) 1)",
			rows: []map[string]any{
				{"id": "minus-two", "Score": int64(-2)}, {"id": "minus-one", "Score": int64(-1)},
				{"id": "zero", "Score": int64(0)}, {"id": "one", "Score": int64(1)},
				{"id": "two", "Score": int64(2)}, {"id": "null", "Score": nil},
			},
			kept: []string{"minus-two", "two"},
		},
		{
			name:       "quoted lowercase abs still resolves to builtin",
			query:      `let abs=(x:long){let extra=100;x+extra}; let F=(n:long){let z=0;['abs'](n)}; Events|where F(Score)>1`,
			expectedIR: "(gt abs($Score) 1)",
			rows: []map[string]any{
				{"id": "minus-two", "Score": int64(-2)}, {"id": "minus-one", "Score": int64(-1)},
				{"id": "zero", "Score": int64(0)}, {"id": "one", "Score": int64(1)},
				{"id": "two", "Score": int64(2)}, {"id": "null", "Score": nil},
			},
			kept: []string{"minus-two", "two"},
		},
		{
			name:       "uppercase ABS remains an exact-case local function",
			query:      `let ABS=(x:long){let extra=100;x+extra}; let F=(n:long){let z=0;ABS(n)}; Events|where F(Score)>1`,
			expectedIR: "(gt (+ $Score 100) 1)",
			rows: []map[string]any{
				{"id": "minus-two", "Score": int64(-2)}, {"id": "minus-one", "Score": int64(-1)},
				{"id": "zero", "Score": int64(0)}, {"id": "one", "Score": int64(1)},
				{"id": "two", "Score": int64(2)}, {"id": "null", "Score": nil},
			},
			kept: []string{"minus-two", "minus-one", "zero", "one", "two"},
		},
		{
			name:       "nested type owns zero identity fact",
			query:      `let F=(n:long){let G=(n:real){n+0};G(n)}; Events|where F(Score)>0`,
			expectedIR: "(gt (+ $Score 0) 0)",
			rows: []map[string]any{
				{"id": "negative", "Score": int64(-1)}, {"id": "zero", "Score": int64(0)},
				{"id": "positive", "Score": int64(1)}, {"id": "null", "Score": nil}, {"id": "omitted"},
			},
			kept: []string{"positive"},
		},
		{
			name:       "zero-parameter declaration remains a function",
			query:      `let One=(){1}; Events|where One()>0`,
			expectedIR: "(gt 1 0)",
			rows:       []map[string]any{{"id": "only"}},
			kept:       []string{"only"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sourcePlan := plan.InlineLets(translate.Read(plan.KQL, tc.query)).Query
			sourceFilters := filterExprs(sourcePlan)
			if len(sourceFilters) != 1 {
				t.Fatalf("source plan has %d filters: %s", len(sourceFilters), plan.Dump(sourcePlan))
			}
			assertNoOpaqueOrIdentity(t, sourcePlan, sourceFilters)
			got := sourceFilters[0]
			if gotIR := plan.DumpExpr(got); gotIR != tc.expectedIR {
				t.Fatalf("expanded native condition = %s; independently authored oracle requires %s", gotIR, tc.expectedIR)
			}
			if kept := keptByPlan(sourceFilters, tc.rows); !slices.Equal(kept, tc.kept) {
				t.Fatalf("native source plan keeps %v; independent finite oracle expects %v", kept, tc.kept)
			}
			if tc.name == "nested capture survives same-spelling formal" {
				queryOffset := strings.LastIndex(tc.query, "Score")
				if queryOffset < 0 {
					t.Fatal("test source lost the authored Score occurrence")
				}
				found := false
				plan.Walk(got, func(expr plan.Expr) {
					if field, ok := expr.(*plan.Field); ok && field.Name == "Score" {
						found = true
						if field.Span != (plan.Span{Start: queryOffset, End: queryOffset + len("Score")}) {
							t.Errorf("expanded Score field span = %+v, want authored use [%d,%d)", field.Span, queryOffset, queryOffset+len("Score"))
						}
					}
				})
				if !found {
					t.Fatal("expanded filter lost the authored Score field")
				}
			}
			response, outcome := ConvertWith(Request{Source: "kql", Target: "spl", Query: tc.query}, Total)
			complete := response.Status == "success" && response.Fidelity == "exact" || response.Status == "warning" && response.Fidelity == "notes"
			if !complete || response.Output == "" || response.Beside != "" || outcome == nil || outcome.SourceFailure != nil {
				t.Fatalf("native conversion did not produce a complete public result: response=%+v outcome=%+v", response, outcome)
			}
			target := translate.Read(plan.SPL, response.Output)
			targetFilters := filterExprs(target)
			if len(targetFilters) == 0 {
				t.Fatalf("read-back SPL has no filter: %s", plan.Dump(target))
			}
			assertNoOpaqueOrIdentity(t, target, targetFilters)
			targetRows := tc.rows
			if tc.name == "membership keeps operator and right side" || tc.name == "boolean argument retains false condition through negation" {
				targetRows = splTypedBoolRows(tc.rows)
			}
			if kept := keptByPlan(targetFilters, targetRows); !slices.Equal(kept, tc.kept) {
				t.Fatalf("read-back SPL keeps %v; independent finite oracle expects %v", kept, tc.kept)
			}
		})
	}
}

// TestKQLNativeScalarRepairFailureControls pins the public failure boundary
// without inventing diagnostic codes for semantic arity/default refusals.
func TestKQLNativeScalarRepairFailureControls(t *testing.T) {
	for _, query := range []string{
		`let F=(b:bool=false in (true)){b==false}; Events|where F()`,
		`let F=(n:long=1[0]){n>0}; Events|where F()`,
		`let F=(n:long=1+2){n>0}; Events|where F()`,
		`let F=(n:long){n>0}; Events|where F()`,
		`let F=(n:long){n>0}; Events|where F(Score,1)`,
		`let abs=(x:long,y:long){strcat(tostring(x),tostring(y))}; let F=(n:long){let z=0;abs(n,2)}; Events|where F(Score)>1`,
	} {
		t.Run(query, func(t *testing.T) {
			response, outcome := ConvertWith(Request{Source: "kql", Target: "spl", Query: query}, Total)
			if response.Status != "error" || response.Output != "" || response.Beside != "" || outcome == nil || outcome.Places != nil {
				t.Fatalf("refused native call leaked a public result: response=%+v outcome=%+v", response, outcome)
			}
		})
	}
	// A complete literal default remains valid; only nonliteral default
	// expressions are refused.
	valid, _ := ConvertWith(Request{Source: "kql", Target: "spl", Query: `let F=(n:long=4){n>=4}; Events|where F()`}, Total)
	if valid.Status != "success" || valid.Output == "" {
		t.Fatalf("literal default was refused: %+v", valid)
	}

	malformed, malformedOutcome := ConvertWith(Request{Source: "kql", Target: "spl", Query: `let Check=(n:long){let x=;n>x}; Events|where Check(Score)`}, Total)
	if malformed.Status != "error" || malformed.Output != "" || malformed.Beside != "" || malformed.Reportable || malformedOutcome == nil || malformedOutcome.SourceFailure == nil || malformedOutcome.SourceFailure.Reason != plan.Unreadable || malformedOutcome.Places != nil {
		t.Fatalf("malformed native source lost its unreadable-source owner: response=%+v outcome=%+v", malformed, malformedOutcome)
	}

	unsupported, unsupportedOutcome := ConvertWith(Request{Source: "kql", Target: "spl", Query: `let HasMany=(T:(x:long)){let threshold=1; T|where x>threshold}; HasMany((range x from 1 to 3 step 1))`}, Total)
	if unsupported.Status != "error" || unsupported.Output != "" || unsupported.Beside != "" || unsupportedOutcome == nil || unsupportedOutcome.Places != nil {
		t.Fatalf("valid explicitly excluded tabular native source acquired a public result: response=%+v outcome=%+v", unsupported, unsupportedOutcome)
	}
}

func TestKQLAbsWrongArityIsAtomicInvalidSource(t *testing.T) {
	const query = `let abs=(x:long,y:long){strcat(tostring(x),tostring(y))}; let F=(n:long){let z=0;abs(n,2)}; Events|where F(Score)>1`

	q := translate.Read(plan.KQL, query)
	if q.Root == nil || q.Root.Source == nil || q.Root.Source.Kind != plan.SourceNone || len(q.Blocks) != 1 || len(q.Lets) != 0 || len(q.Notes) != 0 {
		t.Fatalf("invalid builtin arity was not represented as one atomic source block: %s", plan.Dump(q))
	}
	block := q.Blocks[0]
	if block.Reason != plan.InvalidSource || block.What != "native-builtin-arity" || block.Span != (plan.Span{Start: 0, End: len(query)}) || block.Text != query {
		t.Fatalf("invalid builtin arity block = %+v", block)
	}
	failure := translate.Admit(q)
	if failure == nil || !failure.InvalidSourceFailure() || failure.What != "native-builtin-arity" || failure.Span != block.Span {
		t.Fatalf("invalid builtin arity admission = %+v", failure)
	}

	for _, engines := range []Engines{Total, ProvenFirst, TotalOnly} {
		for _, target := range []string{plan.SPL, plan.KQL} {
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: target, Query: query}, engines)
			if response.Status != "error" || response.Output != "" || response.Beside != "" || response.Reportable || outcome == nil || outcome.SourceFailure == nil || !outcome.SourceFailure.InvalidSourceFailure() || outcome.SourceFailure.What != "native-builtin-arity" || outcome.Places != nil {
				t.Fatalf("invalid builtin arity escaped atomic admission with engines=%d target=%s: response=%+v outcome=%+v", engines, target, response, outcome)
			}
			if len(response.Diagnostics) != 1 || response.Diagnostics[0].Severity != "error" || response.Diagnostics[0].Code != "invalid-source" {
				t.Fatalf("invalid builtin arity diagnostic with engines=%d target=%s: %+v", engines, target, response.Diagnostics)
			}
		}
	}
}

func TestKQLNativeDefinitionOnlyUseDoesNotConsumeDependency(t *testing.T) {
	query := `let F=(n:long){let zero=0;n>zero}; let NeverUsed=(x:long){F(x)}; Events|where Score>1`
	inlined := plan.InlineLets(translate.Read(plan.KQL, query))
	var names []string
	for _, let := range inlined.Unused {
		names = append(names, let.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"F", "NeverUsed"}) {
		t.Fatalf("unreachable definition dependency was consumed: unused=%v plan=%s", names, plan.Dump(inlined.Query))
	}
}
