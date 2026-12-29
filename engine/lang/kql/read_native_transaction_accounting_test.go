package kql

import (
	"slices"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func TestNativeTransactionPrepareAccountingSchedule(t *testing.T) {
	const source = `let F=(n:long){n};`
	var r *reader
	var closed plan.NativeCost
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{afterClosedAdmission: func() {
		closed = r.nativeBudget.used
		r.nativeBudget.limit.Slots = closed.Slots + 3
	}})
	got := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs()[:1])
	if nativeExpansionFailed(got) {
		t.Fatalf("three separately owned root-only preparation slots should succeed: fault=%v rejected=%+v", r.nativeFault, r.nativeBudget.rejected)
	}
	if delta := r.nativeBudget.used.Slots - closed.Slots; delta != 3 {
		t.Fatalf("root-only preparation charged %d slots, independently expected marks capacity + markSeen entry + declarations capacity = 3", delta)
	}
	if !fns["F"].declaration.Expanded || fns["F"].declaration.Opaque != nil || r.nativeExpansionCount != 1 {
		t.Fatalf("exact root-only allowance did not publish once: declaration=%+v count=%d", fns["F"].declaration, r.nativeExpansionCount)
	}
}

func TestNativeTransactionAfterClosedOneRemainingSlotRefuses(t *testing.T) {
	const source = `let F=(n:long){n};`
	var r *reader
	var closed plan.NativeCost
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{afterClosedAdmission: func() {
		closed = r.nativeBudget.used
		r.nativeBudget.limit.Slots = closed.Slots + 1
	}})
	beforeQuery := r.q
	beforeOpaque := fns["F"].declaration.Opaque
	got := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs()[:1])
	if !nativeExpansionFailed(got) || r.nativeFault != errNativeResource {
		t.Fatalf("one remaining slot should refuse the root-only three-slot schedule: result=%+v fault=%v", got, r.nativeFault)
	}
	if r.q != beforeQuery || fns["F"].declaration.Expanded || fns["F"].declaration.Opaque != beforeOpaque || r.nativeExpansionCount != 0 || r.nativeExpanded {
		t.Fatalf("one-slot refusal published transaction state: querySame=%v declaration=%+v count=%d expanded=%v", r.q == beforeQuery, fns["F"].declaration, r.nativeExpansionCount, r.nativeExpanded)
	}
	if r.nativeBudget.used.Slots != closed.Slots+1 || r.nativeBudget.rejected.Slots != 1 {
		t.Fatalf("one-slot refusal advanced usage or charged a different failing operation: closed=%+v used=%+v rejected=%+v", closed, r.nativeBudget.used, r.nativeBudget.rejected)
	}
}

func TestNativeTransactionLaterFToHRefusalPreservesPriorCommit(t *testing.T) {
	const source = `let H=(a:datetime,b:datetime){let d=datetime_diff("day",a,b);d}; let F=(a:datetime,b:datetime){let x=H(a,b);x}; let G=(a:datetime,b:datetime){let y=H(a,b);y};`
	var r *reader
	closedCount := 0
	r, fns := nativeTxnTestReader(t, source, &nativeHooks{afterClosedAdmission: func() {
		closedCount++
		if closedCount == 2 {
			// F is both the root and edge owner, so marks has two entries
			// (F and H). Ten slots precede the 2-slot declarations capacity.
			r.nativeBudget.limit.Slots = r.nativeBudget.used.Slots + 11
		}
	}})
	first := r.expandNativeFunction(fns["G"].span, fns["G"], nativeTxnTestArgs())
	if nativeExpansionFailed(first) || closedCount != 1 {
		t.Fatalf("prior G→H commit failed: result=%+v closed=%d fault=%v", first, closedCount, r.nativeFault)
	}
	queryBefore := r.q
	notesBefore := slices.Clone(r.q.Notes)
	depsBefore := fns["G"].dependencies
	if depsBefore[fns["H"]] != true {
		t.Fatal("first commit did not install G→H before later refusal control")
	}
	fOpaqueBefore, hOpaqueBefore := fns["F"].declaration.Opaque, fns["H"].declaration.Opaque
	fExpandedBefore, hExpandedBefore := fns["F"].declaration.Expanded, fns["H"].declaration.Expanded
	second := r.expandNativeFunction(fns["F"].span, fns["F"], nativeTxnTestArgs())
	if !nativeExpansionFailed(second) || r.nativeFault != errNativeResource {
		t.Fatalf("11-slot allowance should refuse F→H declarations capacity after ten slots: result=%+v fault=%v rejected=%+v", second, r.nativeFault, r.nativeBudget.rejected)
	}
	if r.q != queryBefore || !slices.Equal(r.q.Notes, notesBefore) {
		t.Fatalf("later refusal changed prior query/notes: querySame=%v notes=%+v", r.q == queryBefore, r.q.Notes)
	}
	if fns["G"].dependencies[fns["H"]] != true || len(fns["G"].dependencies) != 1 {
		t.Fatalf("later refusal changed prior dependency map content: contents=%v", fns["G"].dependencies)
	}
	// Prove the published map is still the exact prior map by observing a
	// temporary key through both saved and currently published references.
	depsBefore[fns["F"]] = true
	if fns["G"].dependencies[fns["F"]] != true {
		t.Fatal("later refusal replaced the previously published dependency map")
	}
	delete(depsBefore, fns["F"])
	if len(fns["F"].dependencies) != 0 || fns["F"].declaration.Expanded != fExpandedBefore || fns["F"].declaration.Opaque != fOpaqueBefore || fns["H"].declaration.Expanded != hExpandedBefore || fns["H"].declaration.Opaque != hOpaqueBefore || r.nativeExpansionCount != 1 || !r.nativeExpanded {
		t.Fatalf("later refusal published F→H/declaration state: Fdeps=%v F=%+v H=%+v count=%d expanded=%v", fns["F"].dependencies, fns["F"].declaration, fns["H"].declaration, r.nativeExpansionCount, r.nativeExpanded)
	}
	if r.nativeBudget.rejected.Slots != 2 || r.nativeBudget.used.Slots != r.nativeBudget.limit.Slots-1 {
		t.Fatalf("later refusal was not the independently scheduled declarations-capacity admission: used=%+v limit=%+v rejected=%+v", r.nativeBudget.used, r.nativeBudget.limit, r.nativeBudget.rejected)
	}
}
