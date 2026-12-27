package sigma_valuesum_spec

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Appends the wrong-comparison obligation to the original nine corruptions.
// The independent B rows sum to exactly 10.5, so gt -> gte changes the result
// even though the measured field, threshold value, grouping and alias stay put.
func TestSigmaValueSumOracleRejectsWrongComparison(t *testing.T) {
	for _, target := range []string{plan.KQL, plan.SPL} {
		t.Run(target, func(t *testing.T) {
			fixture := metricFindFixture(t, "metric-gt-float-to-"+target)
			if fixture.Oracle == nil || len(fixture.Oracle.GroupFields) != 1 || fixture.Oracle.GroupFields[0] != "SourceIP" {
				t.Fatal("missing independently grouped metric fixture")
			}
			boundary, err := metricNumber("10.5")
			if err != nil {
				t.Fatal(err)
			}
			sum, count := new(big.Rat), 0
			for _, row := range fixture.Oracle.InputRows {
				if row["status"] != "200" || row["SourceIP"] != "B" {
					continue
				}
				value, err := metricNumber(row[fixture.Oracle.Field])
				if err != nil {
					t.Fatal(err)
				}
				sum.Add(sum, value)
				count++
			}
			if count != 2 || sum.Cmp(boundary) != 0 {
				t.Fatal("independent B rows no longer establish the exact 10.5 boundary")
			}
			for _, row := range fixture.Oracle.ExpectedRows {
				if len(row.Key) == 1 && row.Key[0] == "B" {
					t.Fatal("independent gt expectation wrongly includes the equality boundary")
				}
			}
			var expected struct {
				Output string `json:"output"`
			}
			if err := json.Unmarshal(fixture.ExpectedResponse, &expected); err != nil {
				t.Fatal(err)
			}
			q := translate.Read(target, expected.Output)
			if err := metricOracleCheck(q, fixture.Oracle); err != nil {
				t.Fatal("uncorrupted authored control: ", err)
			}
			filter := metricLastFilter(q)
			if filter == nil {
				t.Fatal("authored metric threshold is absent")
			}
			comparison, ok := filter.Cond.(*plan.Cmp)
			if !ok || comparison.Op != plan.Gt {
				t.Fatal("authored control is not a strict greater-than comparison")
			}
			row := metricRecord{fixture.Oracle.Alias: metricValue{number: boundary}}
			before, err := metricPredicate(filter.Cond, row)
			if err != nil || before {
				t.Fatal("strict gt must exclude the independently derived equality boundary: ", err)
			}
			comparison.Op = plan.Ge
			after, err := metricPredicate(filter.Cond, row)
			if err != nil || !after {
				t.Fatal("corrupted gte must include the same equality boundary: ", err)
			}
			if err := metricOracleCheck(q, fixture.Oracle); err == nil {
				t.Fatal("oracle accepted the deliberately corrupted comparison")
			} else {
				t.Logf("independent B sum=10.5: gt excludes it, corrupted gte includes it; oracle rejected: %v", err)
			}
		})
	}
}
