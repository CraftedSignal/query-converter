package converter

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	spl "github.com/craftedsignal/spl-parser"
)

func partitionNumber(field, op, value string) *filter {
	return &filter{field: field, op: op, kind: "number", value: value, truthPolicy: "search"}
}

// Every expected physical source and residual below is authored independently.
// In particular, overlapping OR arms describe one source partition, while the
// SEARCH precedence fixture retains its contradictory event comparisons.
func TestSPLInitialSourcePartitionsKeepBooleanTopology(t *testing.T) {
	for _, fixture := range []struct {
		name, source string
		want         []splSourcePartition
		empty        string
	}{
		{"branch filters", `(index=alpha code=1) OR (index=beta code=2)`, []splSourcePartition{{"alpha", partitionNumber("code", "eq", "1")}, {"beta", partitionNumber("code", "eq", "2")}}, ""},
		{"overlap", `(index=alpha code=1) OR (index=alpha code=2) OR (index=beta code=3)`, []splSourcePartition{{"alpha", group("or", partitionNumber("code", "eq", "1"), partitionNumber("code", "eq", "2"))}, {"beta", partitionNumber("code", "eq", "3")}}, ""},
		{"intersection", `(index=alpha OR index=beta) (index=beta OR index=gamma) code=2`, []splSourcePartition{{"beta", partitionNumber("code", "eq", "2")}}, ""},
		{"bounded inequality", `(index=alpha OR index=beta) index!=alpha code=2`, []splSourcePartition{{"beta", partitionNumber("code", "eq", "2")}}, ""},
		{"bounded NOT IN", `(index=alpha OR index=beta) NOT index IN(alpha) code=2`, []splSourcePartition{{"beta", partitionNumber("code", "eq", "2")}}, ""},
		{"sole negated inequality", `NOT (index!=alpha) code=2`, []splSourcePartition{{"alpha", partitionNumber("code", "eq", "2")}}, ""},
		{"De Morgan", `NOT (index!=alpha AND index!=beta) code=2`, []splSourcePartition{{"alpha", partitionNumber("code", "eq", "2")}, {"beta", partitionNumber("code", "eq", "2")}}, ""},
		{"SEARCH OR before AND", `index=alpha code=1 OR index=beta code=2`, []splSourcePartition{{"alpha", group("and", partitionNumber("code", "eq", "1"), partitionNumber("code", "eq", "2"))}}, ""},
		{"canonical aliases and distinct numeric names", `(index=ALPHA OR index=alpha OR index=001 OR index=1) code=2`, []splSourcePartition{{"ALPHA", partitionNumber("code", "eq", "2")}, {"001", partitionNumber("code", "eq", "2")}, {"1", partitionNumber("code", "eq", "2")}}, ""},
		{"missing under event NOT", `(index=alpha code=1) OR (index=beta NOT code=1)`, []splSourcePartition{{"alpha", partitionNumber("code", "eq", "1")}, {"beta", group("not", partitionNumber("code", "eq", "1"))}}, ""},
		{"missing under event inequality", `(index=alpha OR index=beta) code!=1`, []splSourcePartition{{"alpha", partitionNumber("code", "ne", "1")}, {"beta", partitionNumber("code", "ne", "1")}}, ""},
		{"case sensitive field role", `(index=alpha OR index=beta) INDEX=7`, []splSourcePartition{{"alpha", partitionNumber("INDEX", "eq", "7")}, {"beta", partitionNumber("INDEX", "eq", "7")}}, ""},
		{"constant source TRUE", `NOT (index!=alpha)`, []splSourcePartition{{"alpha", nil}}, ""},
		{"disjoint conjunction is empty", `index=alpha index=beta`, nil, "alpha"},
		{"contradiction is empty", `index=alpha index!=alpha`, nil, "alpha"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx, q, stage, owned := partitionOwnedSearch(t, fixture.source)
			before, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			got, err := partitionSPLInitialSearch(ctx, stage, owned)
			if err != nil || !got.applies || got.emptySource != fixture.empty || !reflect.DeepEqual(got.partitions, fixture.want) {
				t.Fatalf("partition: %+v, %v; want %+v empty=%q", got, err, fixture.want, fixture.empty)
			}
			after, err := json.Marshal(q)
			if err != nil || string(before) != string(after) {
				t.Fatalf("native caller changed: %v", err)
			}
		})
	}
}

func partitionOwnedSearch(t *testing.T, source string) (context.Context, *spl.SemanticQuery, spl.DataflowStage, *filter) {
	t.Helper()
	q, stage := coverageNative(t, source)
	ctx := withSPLSearchCoverage(context.Background())
	if err := newSPLSearchCoverage(ctx).searchStage(stage, q.Expression); err != nil {
		t.Fatalf("source coverage prerequisite: %v", err)
	}
	return ctx, q, stage, filterAtStage(fromSPL(q.Expression), stage.PipeStage)
}

func TestSPLInitialSourcePartitionsRequireFiniteClosureAndEveryLeaf(t *testing.T) {
	for _, source := range []string{
		`index!=alpha code=2`,
		`NOT index=alpha code=2`,
		`NOT index IN(alpha,beta) code=2`,
		`(index=alpha OR code=2)`,
		`(index=alpha OR index=beta) OR NOT index=alpha`,
		`index=alpha* code=2`,
		`index=alpha index>beta`,
		`index=alpha index!=alpha url="10.0.0.0/8"`,
	} {
		t.Run(source, func(t *testing.T) {
			ctx, _, stage, owned := partitionOwnedSearch(t, source)
			got, err := partitionSPLInitialSearch(ctx, stage, owned)
			if err == nil || len(got.partitions) != 0 || got.emptySource != "" {
				t.Fatalf("unproved/dead source predicate accepted: %+v %v", got, err)
			}
		})
	}
	ctx, _, stage, owned := partitionOwnedSearch(t, `code=1 OR code=2`)
	got, err := partitionSPLInitialSearch(ctx, stage, owned)
	if err != nil || got.applies || len(got.partitions) != 0 || got.emptySource != "" {
		t.Fatalf("ordinary source context changed: %+v %v", got, err)
	}
}

func TestSPLInitialSourcePartitionsUseSearchNullTruthAndPreserveBags(t *testing.T) {
	for _, fixture := range []struct {
		source string
		want   []int
	}{
		{`(index=alpha code=1) OR (index=alpha code=2) OR (index=beta code=3)`, []int{1, 2, 2, 7}},
		{`(index=alpha NOT code=1) OR (index=beta code!=1)`, []int{2, 2, 4, 5, 6, 7}},
		{`(index=alpha OR index=beta) NOT code IN(1,2)`, []int{4, 5, 7, 8, 9}},
		{`NOT (index!=001 AND index!=1) code=2`, []int{10, 11}},
		{`index=alpha code=1 OR index=beta code=2`, nil},
	} {
		t.Run(fixture.source, func(t *testing.T) {
			ctx, _, stage, owned := partitionOwnedSearch(t, fixture.source)
			got, err := partitionSPLInitialSearch(ctx, stage, owned)
			if err != nil {
				t.Fatal(err)
			}
			// These source bags deliberately contain duplicate events and null,
			// absent and numeric cells. An unrelated index must not leak in.
			sources := map[string][]partitionRow{
				"alpha": {{1, 1, true, false}, {2, 2, true, false}, {2, 2, true, false}, {4, 0, false, false}, {5, 0, true, true}},
				"beta":  {{6, 2, true, false}, {7, 3, true, false}, {8, 0, false, false}, {9, 0, true, true}},
				"001":   {{10, 2, true, false}},
				"1":     {{11, 2, true, false}},
				"other": {{12, 2, true, false}},
			}
			var ids []int
			for _, part := range got.partitions {
				for _, row := range sources[strings.ToLower(part.name)] {
					if partitionSearchMatches(t, part.predicate, row) {
						ids = append(ids, row.id)
					}
				}
			}
			if !reflect.DeepEqual(ids, fixture.want) {
				t.Fatalf("source bag changed: got %v want %v", ids, fixture.want)
			}
		})
	}
}

type partitionRow struct {
	id, code      int
	present, null bool
}

// SEARCH = is an event match and NOT complements that match, including absent
// fields. SEARCH != separately requires a present non-null field. This reader
// is independent of the converter's renderer and truth compiler.
func partitionSearchMatches(t *testing.T, f *filter, row partitionRow) bool {
	t.Helper()
	if f == nil {
		return true
	}
	switch f.op {
	case "not":
		return !partitionSearchMatches(t, f.children[0], row)
	case "and":
		for _, child := range f.children {
			if !partitionSearchMatches(t, child, row) {
				return false
			}
		}
		return true
	case "or":
		for _, child := range f.children {
			if partitionSearchMatches(t, child, row) {
				return true
			}
		}
		return false
	case "eq", "ne":
		if f.field != "code" || f.kind != "number" || f.truthPolicy != "search" {
			t.Fatalf("unrepresented oracle atom: %+v", f)
		}
		value := 0
		switch f.value {
		case "1":
			value = 1
		case "2":
			value = 2
		case "3":
			value = 3
		default:
			t.Fatalf("unrepresented oracle value: %q", f.value)
		}
		return row.present && !row.null && (row.code == value) == (f.op == "eq")
	default:
		t.Fatalf("unrepresented oracle node: %+v", f)
		return false
	}
}

func TestSPLInitialSourcePartitionsAreDetachedAndBounded(t *testing.T) {
	ctx, _, stage, owned := partitionOwnedSearch(t, `(index=alpha code=1) OR (index=beta code=2)`)
	got, err := partitionSPLInitialSearch(ctx, stage, owned)
	if err != nil || len(got.partitions) != 2 {
		t.Fatalf("partition: %+v %v", got, err)
	}
	got.partitions[0].predicate.value = "99"
	if owned.children[0].children[1].value != "1" {
		t.Fatal("output aliases caller-owned leaf")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := partitionSPLInitialSearch(ctx, stage, owned); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	for _, mutate := range []func(*filter) *filter{
		func(f *filter) *filter { return nil },
		func(f *filter) *filter { f.children = append(f.children, nil); return f },
		func(f *filter) *filter { f.children = append(f.children, f); return f },
		func(f *filter) *filter { return group("not", f, f) },
	} {
		_, _, current, valid := partitionOwnedSearch(t, `(index=alpha code=1) OR (index=beta code=2)`)
		_, err := partitionSPLInitialSearch(context.Background(), current, mutate(valid))
		var resource *conversionResourceError
		if !errors.As(err, &resource) {
			t.Fatalf("malformed carrier did not return typed resource error: %v", err)
		}
	}
	for _, budget := range []*splSearchCoverageBudget{
		{ctx: context.Background(), nodes: 1, tokens: 100, bytes: 100000},
		{ctx: context.Background(), nodes: 100000, tokens: 100, bytes: 1},
	} {
		ctx := context.WithValue(context.Background(), splSearchCoverageContextKey{}, budget)
		_, err := partitionSPLInitialSearch(ctx, stage, owned)
		var resource *conversionResourceError
		if !errors.As(err, &resource) {
			t.Fatalf("shared budget bypassed: %v", err)
		}
	}
}

func TestSPLInitialSourcePartitionPatternAndEmptyInventoriesAreDetached(t *testing.T) {
	ctx, _, stage, owned := partitionOwnedSearch(t, `(index=alpha payload="*x*") OR (index=beta payload="*y*")`)
	payload := owned.children[0].children[1]
	before := append([]matchToken(nil), payload.pattern...)
	// An empty inventory can still have a backing array. A detached result must
	// not expose that caller storage to a later append by another normalization.
	payload.children = make([]*filter, 0, 1)
	payload.items = make([]operand, 0, 1)
	got, err := partitionSPLInitialSearch(ctx, stage, owned)
	if err != nil || len(got.partitions) != 2 {
		t.Fatalf("partition: %+v %v", got, err)
	}
	result := got.partitions[0].predicate
	result.pattern[0].text = "changed"
	result.children = append(result.children, &filter{op: "unsupported"})
	result.items = append(result.items, operand{kind: "string", text: "changed"})
	if !reflect.DeepEqual(payload.pattern, before) || payload.children[:1][0] != nil || payload.items[:1][0].kind != "" {
		t.Fatal("result retains caller-owned pattern or empty inventory storage")
	}
}

func TestSPLInitialSourcePartitionsChargeEverySpecialization(t *testing.T) {
	_, _, stage, _ := partitionOwnedSearch(t, `index=alpha code=2`)
	var sources, events []*filter
	for i := 0; i < 64; i++ {
		sources = append(sources, &filter{field: "index", op: "eq", kind: "string", value: "source_" + strings.Repeat("a", i+1), truthPolicy: "search"})
		events = append(events, partitionNumber("code", "eq", "2"))
	}
	owned := group("and", group("or", sources...), group("or", events...))
	budget := &splSearchCoverageBudget{ctx: context.Background(), nodes: 4096, tokens: 100, bytes: 1 << 20}
	ctx := context.WithValue(context.Background(), splSearchCoverageContextKey{}, budget)
	got, err := partitionSPLInitialSearch(ctx, stage, owned)
	var resource *conversionResourceError
	if !errors.As(err, &resource) || len(got.partitions) != 0 || got.emptySource != "" {
		t.Fatalf("index-count times tree work bypassed shared budget or leaked a partial result: %+v %v", got, err)
	}
}

func TestSPLInitialSourcePartitionsHonorDerivedContext(t *testing.T) {
	_, _, stage, owned := partitionOwnedSearch(t, `(index=alpha code=1) OR (index=beta code=2)`)
	for _, deadline := range []bool{false, true} {
		base := withSPLSearchCoverage(context.Background())
		budget := base.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
		before := *budget
		var child context.Context
		var cancel context.CancelFunc
		want := context.Canceled
		if deadline {
			child, cancel = context.WithDeadline(base, time.Now().Add(-time.Second))
			want = context.DeadlineExceeded
		} else {
			child, cancel = context.WithCancel(base)
			cancel()
		}
		got, err := partitionSPLInitialSearch(child, stage, owned)
		cancel()
		if !errors.Is(err, want) || len(got.partitions) != 0 || got.emptySource != "" {
			t.Fatalf("derived context lost: %+v %v; want %v", got, err, want)
		}
		if *budget != before {
			t.Fatal("canceled child altered or reset the shared parent proof allowance")
		}
	}
}
