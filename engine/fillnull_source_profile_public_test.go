package converter

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Marker spellings and these complete expectations were frozen before repair.
// Compatibility grades are preserved, not reinterpreted as vendor proof.
//
//go:embed testdata/fillnull_source_profile_future.json
var fillnullSourceProfileJSON []byte

type fillnullSourceProfileFixture struct {
	Case                        string          `json:"case"`
	Request                     Request         `json:"request"`
	ExpectedResponse            json.RawMessage `json:"expectedResponse"`
	ExpectedOutcome             json.RawMessage `json:"expectedOutcome"`
	ExpectedSourceCoalesceCalls json.RawMessage `json:"expectedSourceCoalesceCalls"`
	ExpectedSPLWrite            json.RawMessage `json:"expectedSPLWrite"`
	StrictReadback              bool            `json:"strictReadback"`
}

func fillnullSourceProfileFixtures(t *testing.T) []fillnullSourceProfileFixture {
	t.Helper()
	var doc struct {
		Fixtures []fillnullSourceProfileFixture `json:"fixtures"`
	}
	if err := json.Unmarshal(fillnullSourceProfileJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 6 {
		t.Fatalf("source profile inventory changed: %d", len(doc.Fixtures))
	}
	return doc.Fixtures
}

func fillnullSourceProfileValue(t *testing.T, b []byte) any {
	t.Helper()
	var value any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func fillnullSourceProfileEqual(t *testing.T, what string, actual any, expected json.RawMessage) {
	t.Helper()
	b, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fillnullSourceProfileValue(t, b), fillnullSourceProfileValue(t, expected)) {
		t.Errorf("complete %s differs\nactual: %s\nexpected: %s", what, b, expected)
	}
}

func TestFillnullSourceProfilePublicResponsesAndOutcomes(t *testing.T) {
	var captures []map[string]any
	for _, tc := range fillnullSourceProfileFixtures(t) {
		t.Run(tc.Case, func(t *testing.T) {
			response, outcome := ConvertWith(tc.Request, Total)
			fillnullSourceProfileEqual(t, "Response", response, tc.ExpectedResponse)
			fillnullSourceProfileEqual(t, "Outcome", outcome, tc.ExpectedOutcome)
			captures = append(captures, map[string]any{"case": tc.Case, "request": tc.Request, "response": response, "outcome": outcome})
		})
	}
	if path := os.Getenv("FILLNULL_SOURCE_PROFILE_JSONL"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, capture := range captures {
			if err := json.NewEncoder(f).Encode(capture); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFillnullSourceProfileReaderProvenance(t *testing.T) {
	for _, tc := range fillnullSourceProfileFixtures(t) {
		t.Run(tc.Case, func(t *testing.T) {
			source := translate.Read(tc.Request.Source, tc.Request.Query)
			var calls []*plan.Call
			for _, p := range plan.Pipelines(source) {
				for _, stage := range p.Stages {
					for _, e := range plan.StageExprs(stage) {
						plan.Walk(e, func(node plan.Expr) {
							if call, ok := node.(*plan.Call); ok && call.Fn == plan.FnCoalesce {
								calls = append(calls, call)
							}
						})
					}
				}
			}
			// Expected Native is the literal source marker fillnull_value for
			// tstats, not a production constant used as its own oracle.
			fillnullSourceProfileEqual(t, "source Fn/Lang/args/spans/native profile", calls, tc.ExpectedSourceCoalesceCalls)
		})
	}
}

func TestFillnullSourceProfileSPLWriter(t *testing.T) {
	count := 0
	for _, tc := range fillnullSourceProfileFixtures(t) {
		if len(tc.ExpectedSPLWrite) == 0 {
			continue
		}
		count++
		t.Run(tc.Case, func(t *testing.T) {
			source := translate.Read(tc.Request.Source, tc.Request.Query)
			result := translate.Write(plan.SPL, source)
			fillnullSourceProfileEqual(t, "SPL writer Result", result, tc.ExpectedSPLWrite)
			target := translate.Read(plan.SPL, result.Text)
			if plan.Canon(source, plan.Loose{}) != plan.Canon(target, plan.Loose{}) {
				t.Fatal("SPL source reconstruction changed strict read-back")
			}
		})
	}
	if count != 1 {
		t.Fatalf("direct SPL writer inventory changed: %d", count)
	}
}

func TestFillnullSourceProfileStrictReadback(t *testing.T) {
	count := 0
	for _, tc := range fillnullSourceProfileFixtures(t) {
		if !tc.StrictReadback {
			continue
		}
		count++
		t.Run(tc.Case, func(t *testing.T) {
			response, _ := ConvertWith(tc.Request, Total)
			source := translate.Read(tc.Request.Source, tc.Request.Query)
			target := translate.Read(tc.Request.Target, response.Output)
			if plan.Canon(source, plan.Loose{}) != plan.Canon(target, plan.Loose{}) {
				t.Fatal("strict read-back changed")
			}
		})
	}
	if count != 5 {
		t.Fatalf("strict compatibility inventory changed: %d", count)
	}
}
