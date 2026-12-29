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

// Independently authored bytes are frozen before production or semantic RED.
//
//go:embed testdata/fillnull_future.json
var fillnullFutureJSON []byte

type fillnullFixture struct {
	Case             string          `json:"case"`
	Request          Request         `json:"request"`
	ExpectedResponse json.RawMessage `json:"expectedResponse"`
	ExpectedOutcome  json.RawMessage `json:"expectedOutcome"`
	StrictReadback   bool            `json:"strictReadback"`
	Rows             []struct {
		Input          map[string]any `json:"input"`
		ExpectedSource map[string]any `json:"expectedSource"`
		ExpectedTarget map[string]any `json:"expectedTarget"`
	} `json:"rows"`
}

func fillnullFixtures(t *testing.T) []fillnullFixture {
	t.Helper()
	var doc struct {
		Fixtures []fillnullFixture `json:"fixtures"`
	}
	if err := json.Unmarshal(fillnullFutureJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 16 {
		t.Fatalf("fillnull fixture inventory changed: %d", len(doc.Fixtures))
	}
	return doc.Fixtures
}

func fillnullJSON(t *testing.T, b []byte) any {
	t.Helper()
	var x any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&x); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestNamedFillnullFutureFullResponsesAndOutcomes(t *testing.T) {
	var captures []map[string]any
	for _, tc := range fillnullFixtures(t) {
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
			captures = append(captures, map[string]any{"case": tc.Case, "request": tc.Request, "response": response, "outcome": outcome})
		})
	}
	if path := os.Getenv("FILLNULL_PARITY_JSONL"); path != "" {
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

func TestNamedFillnullFutureStrictReadback(t *testing.T) {
	count := 0
	for _, tc := range fillnullFixtures(t) {
		if !tc.StrictReadback {
			continue
		}
		count++
		t.Run(tc.Case, func(t *testing.T) {
			response, _ := ConvertWith(tc.Request, Total)
			source := translate.Read(plan.SPL, tc.Request.Query)
			target := translate.Read(plan.KQL, response.Output)
			want, got := plan.Canon(source, plan.Loose{}), plan.Canon(target, plan.Loose{})
			if want != got {
				t.Errorf("strict read-back differs\nsource: %s\ntarget: %s", want, got)
			}
		})
	}
	if count != 6 {
		t.Fatalf("strict inventory changed: %d", count)
	}
}

func fillnullTargetRows(t *testing.T, output string, input []map[string]any) []map[string]any {
	t.Helper()
	q := translate.Read(plan.KQL, output)
	if q.Draft || q.Root == nil {
		t.Fatal("actual target unread")
	}
	for _, o := range plan.Opaques(q) {
		if o.Reason.Lossy() {
			t.Fatal("actual native target contains a lossy node")
		}
	}
	rows := make([]map[string]any, len(input))
	for i, row := range input {
		rows[i] = map[string]any{}
		for k, v := range row {
			rows[i][k] = v
		}
	}
	var value func(plan.Expr, map[string]any) any
	value = func(e plan.Expr, row map[string]any) any {
		switch x := e.(type) {
		case *plan.Lit:
			if x.Kind == plan.String {
				return x.Text
			}
		case *plan.Field:
			if v, ok := row[x.Name]; ok {
				return v
			}
		case *plan.Call:
			// Documented KQL two-string coalesce with a nonempty fallback.
			// Evaluate the old emitted operation so RED reports its wrong
			// value, rather than rejecting that operation as unmodelled.
			if x.Fn == plan.FnCoalesce && len(x.Args) == 2 {
				first, firstOK := value(x.Args[0], row).(string)
				fallback, fallbackOK := value(x.Args[1], row).(string)
				if firstOK && fallbackOK && fallback != "" {
					if first != "" {
						return first
					}
					return fallback
				}
			}
		}
		t.Fatalf("outside independent string target model: %T", e)
		return nil
	}
	if s := q.Root.Source; s != nil && s.Kind == plan.SourceRows {
		actual := make([]map[string]any, len(s.Rows))
		for i, row := range s.Rows {
			actual[i] = map[string]any{}
			for k, name := range s.Names {
				actual[i][name] = value(row[k], nil)
			}
		}
		if !reflect.DeepEqual(actual, rows) {
			t.Fatal("actual literal target rows differ from independent input")
		}
	}
	for _, stage := range q.Root.Stages {
		switch x := stage.(type) {
		case *plan.Extend:
			if x.Sequential {
				t.Fatal("unexpected sequential target Extend")
			}
			for _, row := range rows {
				next := map[string]any{}
				for _, a := range x.Sets {
					next[a.Name] = value(a.Value, row)
				}
				for k, v := range next {
					row[k] = v
				}
			}
		case *plan.Project:
			if x.Mode != plan.Keep {
				t.Fatal("unexpected projection mode")
			}
			for i, row := range rows {
				next := map[string]any{}
				for _, col := range x.Cols {
					if col.From != nil || col.Glob {
						t.Fatal("unexpected computed projection")
					}
					next[col.Name] = row[col.Name]
				}
				rows[i] = next
			}
		case *plan.Opaque:
			if x.Reason != plan.NoEffect {
				t.Fatal("unexpected opaque stage")
			}
		default:
			t.Fatalf("outside native identity profile: %T", stage)
		}
	}
	return rows
}

func TestNamedFillnullFutureIndependentNativeRows(t *testing.T) {
	count := 0
	for _, tc := range fillnullFixtures(t) {
		if len(tc.Rows) == 0 {
			continue
		}
		var input, want []map[string]any
		for _, row := range tc.Rows {
			count++
			if !reflect.DeepEqual(row.ExpectedSource, row.ExpectedTarget) {
				t.Fatal("independent native row disagreement")
			}
			input = append(input, row.Input)
			want = append(want, row.ExpectedSource)
		}
		response, _ := ConvertWith(tc.Request, Total)
		actual := fillnullTargetRows(t, response.Output, input)
		if !reflect.DeepEqual(actual, want) {
			t.Errorf("%s: actual=%v independent source=%v", tc.Case, actual, want)
		}
	}
	if count != 8 {
		t.Fatalf("native row inventory changed: %d", count)
	}
}
