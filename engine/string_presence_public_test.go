package converter

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Original bytes are retained outside C before formatting or implementation.
//
//go:embed testdata/string_presence_future.json
var stringPresenceFutureJSON []byte

type stringPresenceFutureFixture struct {
	Case           string          `json:"case"`
	Request        Request         `json:"request"`
	Expected       json.RawMessage `json:"expected"`
	StrictReadback bool            `json:"strictReadback"`
	Rows           []struct {
		Case           string         `json:"case"`
		TargetInput    map[string]any `json:"targetInput"`
		ExpectedSource any            `json:"expectedSource"`
		ExpectedTarget any            `json:"expectedTarget"`
	} `json:"rows"`
}

func stringPresenceFixtures(t *testing.T) []stringPresenceFutureFixture {
	t.Helper()
	var doc struct {
		Fixtures []stringPresenceFutureFixture `json:"fixtures"`
	}
	if err := json.Unmarshal(stringPresenceFutureJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 65 {
		t.Fatalf("fixture inventory changed: %d", len(doc.Fixtures))
	}
	return doc.Fixtures
}

func stringPresenceJSON(t *testing.T, data []byte) any {
	t.Helper()
	var out any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStringPresenceFutureFullResponses(t *testing.T) {
	var captures []map[string]any
	for _, tc := range stringPresenceFixtures(t) {
		t.Run(tc.Case, func(t *testing.T) {
			got := Convert(tc.Request)
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stringPresenceJSON(t, data), stringPresenceJSON(t, tc.Expected)) {
				t.Errorf("complete response differs\nactual: %s\nexpected: %s", data, tc.Expected)
			}
			captures = append(captures, map[string]any{"case": tc.Case, "request": tc.Request, "response": got})
		})
	}
	if path := os.Getenv("STRING_PRESENCE_PARITY_JSONL"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, row := range captures {
			if err := json.NewEncoder(f).Encode(row); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStringPresenceFutureStrictReadback(t *testing.T) {
	for _, tc := range stringPresenceFixtures(t) {
		if !tc.StrictReadback {
			continue
		}
		t.Run(tc.Case, func(t *testing.T) {
			got := Convert(tc.Request)
			source := translate.Read(plan.SPL, tc.Request.Query)
			back := translate.Read(plan.KQL, got.Output)
			// Deliberately no Loose.Empty, Missing or other comparator lens.
			want, have := plan.Canon(source, plan.Loose{}), plan.Canon(back, plan.Loose{})
			if want != have {
				t.Errorf("strict read-back differs\nsource: %s\ntarget: %s\noutput: %s", want, have, got.Output)
			}
		})
	}
}

func stringPresenceTargetValue(t *testing.T, e plan.Expr, row map[string]any) any {
	t.Helper()
	// Reuse the existing finite target evaluator; extend only its missing
	// lower operation here. Source expected values never come from the reader.
	e = plan.Map(e, func(node plan.Expr) plan.Expr {
		if c, ok := node.(*plan.Call); ok && c.Fn == plan.FnLower && len(c.Args) == 1 {
			value, ok := lookaheadTargetValue(t, c.Args[0], row).(string)
			if !ok {
				t.Fatalf("unproved lower argument: %T", c.Args[0])
			}
			return &plan.Lit{Span: c.Span, Kind: plan.String, Text: strings.ToLower(value)}
		}
		return node
	})
	return lookaheadTargetValue(t, e, row)
}

func stringPresenceObserve(t *testing.T, output string, input map[string]any) any {
	t.Helper()
	row := map[string]any{}
	for k, v := range input {
		row[k] = v
	}
	q := translate.Read(plan.KQL, output)
	if q.Draft || q.Root == nil {
		t.Fatal("unread actual target")
	}
	for _, o := range plan.Opaques(q) {
		if o.Reason.Lossy() {
			t.Fatal("opaque actual native target")
		}
	}
	kept := true
	for _, stage := range q.Root.Stages {
		switch s := stage.(type) {
		case *plan.Extend:
			// KQL assignments in one extend observe the same incoming row.
			values := map[string]any{}
			for _, a := range s.Sets {
				values[a.Name] = stringPresenceTargetValue(t, a.Value, row)
			}
			for k, v := range values {
				row[k] = v
			}
		case *plan.Filter:
			b, ok := stringPresenceTargetValue(t, s.Cond, row).(bool)
			if !ok {
				t.Fatal("non-Boolean actual target filter")
			}
			kept = kept && b
		case *plan.Opaque:
			if s.Reason != plan.NoEffect {
				t.Fatal(fmt.Sprintf("outside frozen native row profile: %T (%s)", stage, s.Reason))
			}
		default:
			t.Fatal(fmt.Sprintf("outside frozen native row profile: %T", stage))
		}
	}
	if result, ok := row["result"]; ok {
		return result
	}
	return kept
}

func TestStringPresenceFutureNativeRows(t *testing.T) {
	cells := 0
	for _, tc := range stringPresenceFixtures(t) {
		if len(tc.Rows) == 0 {
			continue
		}
		output := Convert(tc.Request).Output
		for _, row := range tc.Rows {
			cells++
			if !reflect.DeepEqual(row.ExpectedSource, row.ExpectedTarget) {
				t.Fatal("native spec source/target row disagreement")
			}
			actual := stringPresenceObserve(t, output, row.TargetInput)
			if !reflect.DeepEqual(actual, row.ExpectedSource) {
				t.Errorf("%s/%s: actual=%v independent source=%v", tc.Case, row.Case, actual, row.ExpectedSource)
			}
		}
	}
	if cells != 90 {
		t.Fatalf("native row inventory changed: %d", cells)
	}
}
