package converter_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	spl "github.com/craftedsignal/spl-parser"
)

type sortOracleRow map[string]any
type sortOracleKey struct {
	field string
	desc  bool
	first bool
}

// The source comparator is authored from Kusto's documented per-key null
// placement. The target interpreter reads native SPL stages and bindings and
// applies SPL's independent missing-last comparator (Splunk's sort page: a
// result without the field is "treated as having the smallest or largest
// possible value of that field if the order is descending or ascending,
// respectively"). Neither reads the plan, its canonical form or a writer.
// The sort checks run against what Convert answers.
//
// proven is the answer of the proven subset, for the checks that still model
// its output forms: it is no longer the engine that answers Convert.
func proven(request converter.Request) converter.Response {
	response, _ := converter.ConvertWith(request, converter.ProvenFirst)
	return response
}

func TestSortNativeTargetMatchesIndependentFiniteNullOracle(t *testing.T) {
	for width := 1; width <= 3; width++ {
		for mask := 0; mask < 1<<(2*width); mask++ {
			keys, fields, clauses := []sortOracleKey{}, []string{}, []string{}
			for i := 0; i < width; i++ {
				key := sortOracleKey{string(rune('x' + i)), mask&(1<<(2*i)) != 0, mask&(1<<(2*i+1)) != 0}
				direction, nulls := "asc", "last"
				if key.desc {
					direction = "desc"
				}
				if key.first {
					nulls = "first"
				}
				keys, fields = append(keys, key), append(fields, key.field)
				clauses = append(clauses, key.field+" "+direction+" nulls "+nulls)
			}
			// A real output field deliberately occupies the first helper name.
			fields = append(fields, "__qc_sort_null_1")
			query := "T | project " + strings.Join(fields, ",") + " | sort by " + strings.Join(clauses, ",")
			t.Run(fmt.Sprintf("%d-keys-policy-%d", width, mask), func(t *testing.T) {
				input := sortOracleRows(keys)
				for _, row := range input {
					row["__qc_sort_null_1"], row["unprojected"] = "preserve me", "remove me"
				}
				expected := sortOracleClone(input)
				for _, row := range expected {
					delete(row, "unprojected")
				}
				sort.Slice(expected, func(i, j int) bool { return sortOracleKQLCompare(expected[i], expected[j], keys) < 0 })
				r := converter.Convert(converter.Request{Source: "kql", Target: "spl", Query: query})
				if r.Fidelity != "exact" || r.Output == "" {
					t.Fatalf("finite/null policy is not translated as the same query: %+v", r)
				}
				actual := sortOracleNativeSPL(t, r.Output, input)
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("query %q\ntarget %q\nactual %#v\nexpected %#v", query, r.Output, actual, expected)
				}
			})
		}
	}
}

func TestUniformSortNullPolicyPreservesUnknownEventFields(t *testing.T) {
	for _, query := range []string{
		`T | sort by x asc nulls first,y desc nulls first`,
		`T | sort by x asc nulls last,y desc nulls last`,
	} {
		keys := []sortOracleKey{{"x", false, strings.Contains(query, "nulls first")}, {"y", true, strings.Contains(query, "nulls first")}}
		input := sortOracleRows(keys)
		for _, row := range input {
			row["__qc_sort_null_1"], row["_raw"], row["payload"] = "authored", "original event", map[string]any{"nested": true}
		}
		expected := sortOracleClone(input)
		sort.Slice(expected, func(i, j int) bool { return sortOracleKQLCompare(expected[i], expected[j], keys) < 0 })
		r := converter.Convert(converter.Request{Source: "kql", Target: "spl", Query: query})
		if r.Output == "" || !reflect.DeepEqual(sortOracleNativeSPL(t, r.Output, input), expected) {
			t.Fatalf("uniform null ordering changed an unknown event field: %+v", r)
		}
	}
}

func sortOracleRows(keys []sortOracleKey) []sortOracleRow {
	rows := []sortOracleRow{{}}
	for _, key := range keys {
		next := []sortOracleRow{}
		for _, row := range rows {
			for _, value := range []any{nil, -1, 0, 1} {
				copy := sortOracleClone([]sortOracleRow{row})[0]
				copy[key.field] = value
				next = append(next, copy)
			}
		}
		rows = next
	}
	return rows
}

func sortOracleClone(rows []sortOracleRow) []sortOracleRow {
	copy := make([]sortOracleRow, len(rows))
	for i, row := range rows {
		copy[i] = sortOracleRow{}
		for field, value := range row {
			copy[i][field] = value
		}
	}
	return copy
}

func sortOracleKQLCompare(a, b sortOracleRow, keys []sortOracleKey) int {
	for _, key := range keys {
		x, y := a[key.field], b[key.field]
		comparison := 0
		if x == nil || y == nil {
			if x != y {
				comparison = 1
				if x == nil {
					comparison = -1
				}
				if !key.first {
					comparison = -comparison
				}
			}
		} else {
			comparison = sortOracleInts(x.(int), y.(int))
			if key.desc {
				comparison = -comparison
			}
		}
		if comparison != 0 {
			return comparison
		}
	}
	return 0
}

func sortOracleInts(x, y int) int {
	if x < y {
		return -1
	}
	if x > y {
		return 1
	}
	return 0
}

func sortOracleNativeSPL(t *testing.T, text string, input []sortOracleRow) []sortOracleRow {
	t.Helper()
	q := spl.AnalyzeQuery(text)
	if q.ExpressionIncomplete || len(q.Errors) != 0 || q.Dataflow == nil || !q.Dataflow.Complete {
		t.Fatalf("native target is incomplete: %+v", q)
	}
	rows := sortOracleClone(input)
	for _, stage := range q.Dataflow.Stages {
		bindings := []spl.FieldBinding{}
		for _, binding := range q.Dataflow.Bindings {
			if binding.StageID == stage.ID {
				bindings = append(bindings, binding)
			}
		}
		slices.SortFunc(bindings, func(a, b spl.FieldBinding) int { return a.Ordinal - b.Ordinal })
		switch stage.Command {
		case "search": // The generated index scope selects the supplied rows.
		case "table":
			for i, row := range rows {
				projected := sortOracleRow{}
				for _, binding := range bindings {
					if binding.Kind != "passthrough" {
						t.Fatalf("unexpected native projection: %+v", binding)
					}
					if value, present := row[binding.Expression]; present {
						projected[binding.Field] = value
					}
				}
				rows[i] = projected
			}
		case "eval":
			for _, binding := range bindings {
				if binding.Kind != "assignment" {
					t.Fatalf("unexpected native assignment: %+v", binding)
				}
				expression, err := parser.ParseExpr(strings.ReplaceAll(binding.Expression, "if(", "choose("))
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					row[binding.Field] = sortOracleScalar(t, expression, row)
				}
			}
		case "sort":
			words := strings.Fields(strings.TrimSpace(stage.Source))
			if len(words) < 3 || words[0] != "sort" || words[1] != "0" {
				t.Fatalf("target sort is not explicitly unbounded: %q", stage.Source)
			}
			keys := strings.Split(strings.Join(words[2:], ""), ",")
			sort.Slice(rows, func(i, j int) bool {
				for _, key := range keys {
					// Splunk's sort page: "Use a minus sign (-) for descending
					// order and a plus sign (+) for ascending order"; a key
					// without a sign is ascending ("sort _time, -host": "the
					// _time field in ascending order").
					if key == "" || key == "+" || key == "-" {
						t.Fatalf("unmodeled native sort key: %q", key)
					}
					if key[0] != '+' && key[0] != '-' {
						key = "+" + key
					}
					x, y := rows[i][key[1:]], rows[j][key[1:]]
					comparison := 0
					// SPL missing values sort last in either direction.
					if x == nil || y == nil {
						if x != y {
							comparison = -1
							if x == nil {
								comparison = 1
							}
						}
					} else {
						comparison = sortOracleInts(x.(int), y.(int))
						if key[0] == '-' {
							comparison = -comparison
						}
					}
					if comparison != 0 {
						return comparison < 0
					}
				}
				return false
			})
		case "reverse":
			slices.Reverse(rows)
		case "fields":
			words := strings.Fields(strings.TrimSpace(stage.Source))
			if len(words) < 3 || words[1] != "-" {
				t.Fatalf("unmodeled native field drop: %q", stage.Source)
			}
			for _, row := range rows {
				for _, field := range words[2:] {
					delete(row, field)
				}
			}
		default:
			t.Fatalf("unmodeled native target stage: %q", stage.Command)
		}
	}
	return rows
}

func sortOracleScalar(t *testing.T, expression ast.Expr, row sortOracleRow) any {
	t.Helper()
	switch e := expression.(type) {
	case *ast.Ident:
		return row[e.Name]
	case *ast.BasicLit:
		if e.Kind == token.INT {
			value, err := strconv.Atoi(e.Value)
			if err == nil {
				return value
			}
		}
	case *ast.CallExpr:
		name, ok := e.Fun.(*ast.Ident)
		if ok && name.Name == "isnull" && len(e.Args) == 1 {
			return sortOracleScalar(t, e.Args[0], row) == nil
		}
		if ok && name.Name == "choose" && len(e.Args) == 3 {
			if sortOracleScalar(t, e.Args[0], row).(bool) {
				return sortOracleScalar(t, e.Args[1], row)
			}
			return sortOracleScalar(t, e.Args[2], row)
		}
	}
	t.Fatalf("unmodeled native scalar: %#v", expression)
	return nil
}
