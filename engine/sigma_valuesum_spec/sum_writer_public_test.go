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
	sigma "github.com/craftedsignal/sigma-parser"
)

type sumWriterFixture struct {
	metricFixture
	SourceAlias string `json:"sourceAlias"`
}

func sumWriterFixtures(t *testing.T) []sumWriterFixture {
	t.Helper()
	_, p, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(p), "sum-writer-future.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Fixtures []sumWriterFixture `json:"fixtures"`
	}
	if err = json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Fixtures) != 71 {
		t.Fatalf("unexpected inventory: %d", len(f.Fixtures))
	}
	return f.Fixtures
}
func sumWriterSourceOracle(f sumWriterFixture) *metricOracle {
	w := *f.Oracle
	w.Alias = f.SourceAlias
	return &w
}

func TestSumWriterPublicEnvelopes(t *testing.T) {
	for _, f := range sumWriterFixtures(t) {
		t.Run(f.Case, func(t *testing.T) {
			response, outcome := converter.ConvertWith(f.Request, converter.Total)
			metricEqual(t, "Response", response, f.ExpectedResponse)
			metricEqual(t, "Outcome", outcome, f.ExpectedOutcome)
			if f.Oracle != nil {
				complete, diag := converter.CheckCompleteness(f.Request.Source, f.Request.Query)
				if !complete || len(diag) != 0 || response.Reportable {
					t.Errorf("source completeness/reportability: %v %v %v", complete, diag, response.Reportable)
				}
			}
		})
	}
}
func TestSumWriterActualPlanFiniteOracle(t *testing.T) {
	for _, f := range sumWriterFixtures(t) {
		if f.Oracle == nil {
			continue
		}
		t.Run(f.Case, func(t *testing.T) {
			source := translate.Read(f.Request.Source, f.Request.Query)
			if err := metricOracleCheck(source, sumWriterSourceOracle(f)); err != nil {
				t.Fatal("source facts: ", err)
			}
			response, _ := converter.ConvertWith(f.Request, converter.Total)
			target := translate.Read(plan.Sigma, response.Output)
			if err := metricOracleCheck(target, f.Oracle); err != nil {
				t.Fatal("actual target: ", err)
			}
			parsed := sigma.ExtractFile(response.Output)
			if len(parsed.Errors) > 0 || len(parsed.Correlations) != 1 {
				t.Fatalf("compiled native target: %+v", parsed)
			}
		})
	}
}
func TestSumWriterAuthoredPlans(t *testing.T) {
	for _, f := range sumWriterFixtures(t) {
		if f.Oracle == nil {
			continue
		}
		t.Run(f.Case, func(t *testing.T) {
			var response converter.Response
			if err := json.Unmarshal(f.ExpectedResponse, &response); err != nil {
				t.Fatal(err)
			}
			if err := metricOracleCheck(translate.Read(plan.Sigma, response.Output), f.Oracle); err != nil {
				t.Fatal(err)
			}
			parsed := sigma.ExtractFile(response.Output)
			if len(parsed.Errors) > 0 || len(parsed.Correlations) != 1 {
				t.Fatalf("authored native target: %+v", parsed)
			}
		})
	}
}
func TestSumWriterOracleRejectsCorruptions(t *testing.T) {
	var selected *sumWriterFixture
	for _, f := range sumWriterFixtures(t) {
		if strings.HasPrefix(f.Case, "kql-gt-10.5-lte-10.5-SourceIP-total-") {
			x := f
			selected = &x
			break
		}
	}
	if selected == nil {
		t.Fatal("missing range control")
	}
	var response converter.Response
	if err := json.Unmarshal(selected.ExpectedResponse, &response); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		mutate func(*plan.Query)
	}{
		{"field", func(q *plan.Query) {
			a, _ := metricAggregate(q)
			a.Aggs[0].Args = []plan.Expr{&plan.Field{Name: "status"}}
		}},
		{"result-owner", func(q *plan.Query) { a, _ := metricAggregate(q); a.Aggs[0].Name = "sum1" }},
		{"group-owner", func(q *plan.Query) { a, _ := metricAggregate(q); a.Keys[0].Name = "sum" }},
		{"operator", func(q *plan.Query) { f := metricLastFilter(q); f.Cond.(*plan.And).Items[0].(*plan.Cmp).Op = plan.Ge }},
		{"boolean", func(q *plan.Query) {
			f := metricLastFilter(q)
			and := f.Cond.(*plan.And)
			f.Cond = &plan.Or{Items: and.Items}
		}},
		{"sign", func(q *plan.Query) {
			f := metricLastFilter(q)
			c := f.Cond.(*plan.And).Items[0].(*plan.Cmp)
			c.R = &plan.Neg{X: c.R}
		}},
		{"value", func(q *plan.Query) {
			f := metricLastFilter(q)
			f.Cond.(*plan.And).Items[0].(*plan.Cmp).R = &plan.Lit{Kind: plan.Float, Text: "11.5"}
		}},
		{"kind", func(q *plan.Query) {
			f := metricLastFilter(q)
			f.Cond.(*plan.And).Items[0].(*plan.Cmp).R = &plan.Lit{Kind: plan.Int, Text: "10"}
		}},
		{"window", func(q *plan.Query) {
			a, _ := metricAggregate(q)
			for _, k := range a.Keys {
				if c, ok := k.Value.(*plan.Call); ok {
					c.Args[1] = &plan.Lit{Kind: plan.Duration, Text: "2h"}
				}
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := translate.Read(plan.Sigma, response.Output)
			if err := metricOracleCheck(q, selected.Oracle); err != nil {
				t.Fatal("control: ", err)
			}
			c.mutate(q)
			if err := metricOracleCheck(q, selected.Oracle); err == nil {
				t.Fatal(fmt.Sprintf("accepted corruption %s", c.name))
			}
		})
	}
}

// A type-only corruption must fail even when the exact numeric value is unchanged.
func TestSumWriterOracleRejectsSameValueKindCorruption(t *testing.T) {
	for _, f := range sumWriterFixtures(t) {
		if f.Case != "kql-gt-10.0-SourceIP-total-bytes_sent" {
			continue
		}
		var response converter.Response
		if err := json.Unmarshal(f.ExpectedResponse, &response); err != nil {
			t.Fatal(err)
		}
		q := translate.Read(plan.Sigma, response.Output)
		if err := metricOracleCheck(q, f.Oracle); err != nil {
			t.Fatal("control: ", err)
		}
		metricLastFilter(q).Cond.(*plan.Cmp).R = &plan.Lit{Kind: plan.Int, Text: "10"}
		if err := metricOracleCheck(q, f.Oracle); err == nil {
			t.Fatal("accepted same-value float to integer corruption")
		}
		return
	}
	t.Fatal("missing integral-float control")
}

// The multirow profile has two groups, multiple events, and two time bins.
func TestSumWriterMultirowOracleRejectsCorruptions(t *testing.T) {
	for _, fixture := range sumWriterFixtures(t) {
		if fixture.Case != "multirow-kql" && fixture.Case != "multirow-spl" {
			continue
		}
		t.Run(fixture.Case, func(t *testing.T) {
			var response converter.Response
			if err := json.Unmarshal(fixture.ExpectedResponse, &response); err != nil {
				t.Fatal(err)
			}
			cases := []struct {
				name   string
				mutate func(*plan.Query)
			}{
				{"group", func(q *plan.Query) { a, _ := metricAggregate(q); a.Keys[0].Name = "wrong_group" }},
				{"window", func(q *plan.Query) {
					a, _ := metricAggregate(q)
					for _, k := range a.Keys {
						if c, ok := k.Value.(*plan.Call); ok {
							c.Args[1] = &plan.Lit{Kind: plan.Duration, Text: "2h"}
						}
					}
				}},
				{"boolean", func(q *plan.Query) {
					f := metricLastFilter(q)
					and := f.Cond.(*plan.And)
					f.Cond = &plan.Or{Items: and.Items}
				}},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					q := translate.Read(plan.Sigma, response.Output)
					if err := metricOracleCheck(q, fixture.Oracle); err != nil {
						t.Fatal("control: ", err)
					}
					c.mutate(q)
					if err := metricOracleCheck(q, fixture.Oracle); err == nil {
						t.Fatal("accepted " + c.name + " corruption")
					}
				})
			}
		})
	}
}
