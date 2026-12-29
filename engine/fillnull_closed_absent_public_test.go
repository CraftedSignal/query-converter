package converter

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

//go:embed testdata/fillnull_closed_absent_future.json
var fillnullClosedAbsentJSON []byte

type fillnullClosedAbsentFixture struct {
	Case             string           `json:"case"`
	Request          Request          `json:"request"`
	ExpectedResponse json.RawMessage  `json:"expectedResponse"`
	ExpectedOutcome  json.RawMessage  `json:"expectedOutcome"`
	InputRows        []map[string]any `json:"inputRows"`
	ExpectedRows     []map[string]any `json:"expectedRows"`
	ExpectedColumns  []string         `json:"expectedColumns"`
}

func fillnullClosedAbsentFixtureForTest(t *testing.T) fillnullClosedAbsentFixture {
	t.Helper()
	var fixture fillnullClosedAbsentFixture
	if err := json.Unmarshal(fillnullClosedAbsentJSON, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Case != "closed-source-creates-one-absent-named-field" {
		t.Fatalf("unexpected oracle case: %q", fixture.Case)
	}
	return fixture
}

func TestFillnullClosedAbsentPublicOracle(t *testing.T) {
	tc := fillnullClosedAbsentFixtureForTest(t)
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

	query := translate.Read(plan.KQL, response.Output)
	if query.Draft || query.Root == nil || query.Root.Source == nil || query.Root.Source.Kind != plan.SourceRows {
		t.Fatal("target must retain a readable literal row source")
	}
	if !reflect.DeepEqual(query.Root.Source.Names, []string{"marker"}) {
		t.Fatalf("target source columns = %v, want [marker]", query.Root.Source.Names)
	}
	var columns []string
	for _, stage := range query.Root.Stages {
		if projection, ok := stage.(*plan.Project); ok {
			for _, col := range projection.Cols {
				columns = append(columns, col.Name)
			}
		}
	}
	if !reflect.DeepEqual(columns, tc.ExpectedColumns) {
		t.Fatalf("target output columns = %v, want %v", columns, tc.ExpectedColumns)
	}
	if rows := fillnullTargetRows(t, response.Output, tc.InputRows); !reflect.DeepEqual(rows, tc.ExpectedRows) {
		t.Errorf("target rows = %#v, want %#v", rows, tc.ExpectedRows)
	}
}
