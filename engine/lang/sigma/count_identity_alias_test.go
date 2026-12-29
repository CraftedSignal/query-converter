package sigma

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type identityAliasReaderCase struct {
	Name        string   `json:"name"`
	Accepted    bool     `json:"accepted"`
	Kind        string   `json:"kind"`
	GroupFields []string `json:"groupFields"`
	Query       string   `json:"query"`
}

type identityAliasReaderFixture struct {
	Timespan  string                    `json:"timespan"`
	Threshold int                       `json:"threshold"`
	Cases     []identityAliasReaderCase `json:"cases"`
}

func identityAliasReaderFixtures(t *testing.T) identityAliasReaderFixture {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "testdata", "count_identity_alias_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f identityAliasReaderFixture
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func identityAliasDocuments(text string) ([]*document, bool) {
	nodes, ok := decode(text)
	if !ok {
		return nil, false
	}
	src := newSource(text, nodes)
	return src.documents(nodes), true
}

func identityCountPlan(q *plan.Query, groupFields []string, timespan string, threshold int) error {
	if q == nil || q.Draft || q.Root == nil {
		return fmt.Errorf("draft or missing pipeline")
	}
	var aggregate *plan.Aggregate
	for _, stage := range q.Root.Stages {
		if candidate, ok := stage.(*plan.Aggregate); ok {
			if aggregate != nil {
				return fmt.Errorf("multiple aggregates")
			}
			aggregate = candidate
		}
	}
	if aggregate == nil || aggregate.Scope != plan.PerGroup || len(aggregate.Aggs) != 1 {
		return fmt.Errorf("missing per-group count aggregate")
	}
	count := aggregate.Aggs[0]
	if count.Fn != plan.AggCount || count.Native != eventCount || count.Name != plan.AggCount || len(count.Args) != 0 || count.Cond != nil {
		return fmt.Errorf("wrong event-count aggregate: %#v", count)
	}
	var fields []string
	buckets := 0
	for _, key := range aggregate.Keys {
		if key.Value == nil {
			fields = append(fields, key.Name)
			continue
		}
		bucket, ok := key.Value.(*plan.Call)
		if !ok || bucket.Fn != plan.FnBin || len(bucket.Args) != 2 {
			return fmt.Errorf("unexpected computed grouping key %T", key.Value)
		}
		if _, ok := bucket.Args[0].(*plan.EventTime); !ok {
			return fmt.Errorf("time key does not use event time")
		}
		span, ok := bucket.Args[1].(*plan.Lit)
		if !ok || span.Kind != plan.Duration || span.Text != timespan {
			return fmt.Errorf("wrong time bucket")
		}
		buckets++
	}
	if buckets != 1 || !reflect.DeepEqual(fields, groupFields) {
		return fmt.Errorf("group keys differ: got %v plus %d time buckets, want %v", fields, buckets, groupFields)
	}
	thresholds := 0
	for _, stage := range q.Root.Stages {
		filter, ok := stage.(*plan.Filter)
		if !ok {
			continue
		}
		bound, ok := filter.Cond.(*plan.Cmp)
		if !ok {
			continue
		}
		field, fieldOK := bound.L.(*plan.Field)
		if !fieldOK || field.Name != plan.AggCount {
			continue
		}
		literal, litOK := bound.R.(*plan.Lit)
		if !litOK || literal.Kind != plan.Int || literal.Text != fmt.Sprint(threshold) || bound.Op != plan.Ge {
			return fmt.Errorf("count threshold differs: %#v", bound)
		}
		thresholds++
	}
	if thresholds != 1 {
		return fmt.Errorf("expected one numeric count threshold, got %d", thresholds)
	}
	return nil
}

func TestCountIdentityAliasReaderAdmissionMatrix(t *testing.T) {
	fixture := identityAliasReaderFixtures(t)
	if len(fixture.Cases) != 12 {
		t.Fatalf("identity alias control inventory changed: %d", len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			docs, ok := identityAliasDocuments(tc.Query)
			if !ok || len(docs) == 0 {
				t.Fatal("authored public fixture did not decode")
			}
			got, accepted := fileCorrelationInput(docs, len(tc.Query))
			if accepted != tc.Accepted {
				t.Fatalf("classifier admission = %v, want %v", accepted, tc.Accepted)
			}
			if !accepted {
				return
			}
			if got.kind != tc.Kind {
				t.Fatalf("classifier kind = %q, want %q", got.kind, tc.Kind)
			}
			if tc.Kind == temporal {
				if len(got.by) != 0 || len(got.aliases) != 1 || len(got.docs) != 2 {
					t.Fatalf("temporal alias profile changed: by=%v aliases=%v rules=%d", got.by, got.aliases, len(got.docs))
				}
				return
			}
			if !reflect.DeepEqual(got.by, tc.GroupFields) || len(got.aliases) != 0 {
				t.Fatalf("identity keys were lost or alias vectors retained: by=%v aliases=%v want=%v", got.by, got.aliases, tc.GroupFields)
			}
			if len(got.bounds) != 1 {
				t.Fatalf("expected one threshold, got %d", len(got.bounds))
			}
			cmp, ok := got.bounds[0].(*plan.Cmp)
			if !ok {
				t.Fatalf("threshold has type %T", got.bounds[0])
			}
			lit, ok := cmp.R.(*plan.Lit)
			if !ok || lit.Kind != plan.Int || lit.Text != fmt.Sprint(fixture.Threshold) {
				t.Fatalf("threshold lost its numeric integer kind: %#v", cmp.R)
			}
			if err := identityCountPlan(Read(tc.Query), tc.GroupFields, fixture.Timespan, fixture.Threshold); err != nil {
				t.Fatal("actual reader plan: ", err)
			}
		})
	}
}
