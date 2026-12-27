package spl_column_quote_spec_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
	native "github.com/craftedsignal/spl-parser"
)

type identity struct {
	Role, Name, From, NativeName, NativeFrom, Literal string
	Glob, NativeIncomplete                            bool
}

type fixture struct {
	ID, Query string
	Response  converter.Response
	Outcome   *translate.Outcome
	Identity  identity
}

// Bare @time1 was read as time syntax by the native checker and suppressed a
// real corpus conversion. These literal full envelopes were frozen before the
// spelling repair. Classic SPL rename/table/stats retain quoted field names;
// neither a lost @ nor a renamed canonical event-time field is equivalent.
// See consumer-pin/column-quote-repair for sources, independent expectations,
// the original 1049-byte public query, and the retained pre-code failure run.
func TestCommandArgumentNamesPreserveIdentity(t *testing.T) {
	data, err := os.ReadFile("future.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	var captures []fixture
	for _, want := range cases {
		t.Run(want.ID, func(t *testing.T) {
			response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: want.Query}, converter.Total)
			got := fixture{want.ID, want.Query, response, outcome, want.Identity}
			captures = append(captures, got)
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.MarshalIndent(got, "", "  ")
				wb, _ := json.MarshalIndent(want, "", "  ")
				t.Errorf("full public envelope:\n%s\nwant:\n%s", gb, wb)
			}
			if response.Output != "" {
				checkIdentity(t, response.Output, want.Identity)
			}
		})
	}
	if path := os.Getenv("SPL_COLUMN_QUOTE_CAPTURE_PATH"); path != "" {
		data, err := json.MarshalIndent(captures, "", "  ")
		if err == nil {
			err = os.WriteFile(path, append(data, '\n'), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Check decoded field identity separately from converter spelling/readback.
// In particular, @time1 is a literal ordinary name, while _time denotes the
// typed canonical event-time name in the converter's read plan.
func checkIdentity(t *testing.T, text string, want identity) {
	t.Helper()
	q := spl.Read(text)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n := native.AnalyzeQueryContext(ctx, text)
	if n.ExpressionIncomplete != want.NativeIncomplete || len(n.Errors) != 0 {
		t.Fatalf("native target reading is incomplete: %v", n.Errors)
	}
	pipeline := q.Root
	if want.Role == "join-rename" {
		var right *plan.Pipeline
		for _, st := range pipeline.Stages {
			if join, ok := st.(*plan.Join); ok {
				right = join.Right
			}
		}
		if right == nil || len(n.Joins) != 1 || n.Joins[0].Subquery == nil {
			t.Fatal("expected the retained join and its typed subquery")
		}
		pipeline, n = right, n.Joins[0].Subquery
	}
	for _, st := range pipeline.Stages {
		switch x := st.(type) {
		case *plan.Project:
			for _, col := range x.Cols {
				if col.Name != want.Name {
					continue
				}
				switch want.Role {
				case "rename", "join-rename":
					from, ok := col.From.(*plan.Field)
					if x.Mode != plan.Rename || !ok || from.Name != want.From {
						t.Fatalf("rename identity: %#v", col)
					}
					name := want.NativeName
					if name == "" {
						name = want.Name
					}
					if n.FieldAliases[name] != want.NativeFrom {
						t.Fatalf("native rename aliases: %#v", n.FieldAliases)
					}
					return
				case "drop":
					if x.Mode != plan.Drop || col.Glob != want.Glob {
						t.Fatalf("dropped column identity: %#v", col)
					}
					return
				case "project":
					if x.Mode != plan.Keep || col.Glob != want.Glob || !reflect.DeepEqual(n.GroupByFields, []string{want.NativeName}) {
						t.Fatalf("selected column identity: %#v, native=%v", col, n.GroupByFields)
					}
					return
				}
			}
		case *plan.Aggregate:
			if want.Role == "aggregate" && len(x.Aggs) == 1 && x.Aggs[0].Name == want.Name {
				if len(n.Aggregations) != 1 || n.Aggregations[0].Column != want.NativeName || n.Aggregations[0].Function != "count" {
					t.Fatalf("native aggregate identity: %#v", n.Aggregations)
				}
				return
			}
		case *plan.Extend:
			if len(x.Sets) != 1 || x.Sets[0].Name != want.Name {
				continue
			}
			if from, ok := x.Sets[0].Value.(*plan.Field); want.Role == "extend" && ok && from.Name == want.From {
				return
			}
			if lit, ok := x.Sets[0].Value.(*plan.Lit); want.Role == "literal" && ok && lit.Kind == plan.String && lit.Text == want.Literal {
				return
			}
		case *plan.Filter:
			if cmp, ok := x.Cond.(*plan.Cmp); want.Role == "search" && ok {
				if field, ok := cmp.L.(*plan.Field); ok && field.Name == want.Name {
					return
				}
			}
		}
	}
	t.Fatalf("typed %s identity %q <- %q absent:\n%s", want.Role, want.Name, want.From, plan.Dump(q))
}
