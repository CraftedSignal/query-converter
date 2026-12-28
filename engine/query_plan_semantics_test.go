package converter

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type planRow map[string]any

// Hand-authored rows and answers check the reconstructed source plan as well
// as the target plan. This oracle never asks an emitter to compute expectations.
func TestQueryPlansMatchIndependentSmallTables(t *testing.T) {
	datasets := map[string][]planRow{
		"T1":       {{"key": float64(1), "x": float64(1), "a": float64(10), "tag": float64(10)}, {"key": float64(1), "x": float64(2), "a": float64(20), "tag": float64(20)}},
		"T2":       {{"key": float64(1), "x": float64(1), "b": float64(30), "tag": float64(30), "record_id": float64(1)}, {"key": float64(1), "x": float64(2), "b": float64(40), "tag": float64(40), "record_id": float64(2)}},
		"NullRows": {{"host": "a"}, {"host": "a"}, {"host": "b", "x": float64(2)}, {"host": "b", "x": float64(3)}},
		"Empty":    {},
	}
	for _, f := range []struct {
		source, target, query string
		want                  []planRow
	}{
		{"kql", "spl", `union (T1 | where x==1 | extend y=x+1),(T2 | where x==2 | extend y=x*2) | where y>2 | project tag,y`, []planRow{{"tag": float64(40), "y": float64(4)}}},
		{"kql", "spl", `union (T1 | where x==1),(T1 | where x==1) | project tag`, []planRow{{"tag": float64(10)}, {"tag": float64(10)}}},
		{"kql", "spl", `T1 | extend a=1,b=a+1 | project a,b`, []planRow{{"a": float64(1), "b": float64(11)}, {"a": float64(1), "b": float64(21)}}},
		{"kql", "spl", `T1 | project key,a | join kind=inner (T2 | sort by record_id asc | take 7 | project key,b) on key`, []planRow{{"key": float64(1), "key1": float64(1), "a": float64(10), "b": float64(30)}, {"key": float64(1), "key1": float64(1), "a": float64(10), "b": float64(40)}, {"key": float64(1), "key1": float64(1), "a": float64(20), "b": float64(30)}, {"key": float64(1), "key1": float64(1), "a": float64(20), "b": float64(40)}}},
		{"kql", "spl", `NullRows | summarize total=sum(x) by host`, []planRow{{"host": "a", "total": float64(0)}, {"host": "b", "total": float64(5)}}},
		{"spl", "kql", `search index=NullRows | stats sum(x) AS total by host`, []planRow{{"host": "a", "total": nil}, {"host": "b", "total": float64(5)}}},
		{"kql", "spl", `Empty | summarize n=count(),total=sum(x)`, []planRow{{"n": float64(0), "total": float64(0)}}},
		{"spl", "kql", `search index=Empty | stats count AS n sum(x) AS total`, []planRow{{"n": float64(0), "total": nil}}},
	} {
		t.Run(f.query, func(t *testing.T) {
			response := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if response.Status != "warning" {
				t.Fatalf("no verified conversion: %+v", response)
			}
			source := parseWithTimeout(f.source, f.query)
			source.stages = normalizeStages(source.stages)
			assertPlanRows(t, runPlanOracle(t, source, datasets), f.want)
			mapped := mapPlanSources(source, f.target)
			targetData := map[string][]planRow{}
			walkPlanSources(&mapped, func(s *selector) {
				for i, name := range scopeSourceNames(*s) {
					targetData[mappedSourceNames(*s, f.target)[i]] = datasets[name]
				}
			})
			target := parseWithTimeout(f.target, response.Output)
			target.stages = normalizeStages(target.stages)
			assertPlanRows(t, runPlanOracle(t, target, targetData), f.want)
		})
	}
}
func assertPlanRows(t *testing.T, got, want []planRow) {
	t.Helper()
	keys := func(rows []planRow) []string {
		result := []string{}
		for _, row := range rows {
			b, _ := json.Marshal(row)
			result = append(result, string(b))
		}
		sort.Strings(result)
		return result
	}
	if !reflect.DeepEqual(keys(got), keys(want)) {
		t.Fatalf("row semantics: got %v want %v", got, want)
	}
}
func clonePlanRow(row planRow) planRow {
	copy := planRow{}
	for field, value := range row {
		copy[field] = value
	}
	return copy
}
func runPlanOracle(t *testing.T, p parsedSource, data map[string][]planRow) []planRow {
	t.Helper()
	rows := []planRow{}
	for _, source := range scopeSourceNames(p.selector) {
		for _, row := range data[source] {
			rows = append(rows, clonePlanRow(row))
		}
	}
	for _, stage := range p.stages {
		switch stage.kind {
		case "filter":
			rows = slices.DeleteFunc(rows, func(row planRow) bool { return !oraclePredicate(t, stage.expression, row) })
		case "assign":
			for _, row := range rows {
				for _, a := range stage.assignments {
					row[a.field] = oracleScalar(t, a.value, row)
				}
			}
		case "project":
			for i, row := range rows {
				projected := planRow{}
				for _, field := range stage.fields {
					projected[field] = row[field]
				}
				rows[i] = projected
			}
		case "drop":
			for _, row := range rows {
				for _, field := range stage.fields {
					delete(row, field)
				}
			}
		case "rename":
			for _, row := range rows {
				input := clonePlanRow(row)
				for _, a := range stage.assignments {
					delete(row, a.value.text)
					row[a.field] = input[a.value.text]
				}
			}
		case "sort":
			sort.SliceStable(rows, func(i, j int) bool {
				for _, key := range stage.sorting {
					a, _ := rows[i][key.field].(float64)
					b, _ := rows[j][key.field].(float64)
					if a != b {
						if key.descending {
							return a > b
						}
						return a < b
					}
				}
				return false
			})
		case "limit":
			n, _ := strconv.Atoi(stage.count)
			if n < len(rows) {
				rows = rows[:n]
			}
		case "union", "append":
			for _, branch := range stage.branches {
				rows = append(rows, runPlanOracle(t, branch, data)...)
			}
		case "aggregate":
			groups := map[string][]planRow{}
			order := []string{}
			if len(stage.fields) == 0 {
				groups[""] = rows
				order = append(order, "")
			} else {
				for _, row := range rows {
					parts := []string{}
					for _, field := range stage.fields {
						parts = append(parts, fmt.Sprint(row[field]))
					}
					key := strings.Join(parts, "\x00")
					if _, ok := groups[key]; !ok {
						order = append(order, key)
					}
					groups[key] = append(groups[key], row)
				}
			}
			result := []planRow{}
			for _, key := range order {
				group := groups[key]
				out := planRow{}
				if len(group) > 0 {
					for _, field := range stage.fields {
						out[field] = group[0][field]
					}
				}
				for _, a := range stage.aggregates {
					if a.function == "count" {
						out[a.column] = float64(len(group))
						continue
					}
					total := float64(0)
					count := 0
					for _, row := range group {
						if x, ok := row[a.field].(float64); ok {
							total += x
							count++
						}
					}
					if count == 0 && a.empty != "zero" {
						out[a.column] = nil
					} else {
						out[a.column] = total
					}
				}
				result = append(result, out)
			}
			rows = result
		case "join":
			right := runPlanOracle(t, stage.branches[0], data)
			out := []planRow{}
			for _, left := range rows {
				matched := false
				for _, r := range right {
					equal := true
					for _, key := range stage.fields {
						if left[key] == nil || r[key] == nil || !reflect.DeepEqual(left[key], r[key]) {
							equal = false
						}
					}
					if !equal {
						continue
					}
					matched = true
					row := clonePlanRow(left)
					for key, value := range r {
						if slices.Contains(stage.fields, key) {
							if stage.keepRightKeys {
								row[key+"1"] = value
							}
						} else {
							row[key] = value
						}
					}
					out = append(out, row)
				}
				if !matched && stage.joinKind == "leftouter" {
					out = append(out, clonePlanRow(left))
				}
			}
			rows = out
		default:
			t.Fatalf("oracle lacks stage %q", stage.kind)
		}
	}
	return rows
}
func oracleScalar(t *testing.T, x *scalarExpr, row planRow) any {
	t.Helper()
	switch x.kind {
	case "field":
		return row[x.text]
	case "number":
		n, err := strconv.ParseFloat(x.text, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	case "string":
		return x.text
	case "binary":
		a, aok := oracleScalar(t, x.args[0], row).(float64)
		b, bok := oracleScalar(t, x.args[1], row).(float64)
		if !aok || !bok {
			return nil
		}
		switch x.text {
		case "+":
			return a + b
		case "-":
			return a - b
		case "*":
			return a * b
		}
	}
	t.Fatalf("oracle lacks scalar %+v", x)
	return nil
}
func oraclePredicate(t *testing.T, f *filter, row planRow) bool {
	t.Helper()
	switch f.op {
	case "and":
		for _, child := range f.children {
			if !oraclePredicate(t, child, row) {
				return false
			}
		}
		return true
	case "or":
		for _, child := range f.children {
			if oraclePredicate(t, child, row) {
				return true
			}
		}
		return false
	case "not":
		return !oraclePredicate(t, f.children[0], row)
	case "isnull":
		return row[f.field] == nil
	}
	left, ok := row[f.field].(float64)
	if !ok {
		return false
	}
	var right float64
	if f.kind == "field" {
		right, ok = row[f.value].(float64)
		if !ok {
			return false
		}
	} else {
		right, _ = strconv.ParseFloat(f.value, 64)
	}
	switch f.op {
	case "eq":
		return left == right
	case "ne":
		return left != right
	case "gt":
		return left > right
	case "ge":
		return left >= right
	case "lt":
		return left < right
	case "le":
		return left <= right
	}
	t.Fatalf("oracle lacks predicate %q", f.op)
	return false
}
