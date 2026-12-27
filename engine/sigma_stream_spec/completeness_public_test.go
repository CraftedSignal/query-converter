package sigma_stream_spec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
)

type fixture struct {
	Case                 string            `json:"case"`
	Mode                 string            `json:"mode"`
	Request              converter.Request `json:"request"`
	ExpectedCompleteness struct {
		Complete    bool                   `json:"complete"`
		Diagnostics []converter.Diagnostic `json:"diagnostics"`
	} `json:"expectedCompleteness"`
	ExpectedResponse json.RawMessage `json:"expectedResponse"`
	ExpectedOutcome  json.RawMessage `json:"expectedOutcome"`
}

func equalJSON(t *testing.T, name string, got any, want json.RawMessage) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(b []byte) any {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(b), decode(want)) {
		t.Errorf("%s differs\nactual: %s\nexpected: %s", name, b, want)
	}
}

func TestCompletenessPublicEnvelopes(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	for _, file := range []struct {
		name  string
		count int
	}{{"stream-future.json", 16}, {"extra-future.json", 11}} {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(here), file.name))
		if err != nil {
			t.Fatal(err)
		}
		var data struct {
			Fixtures []fixture `json:"fixtures"`
		}
		if err := json.Unmarshal(b, &data); err != nil {
			t.Fatal(err)
		}
		if len(data.Fixtures) != file.count {
			t.Fatalf("%s: got %d cases, want %d", file.name, len(data.Fixtures), file.count)
		}
		for _, f := range data.Fixtures {
			t.Run(f.Case, func(t *testing.T) {
				complete, diagnostics := converter.CheckCompleteness(f.Request.Source, f.Request.Query)
				if complete != f.ExpectedCompleteness.Complete || !reflect.DeepEqual(diagnostics, f.ExpectedCompleteness.Diagnostics) {
					t.Errorf("completeness = %v, %+v; want %v, %+v", complete, diagnostics, f.ExpectedCompleteness.Complete, f.ExpectedCompleteness.Diagnostics)
				}
				mode := converter.Total
				switch f.Mode {
				case "", "Total":
				case "ProvenFirst":
					mode = converter.ProvenFirst
				case "TotalOnly":
					mode = converter.TotalOnly
				default:
					t.Fatalf("unknown mode %q", f.Mode)
				}
				response, outcome := converter.ConvertWith(f.Request, mode)
				equalJSON(t, "Response", response, f.ExpectedResponse)
				equalJSON(t, "Outcome", outcome, f.ExpectedOutcome)
			})
		}
	}
}
