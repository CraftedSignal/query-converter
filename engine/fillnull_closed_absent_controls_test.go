package converter

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

//go:embed testdata/fillnull_closed_absent_controls_future.json
var fillnullClosedAbsentControlsJSON []byte

type fillnullClosedAbsentControlsDoc struct {
	Fixtures       []fillnullClosedAbsentFixture `json:"fixtures"`
	ReusedControls []string                      `json:"reusedControls"`
}

func fillnullClosedAbsentControls(t *testing.T) fillnullClosedAbsentControlsDoc {
	t.Helper()
	var doc fillnullClosedAbsentControlsDoc
	if err := json.Unmarshal(fillnullClosedAbsentControlsJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 2 || len(doc.ReusedControls) != 6 {
		t.Fatalf("control inventory changed: new=%d reused=%d", len(doc.Fixtures), len(doc.ReusedControls))
	}
	return doc
}

func closedAbsentTargetMatches(t *testing.T, output string, input []map[string]any, sourceColumns, outputColumns []string, expected []map[string]any) bool {
	t.Helper()
	query := translate.Read(plan.KQL, output)
	if query.Draft || query.Root == nil || query.Root.Source == nil || query.Root.Source.Kind != plan.SourceRows || !reflect.DeepEqual(query.Root.Source.Names, sourceColumns) {
		return false
	}
	var gotColumns []string
	for _, stage := range query.Root.Stages {
		projection, ok := stage.(*plan.Project)
		if !ok {
			continue
		}
		for _, col := range projection.Cols {
			gotColumns = append(gotColumns, col.Name)
		}
	}
	if !reflect.DeepEqual(gotColumns, outputColumns) {
		return false
	}
	return reflect.DeepEqual(fillnullTargetRows(t, output, input), expected)
}

func TestFillnullClosedAbsentControlPublicResponsesAndOutcomes(t *testing.T) {
	for _, tc := range fillnullClosedAbsentControls(t).Fixtures {
		t.Run(tc.Case, func(t *testing.T) {
			response, outcome := ConvertWith(tc.Request, Total)
			rb, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			ob, err := json.Marshal(outcome)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fillnullJSON(t, rb), fillnullJSON(t, tc.ExpectedResponse)) {
				t.Errorf("complete Response differs\nactual: %s\nexpected: %s", rb, tc.ExpectedResponse)
			}
			if !reflect.DeepEqual(fillnullJSON(t, ob), fillnullJSON(t, tc.ExpectedOutcome)) {
				t.Errorf("complete Outcome differs\nactual: %s\nexpected: %s", ob, tc.ExpectedOutcome)
			}
			var expectedOutput struct {
				Output string `json:"output"`
			}
			if err := json.Unmarshal(tc.ExpectedResponse, &expectedOutput); err != nil {
				t.Fatal(err)
			}
			if !closedAbsentTargetMatches(t, response.Output, tc.InputRows, sourceColumns(tc.Case), tc.ExpectedColumns, tc.ExpectedRows) {
				t.Errorf("actual target AST does not preserve independent columns and rows")
			}
			if !closedAbsentTargetMatches(t, expectedOutput.Output, tc.InputRows, sourceColumns(tc.Case), tc.ExpectedColumns, tc.ExpectedRows) {
				t.Fatal("authored expected target does not satisfy its independent row/column oracle")
			}
		})
	}
}

func sourceColumns(caseName string) []string {
	if caseName == "closed-source-keeps-existing-and-creates-absent-field" {
		return []string{"marker", "existing"}
	}
	return []string{"marker"}
}

func TestFillnullClosedAbsentIndependentOracleRejectsCorruptions(t *testing.T) {
	tc := fillnullClosedAbsentControls(t).Fixtures[0]
	var expectedOutput struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(tc.ExpectedResponse, &expectedOutput); err != nil {
		t.Fatal(err)
	}
	if !closedAbsentTargetMatches(t, expectedOutput.Output, tc.InputRows, sourceColumns(tc.Case), tc.ExpectedColumns, tc.ExpectedRows) {
		t.Fatal("independent target-row and output-column check rejected the authored oracle")
	}

	wrongLiteral := strings.Replace(expectedOutput.Output, `password = "x"`, `password = "wrong"`, 1)
	if wrongLiteral == expectedOutput.Output || closedAbsentTargetMatches(t, wrongLiteral, tc.InputRows, sourceColumns(tc.Case), tc.ExpectedColumns, tc.ExpectedRows) {
		t.Fatal("independent target-row check accepted a wrong created-field literal")
	}
	missingColumn := strings.Replace(expectedOutput.Output, "| project marker, password, account", "| project marker, password", 1)
	if missingColumn == expectedOutput.Output || closedAbsentTargetMatches(t, missingColumn, tc.InputRows, sourceColumns(tc.Case), tc.ExpectedColumns, tc.ExpectedRows) {
		t.Fatal("independent output-column check accepted a missing target column")
	}
}

func TestFillnullClosedAbsentReusesFrozenExistingControls(t *testing.T) {
	doc := fillnullClosedAbsentControls(t)
	byName := map[string]fillnullFixture{}
	for _, tc := range fillnullFixtures(t) {
		byName[tc.Case] = tc
	}
	for _, name := range doc.ReusedControls {
		t.Run(name, func(t *testing.T) {
			tc, ok := byName[name]
			if !ok {
				t.Fatalf("referenced existing oracle %q is missing", name)
			}
			response, outcome := ConvertWith(tc.Request, Total)
			rb, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			ob, err := json.Marshal(outcome)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fillnullJSON(t, rb), fillnullJSON(t, tc.ExpectedResponse)) {
				t.Errorf("complete reused Response differs\nactual: %s\nexpected: %s", rb, tc.ExpectedResponse)
			}
			if !reflect.DeepEqual(fillnullJSON(t, ob), fillnullJSON(t, tc.ExpectedOutcome)) {
				t.Errorf("complete reused Outcome differs\nactual: %s\nexpected: %s", ob, tc.ExpectedOutcome)
			}
		})
	}
}
