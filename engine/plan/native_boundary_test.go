package plan

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type nativeBoundaryGate struct {
	reserveErr error
	checkErr   error
	reserves   []NativeCost
	checks     int
}

type nativeNthReservationGate struct {
	costs  []NativeCost
	failAt int
	fail   error
}

func (g *nativeNthReservationGate) Reserve(c NativeCost) error {
	g.costs = append(g.costs, c)
	if g.failAt > 0 && len(g.costs) == g.failAt {
		return g.fail
	}
	return nil
}

func (*nativeNthReservationGate) Check() error { return nil }

type nativeNthCheckGate struct {
	checks int
	failAt int
	fail   error
}

func (*nativeNthCheckGate) Reserve(NativeCost) error { return nil }
func (g *nativeNthCheckGate) Check() error {
	g.checks++
	if g.failAt > 0 && g.checks == g.failAt {
		return g.fail
	}
	return nil
}

func (g *nativeBoundaryGate) Reserve(c NativeCost) error {
	g.reserves = append(g.reserves, c)
	return g.reserveErr
}

func (g *nativeBoundaryGate) Check() error {
	g.checks++
	return g.checkErr
}

func TestInlineLetsPreservesClosedNativeFieldAcrossCopy(t *testing.T) {
	// NoLet means the source reader closed Limit as a row field. The same-name
	// declaration is not a use and follows ordinary unused-binding behavior.
	closed := &Field{Name: "Limit", NoLet: true}
	q := &Query{
		Lang: KQL,
		Lets: []*Let{{Name: "Limit", Value: &Lit{Kind: Int, Text: "7"}}},
		Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
			&Filter{Cond: &Cmp{Op: Gt, L: F("Score"), R: closed}},
		}},
	}
	copied := Copy(q)
	got := InlineLets(copied)
	cmp := got.Query.Root.Stages[0].(*Filter).Cond.(*Cmp)
	field, ok := cmp.R.(*Field)
	if !ok || field.Name != "Limit" || !field.NoLet {
		t.Fatalf("closed field after copy/inlining = %#v; want NoLet field Limit", cmp.R)
	}
	if dump, want := Dump(got.Query), "kql\nsource named [Events]\nfilter (gt $Score $Limit)\n"; dump != want {
		t.Fatalf("closed field output:\n got %s\nwant %s", dump, want)
	}
	if len(got.Unused) != 1 || got.Unused[0].Name != "Limit" || DumpExpr(got.Unused[0].Value) != "7" {
		t.Fatalf("closed field unused declarations = %#v; want unused Limit = 7", got.Unused)
	}
}

func TestInlineLetsDoesNotTreatClosedInItemAsTabularLet(t *testing.T) {
	closed := &Field{Name: "Choices", NoLet: true}
	let := &Let{Name: "Choices", Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Lookup"}}}}
	q := &Query{
		Lang: KQL,
		Lets: []*Let{let},
		Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
			&Filter{Cond: &In{X: F("Score"), Items: []Expr{closed}}},
		}},
	}
	got := InlineLets(Copy(q))
	in, ok := got.Query.Root.Stages[0].(*Filter).Cond.(*In)
	if !ok || len(in.Items) != 1 {
		t.Fatalf("closed membership item changed the expression kind: %T", got.Query.Root.Stages[0].(*Filter).Cond)
	}
	field, ok := in.Items[0].(*Field)
	if !ok || field.Name != "Choices" || !field.NoLet {
		t.Fatalf("closed membership item = %#v; want NoLet field Choices", in.Items[0])
	}
	if dump, want := Dump(got.Query), "kql\nsource named [Events]\nfilter (in $Score [$Choices])\n"; dump != want {
		t.Fatalf("closed membership output:\n got %s\nwant %s", dump, want)
	}
	if len(got.Unused) != 1 || got.Unused[0].Name != "Choices" || DumpPipeline(got.Unused[0].Table) != DumpPipeline(let.Table) {
		t.Fatalf("closed membership unused declarations = %#v; want unused Choices table", got.Unused)
	}
}

func TestInlineLetsStillBindsOrdinaryField(t *testing.T) {
	q := &Query{
		Lang: KQL,
		Lets: []*Let{{Name: "Limit", Value: &Lit{Kind: Int, Text: "7"}}},
		Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
			&Filter{Cond: &Cmp{Op: Gt, L: F("Score"), R: F("Limit")}},
		}},
	}
	got := InlineLets(q)
	if dump, want := Dump(got.Query), "kql\nsource named [Events]\nfilter (gt $Score 7)\n"; dump != want {
		t.Fatalf("ordinary field output:\n got %s\nwant %s", dump, want)
	}
}

func TestSelectArgumentSlotsPreservesPositionalDefaults(t *testing.T) {
	params := []Param{
		{Name: "x"},
		{Name: "y", Default: &Lit{Kind: Int, Text: "20"}},
		{Name: "z", Default: &Lit{Kind: Int, Text: "30"}},
	}
	got, ok := SelectArgumentSlots(params, 2)
	want := []ArgumentSlot{{ParamIndex: 0, ArgIndex: 0}, {ParamIndex: 1, ArgIndex: 1}, {ParamIndex: 2, ArgIndex: -1, UseDefault: true}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("two-argument slots = %#v, %v; want %#v, true", got, ok, want)
	}
	got, ok = SelectArgumentSlots(params, 3)
	want = []ArgumentSlot{{ParamIndex: 0, ArgIndex: 0}, {ParamIndex: 1, ArgIndex: 1}, {ParamIndex: 2, ArgIndex: 2}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("three-argument slots = %#v, %v; want %#v, true", got, ok, want)
	}
	if _, ok := SelectArgumentSlots([]Param{{Name: "required"}, {Name: "defaulted", Default: &Lit{Kind: Int, Text: "1"}}}, 0); ok {
		t.Fatal("missing required argument accepted")
	}
	if _, ok := SelectArgumentSlots(params, 4); ok {
		t.Fatal("surplus argument accepted")
	}
}

func TestFinishNativeReservesBeforeMutationAndReturnsTypedFailure(t *testing.T) {
	sentinel := errors.New("native reserve rejected")
	q := &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
		&Filter{Cond: F("TimeGenerated")},
	}}}
	root := q.Root
	gate := &nativeBoundaryGate{reserveErr: sentinel}
	got, err := FinishNative(q, gate, "TimeGenerated")
	if got != nil || err != sentinel {
		t.Fatalf("FinishNative = (%p, %v); want (nil, identical reserve error)", got, err)
	}
	if q.Root != root || q.TimeField != "" {
		t.Fatalf("query changed before reserve: root changed=%v time=%q", q.Root != root, q.TimeField)
	}
	if len(gate.reserves) != 1 || gate.checks != 1 || gate.reserves[0].Work != 1 {
		t.Fatalf("gate calls: reserve=%d check=%d first=%#v; want first work operation refused", len(gate.reserves), gate.checks, gate.reserves)
	}
}

func TestFinishNativeCheckFailureDiscardsResult(t *testing.T) {
	sentinel := errors.New("native checkpoint rejected")
	q := &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
		&Filter{Cond: F("TimeGenerated")},
	}}}
	gate := &nativeBoundaryGate{checkErr: sentinel}
	got, err := FinishNative(q, gate, "TimeGenerated")
	if got != nil || err != sentinel {
		t.Fatalf("FinishNative = (%p, %v); want (nil, identical checkpoint error)", got, err)
	}
	if len(gate.reserves) != 0 || gate.checks != 1 {
		t.Fatalf("gate calls: reserve=%d check=%d; want pre-cancelled check before admission", len(gate.reserves), gate.checks)
	}
}

func TestFinishNativeMatchesOrdinaryFinish(t *testing.T) {
	q := &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
		&Filter{Cond: &Cmp{Op: Eq, L: F("TimeGenerated"), R: &Lit{Kind: String, Text: "x"}}},
		&Extend{Sets: []Assign{{Name: "_time", Value: &Call{Fn: FnBin, Args: []Expr{F("TimeGenerated"), &Lit{Kind: Duration, Text: "1h"}}}}}},
		&Aggregate{Keys: []Key{{Name: "_time"}}, Aggs: []Agg{{Name: "n", Fn: AggCount}}},
	}}}
	want := Finish(Copy(q), "TimeGenerated")
	gate := &nativeBoundaryGate{}
	got, err := FinishNative(Copy(q), gate, "TimeGenerated")
	if err != nil {
		t.Fatalf("FinishNative: %v", err)
	}
	if Dump(got) != Dump(want) || got.TimeField != want.TimeField {
		t.Fatalf("native finish differs:\n got %s\nwant %s", Dump(got), Dump(want))
	}
	if len(gate.reserves) == 0 || gate.checks == 0 {
		t.Fatalf("gate calls: reserve=%d check=%d; want actual operation admissions", len(gate.reserves), gate.checks)
	}
}

func TestFinishNativeAdmitsOmittedTimeNamingCopiesBeforeAllocation(t *testing.T) {
	const timeName = "event_time"
	set := func(i int) Assign { return Assign{Name: fmt.Sprintf("out_%02d", i), Value: F("source")} }
	tests := []struct {
		name            string
		query           *Query
		cost            NativeCost
		extraCost       NativeCost
		extraOccurrence int
	}{
		{
			name: "pipeline stages",
			query: &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: func() []Stage {
				stages := make([]Stage, 31)
				for i := range stages {
					stages[i] = &Totals{}
				}
				return stages
			}()}},
			cost: NativeCost{Slots: 31},
		},
		{
			name: "sequential assignments and singleton temporary",
			query: &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
				&Extend{Sequential: true, Sets: func() []Assign {
					sets := make([]Assign, 29)
					for i := range sets {
						sets[i] = set(i)
					}
					return sets
				}()},
			}}},
			cost:            NativeCost{Slots: 29},
			extraCost:       NativeCost{Nodes: 1, Slots: 1},
			extraOccurrence: 29,
		},
		{
			name: "extract names",
			query: &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{
				&Extract{Names: func() []string {
					names := make([]string, 23)
					for i := range names {
						names[i] = fmt.Sprintf("out_%02d", i)
					}
					return names
				}(), From: F("source")},
			}}},
			cost: NativeCost{Slots: 23},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trace := &nativeNthReservationGate{}
			got, err := FinishNative(Copy(tc.query), trace, timeName)
			if err != nil {
				t.Fatalf("unlimited FinishNative: %v", err)
			}
			if want := Finish(Copy(tc.query), timeName); Dump(got) != Dump(want) {
				t.Fatalf("metered output differs from ordinary Finish:\n got %s\nwant %s", Dump(got), Dump(want))
			}
			targets := []struct {
				cost       NativeCost
				occurrence int
			}{{cost: tc.cost, occurrence: 1}}
			if tc.extraOccurrence > 0 {
				targets = append(targets, struct {
					cost       NativeCost
					occurrence int
				}{tc.extraCost, tc.extraOccurrence})
			}
			for _, target := range targets {
				at, matches := 0, 0
				for i, cost := range trace.costs {
					if cost == target.cost {
						matches++
						if matches == target.occurrence {
							at = i + 1
							break
						}
					}
				}
				if at == 0 {
					t.Fatalf("trace has only %d admissions matching %#v; want occurrence %d", matches, target.cost, target.occurrence)
				}
				sentinel := errors.New("selected finalization operation refused")
				failing := &nativeNthReservationGate{failAt: at, fail: sentinel}
				got, err = FinishNative(Copy(tc.query), failing, timeName)
				if got != nil || err != sentinel {
					t.Fatalf("refusal at reservation %d = (%p, %v); want (nil, identical error)", at, got, err)
				}
				if len(failing.costs) != at || failing.costs[at-1] != target.cost {
					t.Fatalf("refusal trace ended at %#v; want selected operation %#v", failing.costs, target.cost)
				}
			}
		})
	}
}

func TestStageExprsMeterChecksNilListEntries(t *testing.T) {
	sentinel := errors.New("stage expression scan cancelled")
	gate := &nativeNthCheckGate{failAt: 2, fail: sentinel}
	meter := newFinishMeter(gate)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		stageExprsMeter(&Project{Cols: []Col{{Name: "first"}, {Name: "second"}, {Name: "third"}}}, meter)
	}()
	if recovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("scan cancellation recovered %#v with error %v; want this invocation's abort with identical sentinel", recovered, meter.abort.err)
	}
	if gate.checks != 2 {
		t.Fatalf("stage list scan checked %d entries before refusal; want the second physical entry", gate.checks)
	}
}

func TestTimeNamerRepeatedJoinAndLookupKeysAreMeteredBeforeMapAccess(t *testing.T) {
	sentinel := errors.New("repeated key scan cancelled")
	seen := map[string]bool{"left_key": true}
	meter := newFinishMeter(&nativeNthCheckGate{failAt: 2, fail: sentinel})
	namer := &timeNamer{checks: &finishChecks{meter: meter}}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		namer.markSeen([]JoinKey{{Left: "left_key"}, {Left: "left_key"}}, seen)
	}()
	if recovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("repeated key refusal recovered %#v with error %v; want this invocation's abort with identical sentinel", recovered, meter.abort.err)
	}
	if gate := meter.gate.(*nativeNthCheckGate); gate.checks != 2 {
		t.Fatalf("repeated key scan checked %d keys; want refusal before the second lookup", gate.checks)
	}
	if len(seen) != 1 || !seen["left_key"] {
		t.Fatalf("seen after repeated-key refusal = %#v; want only the original key", seen)
	}

	trace := &nativeNthReservationGate{}
	meter = newFinishMeter(trace)
	namer.checks.meter = meter
	seen = map[string]bool{"left_key": true}
	namer.markSeen([]JoinKey{{Left: "left_key"}, {Left: "left_key"}, {Left: "new_key"}}, seen)
	slots, work := 0, 0
	for _, cost := range trace.costs {
		slots += cost.Slots
		work += cost.Work
	}
	wantWork := 2*(len("left_key")+1) + (len("new_key") + 1) + (len("new_key") + 1)
	if slots != 1 || work != wantWork {
		t.Fatalf("repeated/fresh key admission slots=%d work=%d; want one new slot and lookup plus executed assignment work", slots, work)
	}
	if !seen["new_key"] {
		t.Fatalf("fresh key missing after accepted scan: %#v", seen)
	}

	seen = map[string]bool{"left_key": false}
	trace = &nativeNthReservationGate{}
	meter = newFinishMeter(trace)
	namer.checks.meter = meter
	namer.markSeen([]JoinKey{{Left: "left_key"}}, seen)
	work = 0
	for _, cost := range trace.costs {
		work += cost.Work
	}
	if work != 2*(len("left_key")+1) || len(seen) != 1 || !seen["left_key"] {
		t.Fatalf("false existing key admission work=%d seen=%#v; want lookup plus write and no new entry", work, seen)
	}

	sentinel = errors.New("false key assignment cancelled")
	seen = map[string]bool{"left_key": false}
	trace = &nativeNthReservationGate{failAt: 2, fail: sentinel}
	meter = newFinishMeter(trace)
	namer.checks.meter = meter
	var assignRecovered any
	func() {
		defer func() { assignRecovered = recover() }()
		namer.markSeen([]JoinKey{{Left: "left_key"}}, seen)
	}()
	if assignRecovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("assignment refusal recovered %#v with error %v; want this invocation's abort with identical sentinel", assignRecovered, meter.abort.err)
	}
	if seen["left_key"] {
		t.Fatalf("false key changed before refused assignment: %#v", seen)
	}
}

func TestTimeNamerTakesFastPathMetersBeforeMapLookup(t *testing.T) {
	sentinel := errors.New("takes-name candidate refused")
	meter := newFinishMeter(&nativeNthCheckGate{failAt: 1, fail: sentinel})
	namer := &timeNamer{checks: &finishChecks{meter: meter}}
	takes := map[string]bool{"event_time": true}
	var got string
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		got = namer.stageName("event_time", takes, nil)
	}()
	if recovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("takes fast path returned %q or recovered %#v with %v; want refusal before lookup", got, recovered, meter.abort.err)
	}
	if got := (&timeNamer{}).stageName("event_time", takes, nil); got != "event_time" {
		t.Fatalf("nil-meter takes fast path = %q; want original name", got)
	}
}

func TestFusableFieldNameComparisonMetersOnlyExecutedComparisons(t *testing.T) {
	setName := strings.Repeat("q", 40)
	otherName := strings.Repeat("q", 39) + "x"
	set := Assign{Name: setName, Value: &Lit{Kind: Int, Text: "1"}}
	base := func(arg Expr) *Aggregate {
		return &Aggregate{Scope: PerGroup, Keys: []Key{{Name: setName}}, Aggs: []Agg{{Name: "result", Args: []Expr{arg}}}}
	}
	target := NativeCost{Work: len(otherName) + len(setName) + 1}
	trace := &nativeNthReservationGate{}
	if !fusableMeter(set, base(F(otherName)), newFinishMeter(trace)) {
		t.Fatal("distinct aggregate field unexpectedly blocks fusion")
	}
	if !fusable(set, base(F(otherName))) {
		t.Fatal("nil-meter fusable result disagrees for distinct aggregate field")
	}
	at := 0
	for i, cost := range trace.costs {
		if cost == target {
			at = i + 1
			break
		}
	}
	if at == 0 {
		t.Fatalf("fusion trace has no executed field equality admission %#v", target)
	}
	sentinel := errors.New("fusion field comparison refused")
	meter := newFinishMeter(&nativeNthReservationGate{failAt: at, fail: sentinel})
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		fusableMeter(set, base(F(otherName)), meter)
	}()
	if recovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("field equality refusal recovered %#v with %v; want this invocation's abort", recovered, meter.abort.err)
	}

	// The first field finds the name; later fields are still walked but the
	// short-circuited equality does not incur another text-comparison cost.
	arg := &Call{Fn: FnBin, Args: []Expr{F(setName), F(otherName)}}
	shortTrace := &nativeNthReservationGate{}
	if fusableMeter(set, base(arg), newFinishMeter(shortTrace)) {
		t.Fatal("aggregate argument reading the candidate field unexpectedly fuses")
	}
	comparisons := 0
	for _, cost := range shortTrace.costs {
		if cost == target {
			comparisons++
		}
	}
	if comparisons != 1 {
		t.Fatalf("short-circuited field equality costs = %d; want only the executed first comparison", comparisons)
	}
}

func TestStageExprsMeterChecksEmptyTopNestedLevels(t *testing.T) {
	sentinel := errors.New("empty topnested level scan cancelled")
	gate := &nativeNthCheckGate{failAt: 2, fail: sentinel}
	meter := newFinishMeter(gate)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		stageExprsMeter(&TopNested{Levels: []TopLevel{{}, {}}}, meter)
	}()
	if recovered != meter.abort || meter.abort.err != sentinel {
		t.Fatalf("empty-level scan recovered %#v with %v; want this invocation's abort at level two", recovered, meter.abort.err)
	}
	if gate.checks != 2 {
		t.Fatalf("empty TopNested levels checked %d items; want cancellation on the second physical level", gate.checks)
	}
	allowing := newFinishMeter(&nativeNthReservationGate{})
	if got := stageExprsMeter(&TopNested{Levels: []TopLevel{{}, {}}}, allowing); len(got) != 0 {
		t.Fatalf("accepted empty TopNested levels returned %d expressions; want none", len(got))
	}
	if got := StageExprs(&TopNested{Levels: []TopLevel{{}, {}}}); len(got) != 0 {
		t.Fatalf("nil-meter StageExprs returned %d expressions; want none", len(got))
	}
}
