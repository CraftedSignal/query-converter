package converter

import (
	_ "embed"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Full future bytes and the no-x property precede the production change.
// Compatibility grades do not settle source empty-BY retention or counts.
//
//go:embed testdata/fillnull_folded_future.json
var fillnullFoldedFutureJSON []byte

type fillnullFoldedFixture struct {
	Case             string          `json:"case"`
	Request          Request         `json:"request"`
	ExpectedResponse json.RawMessage `json:"expectedResponse"`
	ExpectedOutcome  json.RawMessage `json:"expectedOutcome"`
	StrictReadback   bool            `json:"strictReadback"`
	IndependentNoX   *struct {
		InputRows                      []map[string]string `json:"inputRows"`
		PostFillSourceRows             []map[string]string `json:"postFillSourceRows"`
		ForbiddenGroupKey              string              `json:"forbiddenGroupKey"`
		FullSourceEmptyBYGroupMultiset string              `json:"fullSourceEmptyBYGroupMultiset"`
		SourceEmptyBYDisposition       string              `json:"sourceEmptyBYDisposition"`
	} `json:"independentNoX"`
}

func fillnullFoldedFixtures(t *testing.T) []fillnullFoldedFixture {
	t.Helper()
	var doc struct {
		Fixtures []fillnullFoldedFixture `json:"fixtures"`
	}
	if err := json.Unmarshal(fillnullFoldedFutureJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Fixtures) != 8 {
		t.Fatalf("folded fixture inventory changed: %d", len(doc.Fixtures))
	}
	return doc.Fixtures
}

func TestNamedFillnullFoldedPublicResponsesAndOutcomes(t *testing.T) {
	var captures []map[string]any
	for _, tc := range fillnullFoldedFixtures(t) {
		t.Run(tc.Case, func(t *testing.T) {
			response, outcome := ConvertWith(tc.Request, Total)
			fillnullSourceProfileEqual(t, "Response", response, tc.ExpectedResponse)
			fillnullSourceProfileEqual(t, "Outcome", outcome, tc.ExpectedOutcome)
			captures = append(captures, map[string]any{"case": tc.Case, "request": tc.Request, "response": response, "outcome": outcome})
		})
	}
	if path := os.Getenv("FILLNULL_FOLDED_JSONL"); path != "" {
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

func TestNamedFillnullFoldedStrictReadback(t *testing.T) {
	count := 0
	for _, tc := range fillnullFoldedFixtures(t) {
		if !tc.StrictReadback {
			continue
		}
		count++
		t.Run(tc.Case, func(t *testing.T) {
			response, _ := ConvertWith(tc.Request, Total)
			source, target := translate.Read(plan.SPL, tc.Request.Query), translate.Read(plan.KQL, response.Output)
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

// This observes only group-key values for the closed two-String profile.
// No full SPL stats row multiset, empty-BY disposition or counts are asserted.
func TestNamedFillnullFoldedNoInventedX(t *testing.T) {
	count := 0
	for _, tc := range fillnullFoldedFixtures(t) {
		if tc.IndependentNoX == nil {
			continue
		}
		count++
		t.Run(tc.Case, func(t *testing.T) {
			oracle := tc.IndependentNoX
			if !reflect.DeepEqual(oracle.InputRows, oracle.PostFillSourceRows) || oracle.ForbiddenGroupKey != "x" || oracle.FullSourceEmptyBYGroupMultiset != "UNADJUDICATED" || oracle.SourceEmptyBYDisposition != "NOT INFERRED" {
				t.Fatal("independent source property changed")
			}
			response, _ := ConvertWith(tc.Request, Total)
			q := translate.Read(plan.KQL, response.Output)
			if q.Draft || q.Root == nil || q.Root.Source == nil || q.Root.Source.Kind != plan.SourceRows {
				t.Fatal("actual target is not closed rows")
			}
			for _, o := range plan.Opaques(q) {
				if o.Reason.Lossy() {
					t.Fatal("lossy node in native target")
				}
			}
			rows := make([]map[string]string, len(q.Root.Source.Rows))
			for i, cells := range q.Root.Source.Rows {
				if len(cells) != len(q.Root.Source.Names) {
					t.Fatal("ragged target rows")
				}
				rows[i] = map[string]string{}
				for j, cell := range cells {
					v, ok := cell.(*plan.Lit)
					if !ok || v.Kind != plan.String {
						t.Fatal("non-String target row")
					}
					rows[i][q.Root.Source.Names[j]] = v.Text
				}
			}
			if !reflect.DeepEqual(rows, oracle.InputRows) {
				t.Fatal("target source rows differ from independent closed input")
			}
			var value func(plan.Expr, map[string]string) string
			value = func(e plan.Expr, row map[string]string) string {
				switch x := e.(type) {
				case *plan.Field:
					v, ok := row[x.Name]
					if !ok {
						t.Fatal("missing field in finite String model")
					}
					return v
				case *plan.Lit:
					if x.Kind == plan.String {
						return x.Text
					}
				case *plan.Call:
					if x.Fn == plan.FnCoalesce && len(x.Args) == 2 {
						first, fallback := value(x.Args[0], row), value(x.Args[1], row)
						if fallback == "" {
							t.Fatal("outside nonempty-fallback coalesce profile")
						}
						if first != "" {
							return first
						}
						return fallback
					}
				}
				t.Fatalf("outside finite String expression profile: %T", e)
				return ""
			}
			observed := false
			for _, stage := range q.Root.Stages {
				switch x := stage.(type) {
				case *plan.Extend:
					if x.Sequential {
						t.Fatal("sequential target outside profile")
					}
					for _, row := range rows {
						next := map[string]string{}
						for _, a := range x.Sets {
							next[a.Name] = value(a.Value, row)
						}
						for k, v := range next {
							row[k] = v
						}
					}
				case *plan.Filter:
					not, ok := x.Cond.(*plan.Not)
					if !ok {
						t.Fatal("unexpected target filter")
					}
					empty, ok := not.X.(*plan.IsEmpty)
					if !ok {
						t.Fatal("outside isnotempty filter profile")
					}
					var kept []map[string]string
					for _, row := range rows {
						if value(empty.X, row) != "" {
							kept = append(kept, row)
						}
					}
					rows = kept
				case *plan.Aggregate:
					if observed || x.Scope != plan.PerGroup || len(x.Keys) != 1 || x.Keys[0].Name != "password" || len(x.Aggs) != 1 || x.Aggs[0].Fn != plan.AggCount || len(x.Aggs[0].Args) != 0 || x.Aggs[0].Cond != nil {
						t.Fatal("outside one-key count profile")
					}
					observed = true
					key := x.Keys[0].Value
					if key == nil {
						key = plan.F(x.Keys[0].Name)
					}
					for _, row := range rows {
						if got := value(key, row); got == oracle.ForbiddenGroupKey {
							t.Errorf("actual target invents forbidden group key %q from independent source domain", got)
						}
					}
				case *plan.Opaque:
					if x.Reason != plan.NoEffect {
						t.Fatal("unexpected opaque target")
					}
				default:
					t.Fatalf("outside finite target stage profile: %T", stage)
				}
			}
			if !observed {
				t.Fatal("target grouping not observed")
			}
		})
	}
	if count != 1 {
		t.Fatalf("independent no-x inventory changed: %d", count)
	}
}
