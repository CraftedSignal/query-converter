package extremal_projection_spec_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	c "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// These complete public envelopes were frozen before production edits. The
// positional tuple and selected-row expectations come from Microsoft docs and
// a separately pinned language-service binding probe, not converter readback.
// See the retained oracle/RED in kql-extremal-row-expressions-20261227.
func TestExplicitExtremalTupleProjection(t *testing.T) {
	type fixture struct {
		ID, Query string
		Response  c.Response
		Outcome   *translate.Outcome
	}
	b, err := os.ReadFile("future.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	var captures []fixture
	for _, want := range cases {
		t.Run(want.ID, func(t *testing.T) {
			q := kql.Read(want.Query)
			before := plan.Dump(q)
			prepared := plan.InlineLets(q).Query
			preparedBefore := plan.Dump(prepared)
			_ = spl.Write(prepared)
			if before != plan.Dump(q) || preparedBefore != plan.Dump(prepared) {
				t.Error("writer mutated source or prepared plan")
			}
			if err := plan.Coverage(q); err != nil {
				t.Errorf("source coverage: %v", err)
			}
			r, o := c.ConvertWith(c.Request{Source: plan.KQL, Target: plan.SPL, Query: want.Query}, c.Total)
			got := fixture{want.ID, want.Query, r, o}
			captures = append(captures, got)
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.MarshalIndent(got, "", "  ")
				wb, _ := json.MarshalIndent(want, "", "  ")
				t.Errorf("full public envelope:\n%s\nwant:\n%s", gb, wb)
			}
		})
	}
	if path := os.Getenv("EXTREMAL_CAPTURE_PATH"); path != "" {
		data, err := json.MarshalIndent(captures, "", "  ")
		if err == nil {
			err = os.WriteFile(path, append(data, '\n'), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}
