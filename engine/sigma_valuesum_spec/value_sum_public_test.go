package sigma_valuesum_spec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	kql "github.com/craftedsignal/kql-parser"
	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
	spl "github.com/craftedsignal/spl-parser"
)

type metricBound struct {
	Operator string `json:"operator"`
	Text     string `json:"text"`
	Kind     string `json:"kind"`
}
type metricRow struct {
	Key []string `json:"key"`
	Sum string   `json:"sum"`
}
type metricOracle struct {
	NumericFields []string            `json:"numericFields"`
	InputRows     []map[string]string `json:"inputRows"`
	GroupFields   []string            `json:"groupFields"`
	Field         string              `json:"field"`
	Alias         string              `json:"alias"`
	TimeBucket    string              `json:"timeBucket"`
	Bounds        []metricBound       `json:"bounds"`
	ExpectedRows  []metricRow         `json:"expectedRows"`
}
type metricFixture struct {
	Case             string            `json:"case"`
	Request          converter.Request `json:"request"`
	ExpectedResponse json.RawMessage   `json:"expectedResponse"`
	ExpectedOutcome  json.RawMessage   `json:"expectedOutcome"`
	Oracle           *metricOracle     `json:"oracle"`
}

func metricFixtures(t *testing.T) []metricFixture {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(here), "future-public.json")
	if override := os.Getenv("SIGMA_VALUE_SUM_FIXTURES"); override != "" {
		path = override
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Fixtures []metricFixture `json:"fixtures"`
	}
	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 126 {
		t.Fatalf("fixture inventory changed: %d", len(doc.Fixtures))
	}
	return doc.Fixtures
}

func metricJSON(b []byte) (any, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	err := d.Decode(&v)
	return v, err
}
func metricEqual(t *testing.T, what string, got any, want json.RawMessage) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	g, err := metricJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	w, err := metricJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("complete %s differs\nactual: %s\nexpected: %s", what, b, want)
	}
}

// Every new metric expectation is checked against ConvertWith(Total), including
// the carried metadata/source bytes, notes, grade, diagnostics and reportability.
func TestSigmaValueSumPublicResponsesAndOutcomes(t *testing.T) {
	var captures []map[string]any
	for _, tc := range metricFixtures(t) {
		t.Run(tc.Case, func(t *testing.T) {
			r, o := converter.ConvertWith(tc.Request, converter.Total)
			metricEqual(t, "Response", r, tc.ExpectedResponse)
			metricEqual(t, "Outcome", o, tc.ExpectedOutcome)
			captures = append(captures, map[string]any{"case": tc.Case, "request": tc.Request, "response": r, "outcome": o})
		})
	}
	if path := os.Getenv("SIGMA_VALUE_SUM_JSONL"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, c := range captures {
			if err = json.NewEncoder(f).Encode(c); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type metricValue struct {
	text   string
	number *big.Rat
}
type metricRecord map[string]metricValue

func metricNumber(text string) (*big.Rat, error) {
	n, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, fmt.Errorf("not an exact finite rational literal: %q", text)
	}
	return n, nil
}
func metricScalar(e plan.Expr, row metricRecord) (metricValue, error) {
	switch x := e.(type) {
	case *plan.Field:
		v, ok := row[x.Name]
		if !ok {
			return metricValue{}, fmt.Errorf("missing finite-profile field %q", x.Name)
		}
		return v, nil
	case *plan.EventTime:
		v, ok := row["event_time"]
		if !ok {
			return metricValue{}, fmt.Errorf("no event time")
		}
		return v, nil
	case *plan.Lit:
		switch x.Kind {
		case plan.Int, plan.Float:
			n, err := metricNumber(x.Text)
			return metricValue{number: n}, err
		case plan.String:
			return metricValue{text: x.Text}, nil
		}
	case *plan.Neg:
		v, err := metricScalar(x.X, row)
		if err != nil || v.number == nil {
			return metricValue{}, fmt.Errorf("invalid numeric negation: %v", err)
		}
		return metricValue{number: new(big.Rat).Neg(v.number)}, nil
	case *plan.Call:
		if x.Fn != plan.FnBin || len(x.Args) != 2 {
			break
		}
		v, err := metricScalar(x.Args[0], row)
		if err != nil || v.number == nil {
			return metricValue{}, fmt.Errorf("invalid time bucket operand: %v", err)
		}
		span, ok := x.Args[1].(*plan.Lit)
		if !ok || span.Kind != plan.Duration {
			return metricValue{}, fmt.Errorf("time bucket lacks duration")
		}
		d, err := time.ParseDuration(span.Text)
		if err != nil || d <= 0 {
			return metricValue{}, fmt.Errorf("invalid duration %q", span.Text)
		}
		size := big.NewRat(int64(d/time.Second), 1)
		quotient := new(big.Rat).Quo(v.number, size)
		floor := new(big.Int).Quo(quotient.Num(), quotient.Denom())
		return metricValue{number: new(big.Rat).Mul(new(big.Rat).SetInt(floor), size)}, nil
	}
	return metricValue{}, fmt.Errorf("expression outside finite oracle: %T", e)
}
func metricPredicate(e plan.Expr, row metricRecord) (bool, error) {
	switch x := e.(type) {
	case *plan.And:
		for _, c := range x.Items {
			v, err := metricPredicate(c, row)
			if err != nil || !v {
				return v, err
			}
		}
		return true, nil
	case *plan.Or:
		for _, c := range x.Items {
			v, err := metricPredicate(c, row)
			if err != nil {
				return false, err
			}
			if v {
				return true, nil
			}
		}
		return false, nil
	case *plan.Not:
		v, err := metricPredicate(x.X, row)
		return !v, err
	case *plan.IsEmpty:
		v, err := metricScalar(x.X, row)
		return v.number == nil && v.text == "", err
	case *plan.IsNull:
		_, err := metricScalar(x.X, row)
		return err != nil, nil
	case *plan.Lit:
		if x.Kind == plan.Bool {
			return x.Text == "true", nil
		}
	case *plan.Cmp:
		l, err := metricScalar(x.L, row)
		if err != nil {
			return false, err
		}
		r, err := metricScalar(x.R, row)
		if err != nil {
			return false, err
		}
		cmp := 0
		if l.number != nil && r.number != nil {
			cmp = l.number.Cmp(r.number)
		} else if l.number == nil && r.number == nil {
			cmp = strings.Compare(l.text, r.text)
		} else {
			return false, fmt.Errorf("mixed scalar types")
		}
		switch x.Op {
		case plan.Eq:
			return cmp == 0, nil
		case plan.Gt:
			return cmp > 0, nil
		case plan.Ge:
			return cmp >= 0, nil
		case plan.Lt:
			return cmp < 0, nil
		case plan.Le:
			return cmp <= 0, nil
		}
	}
	return false, fmt.Errorf("predicate outside finite oracle: %T", e)
}
func metricAggregate(q *plan.Query) (*plan.Aggregate, error) {
	var found *plan.Aggregate
	if q.Draft || q.Root == nil {
		return nil, fmt.Errorf("draft or missing pipeline")
	}
	for _, o := range plan.Opaques(q) {
		if o.Reason.Lossy() {
			return nil, fmt.Errorf("lossy target node")
		}
	}
	for _, s := range q.Root.Stages {
		if a, ok := s.(*plan.Aggregate); ok {
			if found != nil {
				return nil, fmt.Errorf("multiple aggregates")
			}
			found = a
		}
	}
	if found == nil {
		return nil, fmt.Errorf("no native aggregate")
	}
	return found, nil
}
func metricShape(q *plan.Query, w *metricOracle) error {
	a, err := metricAggregate(q)
	if err != nil {
		return err
	}
	if a.Scope != plan.PerGroup || len(a.Aggs) != 1 {
		return fmt.Errorf("wrong aggregation shape")
	}
	f := a.Aggs[0]
	if f.Fn != plan.AggSum || f.Name != w.Alias || len(f.Args) != 1 || f.Cond != nil {
		return fmt.Errorf("wrong sum function/result alias")
	}
	field, ok := f.Args[0].(*plan.Field)
	if !ok || field.Name != w.Field {
		return fmt.Errorf("wrong measured field")
	}
	var names []string
	bins := 0
	for _, k := range a.Keys {
		if k.Value == nil {
			names = append(names, k.Name)
			if k.Name == w.Alias {
				return fmt.Errorf("metric alias collides with group key")
			}
			continue
		}
		call, ok := k.Value.(*plan.Call)
		if !ok || call.Fn != plan.FnBin || len(call.Args) != 2 {
			return fmt.Errorf("unexpected computed key")
		}
		if _, ok = call.Args[0].(*plan.EventTime); !ok {
			return fmt.Errorf("bucket is not event time")
		}
		span, ok := call.Args[1].(*plan.Lit)
		if !ok || span.Kind != plan.Duration || span.Text != w.TimeBucket {
			return fmt.Errorf("wrong time bucket")
		}
		bins++
	}
	if bins != 1 || len(names) != len(w.GroupFields) {
		return fmt.Errorf("group/time key count differs")
	}
	for i, name := range names {
		if name != w.GroupFields[i] {
			return fmt.Errorf("group key differs")
		}
	}
	return nil
}
func metricBoundLiterals(q *plan.Query, w *metricOracle) error {
	a, err := metricAggregate(q)
	if err != nil {
		return err
	}
	after := false
	var bounds []plan.Expr
	for _, s := range q.Root.Stages {
		if s == a {
			after = true
			continue
		}
		if !after {
			continue
		}
		if f, ok := s.(*plan.Filter); ok {
			if and, ok := f.Cond.(*plan.And); ok {
				bounds = append(bounds, and.Items...)
			} else {
				bounds = append(bounds, f.Cond)
			}
		}
	}
	if len(bounds) != len(w.Bounds) {
		return fmt.Errorf("metric bound count differs")
	}
	for i, e := range bounds {
		want := w.Bounds[i]
		negative := false
		if n, ok := e.(*plan.Not); ok {
			e = n.X
			negative = true
		}
		c, ok := e.(*plan.Cmp)
		if !ok {
			return fmt.Errorf("metric threshold is not comparison")
		}
		field, ok := c.L.(*plan.Field)
		if !ok || field.Name != w.Alias {
			return fmt.Errorf("threshold bound to wrong result")
		}
		op := map[plan.CmpOp]string{plan.Eq: "eq", plan.Gt: "gt", plan.Ge: "gte", plan.Lt: "lt", plan.Le: "lte"}[c.Op]
		if negative {
			if op != "eq" {
				return fmt.Errorf("unexpected negated ordering")
			}
			op = "neq"
		}
		if op != want.Operator {
			return fmt.Errorf("metric comparison differs")
		}
		r := c.R
		if n, ok := r.(*plan.Neg); ok {
			r = n.X
		}
		lit, ok := r.(*plan.Lit)
		if !ok {
			return fmt.Errorf("metric threshold lacks literal")
		}
		kind := plan.Int
		if want.Kind == "float" {
			kind = plan.Float
		}
		if lit.Kind != kind {
			return fmt.Errorf("metric literal kind differs: got %d want %d", lit.Kind, kind)
		}
		got, err := metricScalar(c.R, metricRecord{})
		if err != nil {
			return err
		}
		exact, err := metricNumber(want.Text)
		if err != nil {
			return err
		}
		if got.number == nil || got.number.Cmp(exact) != 0 {
			return fmt.Errorf("metric numeric value changed")
		}
	}
	return nil
}
func metricObserve(q *plan.Query, w *metricOracle) ([]metricRow, error) {
	if err := metricShape(q, w); err != nil {
		return nil, err
	}
	if err := metricBoundLiterals(q, w); err != nil {
		return nil, err
	}
	numeric := map[string]bool{}
	for _, name := range w.NumericFields {
		numeric[name] = true
	}
	var rows []metricRecord
	for _, input := range w.InputRows {
		row := metricRecord{}
		for name, text := range input {
			v := metricValue{text: text}
			if numeric[name] {
				n, err := metricNumber(text)
				if err != nil {
					return nil, err
				}
				v = metricValue{number: n}
			}
			row[name] = v
		}
		rows = append(rows, row)
	}
	for _, s := range q.Root.Stages {
		switch x := s.(type) {
		case *plan.Filter:
			var kept []metricRecord
			for _, row := range rows {
				ok, err := metricPredicate(x.Cond, row)
				if err != nil {
					return nil, err
				}
				if ok {
					kept = append(kept, row)
				}
			}
			rows = kept
		case *plan.Aggregate:
			grouped := map[string]metricRecord{}
			for _, row := range rows {
				out := metricRecord{}
				var key []string
				for _, k := range x.Keys {
					e := k.Value
					if e == nil {
						e = &plan.Field{Name: k.Name}
					}
					v, err := metricScalar(e, row)
					if err != nil {
						return nil, err
					}
					out[k.Name] = v
					if v.number != nil {
						key = append(key, "n:"+v.number.RatString())
					} else {
						key = append(key, "s:"+v.text)
					}
				}
				encoded, _ := json.Marshal(key)
				name := string(encoded)
				old, exists := grouped[name]
				if !exists {
					old = out
					old[w.Alias] = metricValue{number: new(big.Rat)}
				}
				v, err := metricScalar(x.Aggs[0].Args[0], row)
				if err != nil || v.number == nil {
					return nil, fmt.Errorf("sum field outside numeric profile: %v", err)
				}
				old[w.Alias] = metricValue{number: new(big.Rat).Add(old[w.Alias].number, v.number)}
				grouped[name] = old
			}
			rows = nil
			for _, row := range grouped {
				rows = append(rows, row)
			}
		default:
			return nil, fmt.Errorf("stage outside finite oracle: %T", s)
		}
	}
	result := []metricRow{}
	for _, row := range rows {
		key := []string{}
		for _, name := range w.GroupFields {
			v, ok := row[name]
			if !ok {
				return nil, fmt.Errorf("missing group output")
			}
			if v.number != nil {
				key = append(key, v.number.RatString())
			} else {
				key = append(key, v.text)
			}
		}
		v, ok := row[w.Alias]
		if !ok || v.number == nil {
			return nil, fmt.Errorf("missing sum output")
		}
		result = append(result, metricRow{key, v.number.RatString()})
	}
	metricSort(result)
	return result, nil
}
func metricSort(rows []metricRow) {
	sort.Slice(rows, func(i, j int) bool {
		a, _ := json.Marshal(rows[i])
		b, _ := json.Marshal(rows[j])
		return string(a) < string(b)
	})
}
func metricOracleCheck(q *plan.Query, w *metricOracle) error {
	got, err := metricObserve(q, w)
	if err != nil {
		return err
	}
	want := []metricRow{}
	for _, row := range w.ExpectedRows {
		n, err := metricNumber(row.Sum)
		if err != nil {
			return err
		}
		key := append([]string{}, row.Key...)
		want = append(want, metricRow{key, n.RatString()})
	}
	metricSort(want)
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("independent group/sum results differ: got %v want %v", got, want)
	}
	return nil
}

// The oracle consumes the actual output returned by the real public API.
// It never evaluates a separately constructed proposed target in this test.
func TestSigmaValueSumActualReturnedTargetPlans(t *testing.T) {
	for _, tc := range metricFixtures(t) {
		if tc.Oracle == nil {
			continue
		}
		t.Run(tc.Case, func(t *testing.T) {
			r, _ := converter.ConvertWith(tc.Request, converter.Total)
			if err := metricOracleCheck(translate.Read(tc.Request.Target, r.Output), tc.Oracle); err != nil {
				t.Fatal(err)
			}
			if err := metricShape(translate.Read(tc.Request.Source, tc.Request.Query), tc.Oracle); err != nil {
				t.Fatal("source binding: ", err)
			}
			sourceAggregate, err := metricAggregate(translate.Read(tc.Request.Source, tc.Request.Query))
			if err != nil || sourceAggregate.Aggs[0].Native != "value_sum" {
				t.Fatal("source metric provenance changed: ", err)
			}
			if err := metricBoundLiterals(translate.Read(tc.Request.Source, tc.Request.Query), tc.Oracle); err != nil {
				t.Fatal("source literal: ", err)
			}
		})
	}
}

// This validates the authored oracle/expected-target contract before production;
// it is separate from the actual-returned-plan test above and is not public GREEN.
func TestSigmaValueSumAuthoredExpectedPlans(t *testing.T) {
	for _, tc := range metricFixtures(t) {
		if tc.Oracle == nil {
			continue
		}
		t.Run(tc.Case, func(t *testing.T) {
			var r converter.Response
			if err := json.Unmarshal(tc.ExpectedResponse, &r); err != nil {
				t.Fatal(err)
			}
			if err := metricOracleCheck(translate.Read(tc.Request.Target, r.Output), tc.Oracle); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSigmaValueSumAuthoredExponentTargetSyntax(t *testing.T) {
	for _, tc := range metricFixtures(t) {
		if tc.Oracle == nil || (!strings.Contains(tc.Case, "exponent") && !strings.Contains(tc.Case, "budget-")) {
			continue
		}
		t.Run(tc.Case, func(t *testing.T) {
			var r converter.Response
			if err := json.Unmarshal(tc.ExpectedResponse, &r); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var errors []string
			if tc.Request.Target == plan.KQL {
				errors = kql.AnalyzeQueryContext(ctx, r.Output).Errors
			} else {
				errors = spl.AnalyzeQueryContext(ctx, r.Output).Errors
			}
			if len(errors) > 0 {
				t.Fatal("authored target syntax: ", errors)
			}
		})
	}
}
func metricFindFixture(t *testing.T, name string) metricFixture {
	t.Helper()
	for _, tc := range metricFixtures(t) {
		if tc.Case == name {
			return tc
		}
	}
	t.Fatal("missing fixture ", name)
	return metricFixture{}
}
func metricLastFilter(q *plan.Query) *plan.Filter {
	for i := len(q.Root.Stages) - 1; i >= 0; i-- {
		if f, ok := q.Root.Stages[i].(*plan.Filter); ok {
			return f
		}
	}
	return nil
}

func TestSigmaValueSumOracleRejectsCorruptions(t *testing.T) {
	tests := []struct {
		name, fixture string
		mutate        func(*plan.Query)
	}{
		{"count-for-sum", "metric-gt-int-to-kql", func(q *plan.Query) { a, _ := metricAggregate(q); a.Aggs[0].Fn = plan.AggCount; a.Aggs[0].Args = nil }},
		{"wrong-value-field", "metric-gt-int-to-kql", func(q *plan.Query) {
			a, _ := metricAggregate(q)
			a.Aggs[0].Args = []plan.Expr{&plan.Field{Name: "status"}}
		}},
		{"wrong-metric-alias", "binding-sum-sum1-to-kql", func(q *plan.Query) { a, _ := metricAggregate(q); a.Aggs[0].Name = "sum1" }},
		{"drop-group-key", "metric-gt-int-to-kql", func(q *plan.Query) { a, _ := metricAggregate(q); a.Keys = a.Keys[1:] }},
		{"wrong-time-bucket", "metric-gt-int-to-kql", func(q *plan.Query) {
			a, _ := metricAggregate(q)
			for _, k := range a.Keys {
				if call, ok := k.Value.(*plan.Call); ok {
					call.Args[1] = &plan.Lit{Kind: plan.Duration, Text: "2h"}
				}
			}
		}},
		{"drop-threshold", "metric-gt-int-to-kql", func(q *plan.Query) { metricLastFilter(q).Cond = &plan.Lit{Kind: plan.Bool, Text: "true"} }},
		{"wrong-threshold", "metric-gt-int-to-kql", func(q *plan.Query) { metricLastFilter(q).Cond.(*plan.Cmp).R = &plan.Lit{Kind: plan.Int, Text: "11"} }},
		{"rounded-precise-threshold", "literal-precise-to-kql", func(q *plan.Query) {
			metricLastFilter(q).Cond.(*plan.Cmp).R = &plan.Lit{Kind: plan.Float, Text: "10.5"}
		}},
		{"drop-upper-range-bound", "metric-real-range-to-kql", func(q *plan.Query) { f := metricLastFilter(q); f.Cond = f.Cond.(*plan.And).Items[0] }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := metricFindFixture(t, tc.fixture)
			var r converter.Response
			if err := json.Unmarshal(fixture.ExpectedResponse, &r); err != nil {
				t.Fatal(err)
			}
			q := translate.Read(fixture.Request.Target, r.Output)
			if err := metricOracleCheck(q, fixture.Oracle); err != nil {
				t.Fatal("uncorrupted control: ", err)
			}
			tc.mutate(q)
			if err := metricOracleCheck(q, fixture.Oracle); err == nil {
				t.Fatal("oracle accepted deliberate corruption")
			}
		})
	}
}

func TestSigmaValueSumSourceGroupingCompatibility(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "source-admission.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Fixtures []struct {
			Case   string   `json:"case"`
			Query  string   `json:"query"`
			Admit  bool     `json:"expectMetricAdmission"`
			Fields []string `json:"expectedGroupFields"`
		} `json:"fixtures"`
	}
	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 6 {
		t.Fatalf("source compatibility inventory changed: %d", len(doc.Fixtures))
	}
	for _, tc := range doc.Fixtures {
		t.Run(tc.Case, func(t *testing.T) {
			q := translate.Read(plan.Sigma, tc.Query)
			var aggregate *plan.Aggregate
			for _, stage := range q.Root.Stages {
				if a, ok := stage.(*plan.Aggregate); ok {
					aggregate = a
				}
			}
			if (aggregate != nil) != tc.Admit {
				t.Fatalf("source grouping admission: got %t want %t", aggregate != nil, tc.Admit)
			}
			if aggregate == nil {
				return
			}
			if len(aggregate.Aggs) != 1 || aggregate.Aggs[0].Fn != plan.AggSum {
				t.Fatal("wrong metric")
			}
			var fields []string
			for _, key := range aggregate.Keys {
				if key.Value == nil {
					fields = append(fields, key.Name)
				}
			}
			if len(fields) != len(tc.Fields) {
				t.Fatal("group field count differs")
			}
			for i, field := range fields {
				if field != tc.Fields[i] {
					t.Fatal("group field differs")
				}
			}
		})
	}
}
