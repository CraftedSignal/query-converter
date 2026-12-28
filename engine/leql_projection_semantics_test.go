package converter_test

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
	leql "github.com/craftedsignal/leql-parser"
	converter "github.com/craftedsignal/query-converter/engine"
	spl "github.com/craftedsignal/spl-parser"
)

type selectOracleRow map[string]int

// Expected rows are authored from the source operations, not reconstructed
// converter IR. Native LEQL evaluates WHERE against the original input and then
// selects all output keys from that same input snapshot. The check runs
// against what Convert answers.
func TestLEQLNativeProjectionMatchesAuthoredCopyAndFilterRows(t *testing.T) {
	for _, f := range []struct {
		name, source, query string
		fields              []string
		want                func(selectOracleRow) (selectOracleRow, bool)
	}{
		{"filter before overwrite", "spl", `search index=a | where a=1 | eval a=b | where a=2 | table a`, []string{"a"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"a": r["b"]}, r["a"] == 1 && r["b"] == 2
		}},
		{"sequential copies", "spl", `search index=a | eval b=a | eval a=c | where b=1 | where a=2 | table a b`, []string{"a", "b"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"a": r["c"], "b": r["a"]}, r["a"] == 1 && r["c"] == 2
		}},
		{"rename then restore source", "spl", `search index=a | rename a AS b | eval a=c | where b=1 | where a=2 | table a b`, []string{"a", "b"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"a": r["c"], "b": r["a"]}, r["a"] == 1 && r["c"] == 2
		}},
		{"simultaneous copies", "kql", `T | extend a=b,b=c | where a==1 and b==2 | project a,b`, []string{"a", "b"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"a": r["b"], "b": r["c"]}, r["b"] == 1 && r["c"] == 2
		}},
		{"alias survives source drop", "spl", `search index=a | eval d=a | fields - a | where d=1 | table d`, []string{"d"}, func(r selectOracleRow) (selectOracleRow, bool) { return selectOracleRow{"d": r["a"]}, r["a"] == 1 }},
		{"dropped source recreated", "spl", `search index=a | eval d=a | fields - a | eval a=b | where d=1 | where a=2 | table d a`, []string{"d", "a"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"d": r["a"], "a": r["b"]}, r["a"] == 1 && r["b"] == 2
		}},
		{"field reference rebound", "spl", `search index=a | eval a=b | where a=c | table a c`, []string{"a", "c"}, func(r selectOracleRow) (selectOracleRow, bool) {
			return selectOracleRow{"a": r["b"], "c": r["c"]}, r["b"] == r["c"]
		}},
		{"projection before filter", "kql", `T | project a,b | where a==1 | project b`, []string{"b"}, func(r selectOracleRow) (selectOracleRow, bool) { return selectOracleRow{"b": r["b"]}, r["a"] == 1 }},
	} {
		t.Run(f.name, func(t *testing.T) {
			r := converter.Convert(converter.Request{Source: f.source, Target: "leql", Query: f.query})
			if r.Output == "" {
				t.Fatalf("no LEQL selection: %+v", r)
			}
			q := leql.AnalyzeQuery(r.Output)
			if q.ExpressionIncomplete || len(q.Errors) != 0 || q.Expression == nil {
				t.Fatalf("incomplete native target: %+v", q)
			}
			fields := []string{}
			for _, projection := range q.Projections {
				output := projection.Alias
				if output == "" {
					output = projection.Field
				}
				fields = append(fields, output)
			}
			if !slices.Equal(fields, f.fields) {
				t.Fatalf("selection order changed: %v, want %v", fields, f.fields)
			}
			for a := 0; a <= 2; a++ {
				for b := 0; b <= 2; b++ {
					for c := 0; c <= 2; c++ {
						input := selectOracleRow{"a": a, "b": b, "c": c, "d": 99, "extra": 123}
						want, accepted := f.want(input)
						gotAccepted := selectOracleLEQLFilter(t, q.Expression, input)
						if gotAccepted != accepted {
							t.Fatalf("WHERE changed for %v: got %t, want %t; target %q", input, gotAccepted, accepted, r.Output)
						}
						if !accepted {
							continue
						}
						got := selectOracleRow{}
						for i, projection := range q.Projections {
							got[fields[i]] = input[projection.Field]
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("selection changed for %v: got %v, want %v; target %q", input, got, want, r.Output)
						}
					}
				}
			}
		})
	}
}

func selectOracleLEQLFilter(t *testing.T, e *leql.SemanticExpression, row selectOracleRow) bool {
	t.Helper()
	if e.Condition != nil {
		c := e.Condition
		if c.RHS == nil || c.Negated || c.CaseInsensitive {
			t.Fatalf("unmodeled native condition: %+v", c)
		}
		value := 0
		switch string(c.RHS.Kind) {
		case "number":
			var err error
			value, err = strconv.Atoi(c.RHS.Value)
			if err != nil {
				t.Fatal(err)
			}
		case "field":
			value = row[c.RHS.Value]
		default:
			t.Fatalf("unmodeled native operand: %+v", c.RHS)
		}
		if c.Operator != "=" && c.Operator != "==" {
			t.Fatalf("unmodeled native comparison: %q", c.Operator)
		}
		return row[c.Field] == value
	}
	switch string(e.Operator) {
	case "and":
		for _, child := range e.Children {
			if !selectOracleLEQLFilter(t, child, row) {
				return false
			}
		}
		return true
	case "or":
		for _, child := range e.Children {
			if selectOracleLEQLFilter(t, child, row) {
				return true
			}
		}
		return false
	default:
		t.Fatalf("unmodeled native Boolean: %q", e.Operator)
		return false
	}
}

// The swap runs against what Convert answers: the target text is read by the
// target's own parser and run on the rows.
func TestLEQLCyclicSelectionAliasesUseOriginalSnapshot(t *testing.T) {
	for _, target := range []string{"kql", "spl"} {
		for _, collision := range []bool{false, true} {
			query := `select(y as x,x as y) where(z=1)`
			if collision {
				query = `select(y as x,x as y,__qc_select_source_1) where(z=1)`
			}
			r := converter.Convert(converter.Request{Source: "leql", Target: target, Query: query})
			if r.Output == "" {
				t.Fatalf("cyclic aliases were refused: %+v", r)
			}
			for x := 0; x <= 2; x++ {
				for y := 0; y <= 2; y++ {
					for z := 0; z <= 1; z++ {
						input := selectOracleRow{"x": x, "y": y, "z": z, "__qc_select_source_1": 100, "__qc_select_source_2": 200, "extra": 300}
						want := selectOracleRow{"x": y, "y": x}
						if collision {
							want["__qc_select_source_1"] = 100
						}
						got, accepted := selectOracleNativeCopyPipeline(t, target, r.Output, input)
						if accepted != (z == 1) || accepted && !reflect.DeepEqual(got, want) {
							t.Fatalf("snapshot changed: %s %q input=%v got=%v accepted=%t want=%v", target, r.Output, input, got, accepted, want)
						}
					}
				}
			}
		}
	}
}

func selectOracleNativeCopyPipeline(t *testing.T, language, text string, input selectOracleRow) (selectOracleRow, bool) {
	t.Helper()
	type binding struct {
		stage, field, expression string
		ordinal                  int
	}
	type stage struct{ id, command string }
	stages, bindings, conditionStages := []stage{}, []binding{}, map[string]bool{}
	if language == "spl" {
		q := spl.AnalyzeQuery(text)
		if q.ExpressionIncomplete || len(q.Errors) != 0 || q.Dataflow == nil || !q.Dataflow.Complete {
			t.Fatalf("incomplete native SPL: %+v", q)
		}
		for _, s := range q.Dataflow.Stages {
			stages = append(stages, stage{s.ID, s.Command})
		}
		for _, b := range q.Dataflow.Bindings {
			bindings = append(bindings, binding{b.StageID, b.Field, b.Expression, b.Ordinal})
		}
		for _, c := range q.Conditions {
			// The test stands in a where step or among the terms of the search.
			if (c.Context == "eval" || c.Context == "search") && c.Field == "z" && c.Operator == "=" && c.Value == "1" && !c.Negated {
				conditionStages[c.StageID] = true
			}
		}
	} else {
		q := kql.AnalyzeQuery(text)
		if q.ExpressionIncomplete || len(q.Errors) != 0 || q.Dataflow == nil || !q.Dataflow.Complete {
			t.Fatalf("incomplete native KQL: %+v", q)
		}
		for _, s := range q.Dataflow.Stages {
			stages = append(stages, stage{s.ID, s.Command})
		}
		for _, b := range q.Dataflow.Bindings {
			bindings = append(bindings, binding{b.StageID, b.Field, b.Expression, b.Ordinal})
		}
		for _, c := range q.Conditions {
			if c.Field == "z" && c.Operator == "==" && c.Value == "1" {
				conditionStages[c.StageID] = true
			}
		}
	}
	row := selectOracleRow{}
	for field, value := range input {
		row[field] = value
	}
	for _, s := range stages {
		owned := []binding{}
		for _, b := range bindings {
			if b.stage == s.id {
				owned = append(owned, b)
			}
		}
		slices.SortFunc(owned, func(a, b binding) int { return a.ordinal - b.ordinal })
		switch s.command {
		case "search":
			// The index term selects the supplied rows; a z=1 term tests them.
			if conditionStages[s.id] && row["z"] != 1 {
				return nil, false
			}
		case "where":
			if !conditionStages[s.id] {
				t.Fatalf("unmodeled native WHERE in %q", text)
			}
			if row["z"] != 1 {
				return nil, false
			}
		case "eval", "extend":
			for _, b := range owned {
				field := strings.TrimSpace(b.expression)
				if strings.HasPrefix(field, "[\"") {
					var err error
					field, err = strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(field, "["), "]"))
					if err != nil {
						t.Fatal(err)
					}
				}
				value, present := row[field]
				if !present {
					t.Fatalf("unmodeled/missing native scalar %q", b.expression)
				}
				row[b.field] = value
			}
		case "table", "project":
			projected := selectOracleRow{}
			for _, b := range owned {
				value, present := row[b.expression]
				if !present {
					t.Fatalf("unmodeled/missing native projection %q", b.expression)
				}
				projected[b.field] = value
			}
			row = projected
		default:
			t.Fatalf("unmodeled native stage %q", s.command)
		}
	}
	return row, true
}
