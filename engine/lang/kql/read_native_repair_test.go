package kql

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"

	native "github.com/craftedsignal/kql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestNativeCompactBodyTokenShapeControls(t *testing.T) {
	const source = "// π\nlet F=(x:long){x}; Events|extend v=F(Score)"
	r, functions := nativeTxnTestReader(t, source, nil)
	fn := functions["F"]
	if fn == nil || fn.syntaxBody == nil {
		t.Fatal("native function snapshot missing")
	}
	token, ok := nativeCompactBodyToken(fn.syntaxBody)
	if !ok || token == nil || token.token != native.KQLParserCLIENT_PARAMETER || token.text != "{x}" {
		t.Fatalf("compact identity body carrier = (%#v, %v)", token, ok)
	}
	start := strings.Index(source, "{x}")
	if token.span != (plan.Span{Start: start, End: start + len("{x}")}) {
		t.Fatalf("compact token byte span = %+v; want %d:%d", token.span, start, start+len("{x}"))
	}
	if got := (plan.Span{Start: token.span.Start + 1, End: token.span.End - 1}); got != (plan.Span{Start: start + 1, End: start + 2}) {
		t.Fatalf("compact identifier interior span = %+v", got)
	}
	outside := &nativeSyntax{token: native.KQLParserCLIENT_PARAMETER, text: "{x}", span: token.span}
	if _, ok := nativeCompactBodyToken(outside); ok {
		t.Fatal("standalone client-parameter terminal matched compact function body")
	}
	bad := &nativeSyntax{rule: native.KQLParserRULE_functionBody, kids: []*nativeSyntax{token, {token: native.KQLParserSEMICOLON}}}
	if _, ok := nativeCompactBodyToken(bad); ok {
		t.Fatal("function body with extra syntax matched compact body carrier")
	}
	if r == nil {
		t.Fatal("test reader missing")
	}
}

func TestNativeCompactBodyLoweringControl(t *testing.T) {
	const source = `let F=(x:long){x}; Events|extend v=F(Score)`
	r, functions := nativeTxnTestReader(t, source, nil)
	fn := functions["F"]
	if fn == nil || !fn.requiresNative {
		t.Fatalf("compact function not routed through native lowering: %#v", fn)
	}
	out, err := r.instantiateNativeFunction(fn, []node{value(&plan.Field{Span: plan.Span{Start: 34, End: 39}, Name: "Score"})}, plan.Span{Start: 34, End: 43}, 0)
	if err != nil {
		t.Fatalf("lower compact identity body: %v (rule=%d span=%+v)", err, r.nativeLowerFailureRule, r.nativeLowerFailureSpan)
	}
	field, ok := out.node.v.(*plan.Field)
	if !ok || field.Name != "Score" {
		t.Fatalf("compact identity body result = %#v", out.node.v)
	}
}

func TestNativeScalarFormalIdentityRoutingControls(t *testing.T) {
	cases := []struct {
		name, source string
		routed       bool
	}{
		{"normal-formal", `let F=(x:long){ x }; Events|extend v=F(Score)`, true},
		{"quoted-formal", `let F=(['x']:long){ ['x'] }; Events|extend v=F(Score)`, true},
		{"compact-remains-routed", `let F=(x:long){x}; Events|extend v=F(Score)`, true},
		{"nonformal", `let F=(x:long){ y }; Events|extend v=F(Score)`, false},
		{"case-mismatch", `let F=(x:long){ ['X'] }; Events|extend v=F(Score)`, false},
		{"numeric-literal", `let F=(x:long){ 1 }; Events|extend v=F(Score)`, false},
		{"boolean-literal", `let F=(x:bool){ true }; Events|extend v=F(Score)`, false},
		{"call", `let F=(x:string){ tolower(x) }; Events|extend v=F(Name)`, false},
		{"arithmetic", `let F=(x:long){ x+1 }; Events|extend v=F(Score)`, false},
		{"duplicate-formal", `let F=(x:long,x:long){ x }; Events|extend v=F(Score,Other)`, false},
		{"unsupported-header", `let F=(T:table){ x }; Events|extend v=F(Events)`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, functions := nativeTxnTestReader(t, tc.source, nil)
			fn := functions["F"]
			if fn == nil {
				t.Fatal("native function snapshot missing")
			}
			if fn.requiresNative != tc.routed {
				t.Errorf("requiresNative = %v, want %v (supported=%v invalidDefault=%v params=%+v formals=%+v)", fn.requiresNative, tc.routed, !fn.unsupported, fn.invalidDefault, fn.params, fn.formals)
			}
		})
	}
}

func TestNativeScalarFormalIdentityAccountingSchedule(t *testing.T) {
	// The fixed setup is three enclosing rule visits, the identifier wrapper,
	// and its terminal candidate. Each formal candidate visit costs one.
	const fixedSetup = 5
	fn := nativeAccountingIdentityFunction("aaaaaaaa", []string{"aaaaaaaa", "aaaaaaab"})
	budget := newNativeBudget(context.Background(), nativeLimits{Nodes: 10, Slots: 10, Bytes: 100, Work: 200, Depth: 10})
	routed, err := nativeScalarFormalIdentity(fn, budget)
	if err != nil || !routed {
		t.Fatalf("fully admitted identity = (%v, %v), want (true, nil)", routed, err)
	}
	// Each formal gets name consistency17 + type consistency9 + body match17.
	wantWork := fixedSetup + 2 + 2*43
	if budget.used.Work != wantWork {
		t.Fatalf("identity classifier work = %d, want fixed5 + two candidate visits + 2*43 = %d", budget.used.Work, wantWork)
	}

	// This cap admits the second candidate, name, and type checks, then refuses
	// before its body-name equality.
	fn = nativeAccountingIdentityFunction("aaaaaaaa", []string{"aaaaaaaa", "aaaaaaab"})
	budget = newNativeBudget(context.Background(), nativeLimits{Nodes: 10, Slots: 10, Bytes: 100, Work: 76, Depth: 10})
	routed, err = nativeScalarFormalIdentity(fn, budget)
	if routed || !errors.Is(err, errNativeResource) {
		t.Fatalf("second-body comparison refusal = (%v, %v), want (false, native resource)", routed, err)
	}
	if budget.used.Work != 76 || budget.rejected.Work != 17 {
		t.Fatalf("refusal boundary work used=%d rejected=%+v; want used76 and rejected17", budget.used.Work, budget.rejected)
	}

	// A name-consistency mismatch short-circuits type and body comparisons.
	fn = nativeAccountingIdentityFunction("aaaaaaaa", []string{"aaaaaaaa"})
	fn.params[0].Name = "bbbbbbbb"
	budget = newNativeBudget(context.Background(), nativeLimits{Nodes: 10, Slots: 10, Bytes: 100, Work: 100, Depth: 10})
	routed, err = nativeScalarFormalIdentity(fn, budget)
	if routed || err != nil {
		t.Fatalf("consistency mismatch = (%v, %v), want (false, nil)", routed, err)
	}
	if budget.used.Work != fixedSetup+1+17 {
		t.Fatalf("mismatch work = %d, want fixed5 + candidate1 + name consistency17", budget.used.Work)
	}
}

func TestNativeScalarFormalIdentityRejectedShapeVisitsAreCharged(t *testing.T) {
	fn := nativeAccountingIdentityFunction("aaaaaaaa", []string{"aaaaaaaa"})
	fn.syntaxBody = &nativeSyntax{rule: native.KQLParserRULE_tabularExpression, kids: []*nativeSyntax{
		{rule: native.KQLParserRULE_tabularSource},
	}}
	budget := newNativeBudget(context.Background(), nativeLimits{Nodes: 10, Slots: 10, Bytes: 100, Work: 10, Depth: 10})
	routed, err := nativeScalarFormalIdentity(fn, budget)
	if routed || err != nil {
		t.Fatalf("rejected wrapper shape = (%v, %v), want (false, nil)", routed, err)
	}
	if budget.used.Work != 2 {
		t.Fatalf("rejected two-wrapper shape work = %d, want 2 visits", budget.used.Work)
	}
}

func nativeAccountingIdentityFunction(bodyName string, formalNames []string) *nativeFunction {
	identifier := &nativeSyntax{rule: native.KQLParserRULE_identifier, kids: []*nativeSyntax{{token: native.KQLParserIDENTIFIER, text: bodyName}}}
	body := &nativeSyntax{rule: native.KQLParserRULE_tabularExpression, kids: []*nativeSyntax{
		{rule: native.KQLParserRULE_tabularSource, kids: []*nativeSyntax{
			{rule: native.KQLParserRULE_tableName, kids: []*nativeSyntax{identifier}},
		}},
	}}
	fn := &nativeFunction{syntaxBody: body}
	for _, name := range formalNames {
		fn.params = append(fn.params, plan.Param{Name: name, Type: "long"})
		fn.formals = append(fn.formals, nativeFormal{name: name, typeName: "long"})
	}
	return fn
}

func nativeTxnTestReader(t *testing.T, source string, hooks *nativeHooks) (*reader, map[string]*nativeFunction) {
	t.Helper()
	ctx := context.Background()
	q := &plan.Query{Lang: plan.KQL, Text: source, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}}}
	r := &reader{
		q: q, ctx: ctx, nativeHooks: hooks,
		lets: map[string]*plan.Let{}, nativeFuncs: map[string]*nativeFunction{}, nativeArities: map[string]*nativeFunction{},
		nativeBySpan: map[plan.Span]*nativeFunction{}, nativeLocalFuncs: map[string]*nativeFunction{},
		nativeBudget: newNativeBudget(ctx, nativeLimits{Nodes: nativeNodeLimit, Slots: nativeSlotLimit, Bytes: len(source), Work: nativeWorkLimit, Depth: maxDepth}),
	}
	found, err := collectNativeFunctions(ctx, source, 0, r)
	if err != nil {
		t.Fatalf("collect native fixture: %v", err)
	}
	spans := make([]plan.Span, 0, len(found))
	for span := range found {
		spans = append(spans, span)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
	byName := make(map[string]*nativeFunction, len(found))
	for _, span := range spans {
		fn := found[span]
		decl := &plan.Let{Name: fn.name, Span: fn.span, Params: append([]plan.Param(nil), fn.params...), Opaque: &plan.Opaque{Span: fn.span, Lang: plan.KQL, Text: source[fn.span.Start:fn.span.End], Reason: plan.NotMapped, What: "let"}}
		fn.declaration = decl
		fn.captured = r.nativeFrame
		r.nativeFrame = r.nativeFrame.extend(&nativeBinding{id: fn.id, kind: nativeFunctionBinding, name: fn.name, function: fn, captured: fn.captured})
		r.nativeFuncs[fn.name], r.nativeArities[fn.name], r.nativeBySpan[span] = fn, fn, fn
		r.lets[fn.name] = decl
		r.q.Lets = append(r.q.Lets, decl)
		byName[fn.name] = fn
	}
	return r, byName
}

func nativeTxnTestArgs() []node {
	return []node{
		value(&plan.Field{Span: plan.Span{Start: 0, End: 1}, Name: "A"}),
		value(&plan.Field{Span: plan.Span{Start: 2, End: 3}, Name: "B"}),
	}
}

func nativeTxnQuery(suffix string) string {
	return `let H=(a:datetime,b:datetime){let d=datetime_diff("day",a,b);d}; ` + suffix
}

func TestNativeBudgetReserveIsAtomicAndDepthIsPeak(t *testing.T) {
	budget := newNativeBudget(context.Background(), nativeLimits{Nodes: 2, Slots: 4, Bytes: 8, Work: 8, Depth: 4})
	if err := budget.Reserve(plan.NativeCost{Nodes: 2, Slots: 4, Bytes: 8, Work: 8, Depth: 3}); err != nil {
		t.Fatalf("initial reservation failed: %v", err)
	}
	before := budget.used
	if err := budget.Reserve(plan.NativeCost{Nodes: 1, Work: 1, Depth: 4}); !errors.Is(err, errNativeResource) {
		t.Fatalf("over-budget reservation error = %v, want native resource", err)
	}
	if budget.used != before {
		t.Fatalf("rejected reservation changed cumulative usage: before=%+v after=%+v", before, budget.used)
	}
	if err := budget.Reserve(plan.NativeCost{Depth: 4}); err != nil {
		t.Fatalf("depth should track a peak, not cumulative usage: %v", err)
	}
	if budget.used.Depth != 4 {
		t.Fatalf("peak depth = %d, want 4", budget.used.Depth)
	}
	if err := budget.Reserve(plan.NativeCost{Depth: 5}); !errors.Is(err, errNativeResource) {
		t.Fatalf("over-depth reservation error = %v, want native resource", err)
	}
}

func TestNativeBudgetChecksCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	budget := newNativeBudget(ctx, nativeLimits{Nodes: 2, Slots: 4, Bytes: 8, Work: 8, Depth: 4})
	cancel()
	if err := budget.Check(); !errors.Is(err, errNativeResource) {
		t.Fatalf("cancelled native context error = %v, want native resource", err)
	}
}

func TestNativeExpansionFailureDiscardsStagedNotesAndPlan(t *testing.T) {
	const query = `let F=(n:long){let x=datetime_diff("day", now(), now());n>x}; let G=(n:long){let y=0;n>y}; Events|where F(Score) and G(Score)`
	injected := errNativeResource
	seenStagedNote := false
	got := readContext(context.Background(), query, &nativeHooks{afterExpansion: func(index int, notes []plan.Note) error {
		for _, note := range notes {
			if note.Code == "assumed-definition" {
				seenStagedNote = true
			}
		}
		if index == 2 {
			return injected
		}
		return nil
	}})
	if !seenStagedNote {
		t.Fatal("injected later expansion failure occurred before observing F's staged datetime_diff note")
	}
	if got == nil || len(got.Notes) != 0 || got.Root == nil || got.Root.Source == nil || got.Root.Source.Kind != plan.SourceNone {
		t.Fatalf("failed native transaction leaked partial plan or notes: %+v", got)
	}
	if len(got.Blocks) != 1 || got.Blocks[0].Reason != plan.Resource || got.Blocks[0].What != "native-expansion" {
		t.Fatalf("resource failure response = %+v, want one typed native resource block", got.Blocks)
	}
}

func TestNativeTransactionDiscardsLateUnsupportedChild(t *testing.T) {
	const source = `let H=(a:datetime,b:datetime){let d=datetime_diff("day",a,b);d}; let F=(a:datetime,b:datetime){let x=H(a,b);pack_array(x,dynamic({}))};`
	noteCount := 0
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{onStagedNativeNote: func(note plan.Note) {
		if note.Code == "assumed-definition" {
			noteCount++
		}
	}})
	prior := plan.Notef(plan.Span{Start: 0, End: 1}, "prior", "prior note")
	r.q.Notes = []plan.Note{prior}
	beforeQuery := r.q
	beforeOpaque := fns["F"].declaration.Opaque
	got := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs())
	if noteCount == 0 {
		t.Fatal("late unsupported child ran before datetime_diff staged its note")
	}
	if !nativeExpansionFailed(got) || r.q != beforeQuery || !slices.Equal(r.q.Notes, []plan.Note{prior}) {
		t.Fatalf("late unsupported expansion leaked state: result=%+v query=%p notes=%+v", got, r.q, r.q.Notes)
	}
	if len(fns["F"].dependencies) != 0 || fns["F"].declaration.Expanded || fns["H"].declaration.Expanded || fns["F"].declaration.Opaque != beforeOpaque || r.nativeExpansionCount != 0 || r.nativeExpanded {
		t.Fatalf("late unsupported expansion published dependency/consumption: F=%+v H=%+v count=%d expanded=%v", fns["F"].dependencies, fns["F"].declaration, r.nativeExpansionCount, r.nativeExpanded)
	}
}

func TestNativeTransactionSecondRootFailurePreservesFirstCommit(t *testing.T) {
	const source = `let H=(a:datetime,b:datetime){let d=datetime_diff("day",a,b);d}; let F=(a:datetime,b:datetime){let x=H(a,b);x}; let G=(a:datetime,b:datetime){let y=H(a,b);y};`
	injected := errNativeResource
	var hookViews [][]plan.Note
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{afterExpansion: func(index int, notes []plan.Note) error {
		hookViews = append(hookViews, notes)
		if index == 1 && len(notes) > 0 {
			notes[0].Message = "hook mutation must not alias query notes"
		}
		if index == 2 {
			return injected
		}
		return nil
	}})
	beforeQuery := r.q
	first := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs())
	if nativeExpansionFailed(first) || !r.nativeExpanded || r.nativeExpansionCount != 1 {
		t.Fatalf("first native root did not commit: result=%+v count=%d expanded=%v", first, r.nativeExpansionCount, r.nativeExpanded)
	}
	priorNotes := append([]plan.Note(nil), r.q.Notes...)
	if len(priorNotes) != 1 || priorNotes[0].Code != "assumed-definition" || fns["F"].dependencies[fns["H"]] != true || !fns["F"].declaration.Expanded || !fns["H"].declaration.Expanded {
		t.Fatalf("first root publication is incomplete: notes=%+v F.deps=%v F=%+v H=%+v", priorNotes, fns["F"].dependencies, fns["F"].declaration, fns["H"].declaration)
	}
	usedBeforeSecond := r.nativeBudget.used
	second := r.expandNativeFunction(fns["G"].span, fns["G"], nativeTxnTestArgs())
	if !nativeExpansionFailed(second) || r.q != beforeQuery || !slices.Equal(r.q.Notes, priorNotes) {
		t.Fatalf("second rejected root changed query state: result=%+v query=%p notes=%+v", second, r.q, r.q.Notes)
	}
	if fns["G"].dependencies[fns["H"]] || fns["G"].declaration.Expanded || fns["H"].declaration.Opaque != nil || r.nativeExpansionCount != 1 || !r.nativeExpanded {
		t.Fatalf("second rejected root published state: G.deps=%v G=%+v H=%+v count=%d expanded=%v", fns["G"].dependencies, fns["G"].declaration, fns["H"].declaration, r.nativeExpansionCount, r.nativeExpanded)
	}
	if r.nativeBudget.used.Nodes < usedBeforeSecond.Nodes || r.nativeBudget.used.Slots < usedBeforeSecond.Slots || r.nativeBudget.used.Work < usedBeforeSecond.Work {
		t.Fatalf("failed transaction refunded cumulative budget: before=%+v after=%+v", usedBeforeSecond, r.nativeBudget.used)
	}
	if len(hookViews) != 2 || len(hookViews[1]) != 2 || hookViews[1][0].Message != priorNotes[0].Message || hookViews[1][1].Code != "assumed-definition" {
		t.Fatalf("hook did not receive an owned combined note view: %+v", hookViews)
	}
}

func TestNativeTransactionPreparationRefusalDoesNotPartiallyCommit(t *testing.T) {
	const source = `let H=(a:datetime,b:datetime){let d=datetime_diff("day",a,b);d}; let F=(a:datetime,b:datetime){let x=H(a,b);x};`
	var r *reader
	var closedUsed plan.NativeCost
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{afterClosedAdmission: func() {
		closedUsed = r.nativeBudget.used
		used := r.nativeBudget.used
		r.nativeBudget.limit = nativeLimits{Nodes: used.Nodes, Slots: used.Slots, Bytes: used.Bytes, Work: used.Work, Depth: used.Depth}
	}})
	beforeQuery := r.q
	beforeOpaque := fns["F"].declaration.Opaque
	got := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs())
	if !nativeExpansionFailed(got) || r.q != beforeQuery || len(r.q.Notes) != 0 || closedUsed == (plan.NativeCost{}) {
		t.Fatalf("preparation refusal did not fail atomically: result=%+v query=%p notes=%+v closed=%+v", got, r.q, r.q.Notes, closedUsed)
	}
	if len(fns["F"].dependencies) != 0 || fns["F"].declaration.Expanded || fns["H"].declaration.Expanded || fns["F"].declaration.Opaque != beforeOpaque || r.nativeExpansionCount != 0 || r.nativeExpanded {
		t.Fatalf("preparation refusal partially committed: F.deps=%v F=%+v H=%+v count=%d expanded=%v", fns["F"].dependencies, fns["F"].declaration, fns["H"].declaration, r.nativeExpansionCount, r.nativeExpanded)
	}
	if r.nativeBudget.used != closedUsed {
		t.Fatalf("preparation refusal refunded or overran budget: closed=%+v used=%+v", closedUsed, r.nativeBudget.used)
	}
}
