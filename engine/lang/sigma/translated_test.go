package sigma_test

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// A rule whose rows are right reads back as the query it was written from. The
// note on missing fields stands where the rule treats a missing field as Kusto
// does, and not otherwise.
func TestNegatedLengthsConfirmed(t *testing.T) {
	for query, missing := range map[string]bool{
		"T | where not(strlen(a) < 5 or b > 3)":              false,
		"T | where not(strlen(a) > 0)":                       true,
		"T | where not(strlen(a) > 4 and b > 3)":             true,
		`T | where not(b contains "x" or strlen(a) > 4)`:     true,
		"T | where not(b between (1 .. 5) or strlen(a) > 4)": true,
		"T | where not(not(b > 3) or strlen(a) > 4)":         true,
		"T | where strlen(a) == 0":                           true,
	} {
		noted := map[string]bool{}
		for _, n := range translate.Translate(plan.KQL, plan.Sigma, query, nil).Notes {
			noted[n.Code] = true
		}
		if noted[plan.NoteNotConfirmed] || noted[plan.NoteMissingValues] != missing {
			t.Errorf("%s: %v", query, noted)
		}
	}
}
