package sigma_valuesum_spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

type identityAliasFixture struct {
	Source      string `json:"source"`
	BaseFixture string `json:"baseFixture"`
	Case        string `json:"case"`
	RequestID   int64  `json:"requestID"`
	InsertAfter string `json:"insertionAfter"`
	AliasYAML   string `json:"aliasYAML"`
	IdentityWhy string `json:"identityReason"`
	Projection  struct {
		GroupFields       []string `json:"groupFields"`
		TimeBucket        string   `json:"timeBucket"`
		CountName         string   `json:"countName"`
		ThresholdOperator string   `json:"thresholdOperator"`
		ThresholdField    string   `json:"thresholdField"`
		ThresholdValue    string   `json:"thresholdValue"`
	} `json:"expectedProjection"`
}

func readIdentityAliasFixture(t *testing.T) identityAliasFixture {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "count-identity-alias-future.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f identityAliasFixture
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func noAliasControl(t *testing.T, name string) metricFixture {
	t.Helper()
	for _, f := range metricFixtures(t) {
		if f.Case == name {
			return f
		}
	}
	t.Fatalf("no reusable full public envelope named %q", name)
	return metricFixture{}
}

// identityExpectedEnvelope starts from the pre-existing complete no-alias
// oracle. The Sigma specification says this explicit mapping resolves each
// grouped alias to the same event field, so the expected target, diagnostics,
// status and fidelity stay identical. Only source offsets crossing the inserted
// YAML mapping move; the emitted KQL places and bytes do not.
func identityExpectedEnvelope(t *testing.T, base metricFixture, req converter.Request, insertionAt, delta int) (converter.Response, translate.Outcome) {
	t.Helper()
	var response converter.Response
	if err := json.Unmarshal(base.ExpectedResponse, &response); err != nil {
		t.Fatal(err)
	}
	var outcome translate.Outcome
	if err := json.Unmarshal(base.ExpectedOutcome, &outcome); err != nil {
		t.Fatal(err)
	}
	response.ID = req.ID
	shift := func(start, end *int) {
		if *start >= insertionAt {
			*start += delta
		}
		if *end > insertionAt {
			*end += delta
		}
	}
	for i := range response.Notes {
		shift(&response.Notes[i].Start, &response.Notes[i].End)
	}
	for i := range response.Carried {
		shift(&response.Carried[i].Start, &response.Carried[i].End)
	}
	for i := range outcome.Notes {
		shift(&outcome.Notes[i].Span.Start, &outcome.Notes[i].Span.End)
	}
	for i := range outcome.Carried {
		shift(&outcome.Carried[i].Span.Start, &outcome.Carried[i].Span.End)
	}
	return response, outcome
}

func countIdentityProjection(q *plan.Query, want identityAliasFixture) error {
	if q == nil || q.Draft || q.Root == nil {
		return fmt.Errorf("draft or missing target pipeline")
	}
	var a *plan.Aggregate
	for _, stage := range q.Root.Stages {
		if candidate, ok := stage.(*plan.Aggregate); ok {
			if a != nil {
				return fmt.Errorf("multiple target aggregates")
			}
			a = candidate
		}
	}
	if a == nil {
		return fmt.Errorf("target has no native aggregate")
	}
	if a.Scope != plan.PerGroup || len(a.Aggs) != 1 {
		return fmt.Errorf("expected one per-group count aggregate")
	}
	count := a.Aggs[0]
	if count.Fn != plan.AggCount || count.Name != want.Projection.CountName || len(count.Args) != 0 || count.Cond != nil {
		return fmt.Errorf("count projection differs: %#v", count)
	}
	var fields []string
	buckets := 0
	for _, key := range a.Keys {
		if key.Value == nil {
			fields = append(fields, key.Name)
			continue
		}
		call, ok := key.Value.(*plan.Call)
		if !ok || call.Fn != plan.FnBin || len(call.Args) != 2 {
			return fmt.Errorf("unexpected computed grouping key %T", key.Value)
		}
		if _, ok = call.Args[0].(*plan.EventTime); !ok {
			return fmt.Errorf("time bucket does not use event time")
		}
		span, ok := call.Args[1].(*plan.Lit)
		if !ok || span.Kind != plan.Duration || span.Text != want.Projection.TimeBucket {
			return fmt.Errorf("time bucket differs")
		}
		buckets++
	}
	if buckets != 1 || len(fields) != len(want.Projection.GroupFields) {
		return fmt.Errorf("group/time key cardinality differs: fields=%v buckets=%d", fields, buckets)
	}
	for i, field := range want.Projection.GroupFields {
		if fields[i] != field {
			return fmt.Errorf("group key %d is %q, want %q", i, fields[i], field)
		}
	}
	thresholds := 0
	for _, stage := range q.Root.Stages {
		filter, ok := stage.(*plan.Filter)
		if !ok {
			continue
		}
		cmp, ok := filter.Cond.(*plan.Cmp)
		if !ok {
			continue
		}
		field, fieldOK := cmp.L.(*plan.Field)
		lit, litOK := cmp.R.(*plan.Lit)
		if fieldOK && litOK && field.Name == want.Projection.ThresholdField {
			thresholds++
			if string(cmp.Op) != want.Projection.ThresholdOperator || lit.Kind != plan.Int || lit.Text != want.Projection.ThresholdValue {
				return fmt.Errorf("threshold projection differs: %#v", cmp)
			}
		}
	}
	if thresholds != 1 {
		return fmt.Errorf("expected one count threshold, got %d", thresholds)
	}
	return nil
}

func TestSigmaEventCountIdentityAliasFullPublicEnvelope(t *testing.T) {
	want := readIdentityAliasFixture(t)
	base := noAliasControl(t, want.BaseFixture)
	request := base.Request
	request.ID = want.RequestID
	needle := want.InsertAfter
	if strings.Count(request.Query, needle) != 1 {
		t.Fatalf("base fixture insertion point is not unique")
	}
	insertAt := strings.Index(request.Query, needle) + len(needle)
	request.Query = request.Query[:insertAt] + want.AliasYAML + request.Query[insertAt:]
	expectedResponse, expectedOutcome := identityExpectedEnvelope(t, base, request, insertAt, len(want.AliasYAML))
	gotResponse, gotOutcome := converter.ConvertWith(request, converter.Total)
	metricEqual(t, "complete Response", gotResponse, mustJSON(t, expectedResponse))
	metricEqual(t, "complete Outcome", gotOutcome, mustJSON(t, expectedOutcome))
	if err := countIdentityProjection(translate.Read(request.Target, gotResponse.Output), want); err != nil {
		t.Fatal("actual returned target projection: ", err)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSigmaEventCountIdentityAliasOracleRejectsMissingGroupKey(t *testing.T) {
	want := readIdentityAliasFixture(t)
	base := noAliasControl(t, want.BaseFixture)
	response, _ := converter.ConvertWith(base.Request, converter.Total)
	q := translate.Read(base.Request.Target, response.Output)
	if err := countIdentityProjection(q, want); err != nil {
		t.Fatalf("reusable no-alias control projection: %v", err)
	}
	var a *plan.Aggregate
	for _, stage := range q.Root.Stages {
		if candidate, ok := stage.(*plan.Aggregate); ok {
			a = candidate
			break
		}
	}
	if a == nil {
		t.Fatal("reusable no-alias control has no aggregate")
	}
	original := a.Keys
	a.Keys = append([]plan.Key(nil), original[1:]...)
	if err := countIdentityProjection(q, want); err == nil {
		t.Fatal("projection oracle accepted a target with its authored group key removed")
	}
	a.Keys = original
}
