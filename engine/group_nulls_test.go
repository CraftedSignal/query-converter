package converter

import (
	"encoding/json"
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

	kql "github.com/craftedsignal/kql-parser"
	spl "github.com/craftedsignal/spl-parser"
)

const groupedCountSPL = `search index=YOUR_INDEX | eval __qc_group_null_1=if(isnull(host), 1, 0), __qc_group_key_1=coalesce(host, "") | stats count AS n by __qc_group_null_1, __qc_group_key_1 | eval host=if(__qc_group_null_1 == 1, null(), __qc_group_key_1) | fields - __qc_group_null_1 __qc_group_key_1`

func TestGroupedNullPolicyHasExplicitTargetSemantics(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | summarize n=count() by host`, groupedCountSPL},
		{"spl", "kql", `search index=a | stats count AS n by host`, `Source | where isnotnull(host) | summarize n=count() by host`},
		{"spl", "kql", `search index=a | stats count AS n by host,region`, `Source | where (isnotnull(host) and isnotnull(region)) | summarize n=count() by host, region`},
		{"kql", "spl", `T | where isnotnull(host) | summarize n=count() by host`, `search index=YOUR_INDEX | stats count AS n by host`},
		{"kql", "spl", `T | where isnotnull(host) and x>0 | summarize n=count() by host`, `search index=YOUR_INDEX | where x > 0 | stats count AS n by host`},
		{"spl", "kql", `search index=a | where x>0 | stats count AS n by host`, `Source | where x > 0 | where isnotnull(host) | summarize n=count() by host`},
		{"kql", "spl", `T | summarize n=count()`, `search index=YOUR_INDEX | stats count AS n`},
		{"spl", "kql", `search index=a | stats count AS n`, `Source | summarize n=count()`},
		{"spl", "kql", groupedCountSPL, `Source | summarize n=count() by host`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Output != f.want || r.Status != "warning" {
				t.Fatalf("group null policy: %+v; want %q", r, f.want)
			}
		})
	}
}

// Expected bags are authored independently. The target interpreter below reads
// native ordered bindings and executes their scalar expressions; it never uses
// the converter's wrapper recognizer or canonical query normalization.
func TestGroupingMatchesMissingNullEmptyZeroAndSentinelRows(t *testing.T) {
	rows := []planRow{{}, {"host": nil}, {"host": ""}, {"host": float64(0)}, {"host": "__qc_null__"}, {"host": "a"}, {"host": "a"}}
	for _, f := range []struct {
		source, target, query string
		want                  []planRow
	}{
		{"kql", "spl", `T | summarize n=count() by host`, []planRow{{"host": nil, "n": float64(2)}, {"host": "", "n": float64(1)}, {"host": float64(0), "n": float64(1)}, {"host": "__qc_null__", "n": float64(1)}, {"host": "a", "n": float64(2)}}},
		{"spl", "kql", `search index=a | stats count AS n by host`, []planRow{{"host": "", "n": float64(1)}, {"host": float64(0), "n": float64(1)}, {"host": "__qc_null__", "n": float64(1)}, {"host": "a", "n": float64(2)}}},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Output == "" {
			t.Fatalf("missing group conversion: %+v", r)
		}
		got := groupNativeRows(t, f.target, r.Output, rows)
		for _, row := range got {
			if _, ok := row["host"]; !ok {
				row["host"] = nil
			}
		}
		assertGroupRows(t, got, f.want)
	}
}
func TestGroupingHelpersPreserveMetricsAndAvoidAllReferencedFields(t *testing.T) {
	r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | summarize n=count(), lo=min(host) by host`})
	if r.Output == "" {
		t.Fatalf("no grouped metric output: %+v", r)
	}
	got := groupNativeRows(t, "spl", r.Output, []planRow{{}, {"host": nil}, {"host": float64(0)}, {"host": float64(1)}})
	for _, row := range got {
		if _, ok := row["host"]; !ok {
			row["host"] = nil
		}
	}
	assertGroupRows(t, got, []planRow{{"host": nil, "lo": nil, "n": float64(2)}, {"host": float64(0), "lo": float64(0), "n": float64(1)}, {"host": float64(1), "lo": float64(1), "n": float64(1)}})
	r = convertProven(Request{Source: "kql", Target: "spl", Query: `T | summarize n=count(), total=sum(x) by host`})
	if r.Output == "" {
		t.Fatalf("no null-group sum output: %+v", r)
	}
	got = groupNativeRows(t, "spl", r.Output, []planRow{{}, {"host": nil}, {"host": "", "x": float64(2)}})
	for _, row := range got {
		if _, ok := row["host"]; !ok {
			row["host"] = nil
		}
	}
	assertGroupRows(t, got, []planRow{{"host": nil, "n": float64(2), "total": float64(0)}, {"host": "", "n": float64(1), "total": float64(2)}})
	r = convertProven(Request{Source: "kql", Target: "spl", Query: `T | summarize __qc_group_null_1=count(), total=sum(__qc_group_key_2) by host,__qc_group_key_1`})
	if r.Output == "" || !strings.Contains(r.Output, `eval __qc_group_null_3=if(isnull(host)`) || !strings.Contains(r.Output, `eval __qc_group_null_4=if(isnull(__qc_group_key_1)`) {
		t.Fatalf("helper collision: %+v", r)
	}
	got = groupNativeRows(t, "spl", r.Output, []planRow{{"host": nil, "__qc_group_key_1": "", "__qc_group_key_2": float64(2)}, {"host": nil, "__qc_group_key_1": "", "__qc_group_key_2": float64(3)}})
	for _, row := range got {
		if _, ok := row["host"]; !ok {
			row["host"] = nil
		}
	}
	assertGroupRows(t, got, []planRow{{"host": nil, "__qc_group_key_1": "", "__qc_group_null_1": float64(2), "total": float64(5)}})
}

func TestGroupingPoliciesCannotVerifyAsEquivalentWithoutEncoding(t *testing.T) {
	source := mapPlanSources(parseWithTimeout("kql", `T | summarize n=count() by host`), "spl")
	target := parseWithTimeout("spl", `search index=YOUR_INDEX | stats count AS n by host`)
	if sameQuery(source, target, "spl") {
		t.Fatal("retained and dropped null groups verified as equal")
	}
	query := `T | where isnotnull(host) or x>0 | summarize n=count() by host`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Output == "" {
		t.Fatalf("OR guard query lost support: %+v", r)
	}
	got := groupNativeRowsWithInitialFilter(t, r.Output, []planRow{{"x": float64(1)}, {"host": "", "x": float64(0)}, {"x": float64(0)}})
	for _, row := range got {
		if _, ok := row["host"]; !ok {
			row["host"] = nil
		}
	}
	assertGroupRows(t, got, []planRow{{"host": nil, "n": float64(1)}, {"host": "", "n": float64(1)}})
}
func TestGroupingMultipleKeysAndEmptyInput(t *testing.T) {
	rows := []planRow{{"region": "x"}, {"host": "", "region": "x"}, {"host": float64(0), "region": ""}, {"host": float64(0)}, {"host": float64(0), "region": nil}}
	for _, f := range []struct {
		source, target, query string
		want                  []planRow
	}{
		{"kql", "spl", `T | summarize n=count() by host,region`, []planRow{{"host": nil, "region": "x", "n": float64(1)}, {"host": "", "region": "x", "n": float64(1)}, {"host": float64(0), "region": "", "n": float64(1)}, {"host": float64(0), "region": nil, "n": float64(2)}}},
		{"spl", "kql", `search index=a | stats count AS n by host,region`, []planRow{{"host": "", "region": "x", "n": float64(1)}, {"host": float64(0), "region": "", "n": float64(1)}}},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Output == "" {
			t.Fatalf("missing multikey conversion: %+v", r)
		}
		got := groupNativeRows(t, f.target, r.Output, rows)
		for _, row := range got {
			for _, key := range []string{"host", "region"} {
				if _, ok := row[key]; !ok {
					row[key] = nil
				}
			}
		}
		assertGroupRows(t, got, f.want)
		assertGroupRows(t, groupNativeRows(t, f.target, r.Output, nil), nil)
	}
	for _, language := range []string{"spl", "kql"} {
		query := map[string]string{"spl": `search index=a | stats count AS n`, "kql": `T | summarize n=count()`}[language]
		assertGroupRows(t, groupNativeRows(t, language, query, nil), []planRow{{"n": float64(0)}})
	}
}
func TestIncompleteGroupingWrapperCannotLoseAuthoredStages(t *testing.T) {
	for _, query := range []string{
		strings.TrimSuffix(groupedCountSPL, ` | fields - __qc_group_null_1 __qc_group_key_1`),
		strings.Replace(groupedCountSPL, `null(), __qc_group_key_1`, `"different", __qc_group_key_1`, 1),
		strings.Replace(groupedCountSPL, `by __qc_group_null_1, __qc_group_key_1`, `by __qc_group_key_1`, 1),
		strings.Replace(groupedCountSPL, `count AS n`, `sum(__qc_group_key_1) AS n`, 1),
		strings.Replace(groupedCountSPL, `count AS n`, `count AS host`, 1),
		strings.Replace(groupedCountSPL, `fields - __qc_group_null_1 __qc_group_key_1`, `fields - __qc_group_null_1`, 1),
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Output != "" {
			t.Fatalf("partial grouping wrapper collapsed: %q: %+v", query, r)
		}
	}
}

func assertGroupRows(t *testing.T, got, want []planRow) {
	t.Helper()
	keys := func(rows []planRow) []string {
		r := []string{}
		for _, row := range rows {
			b, _ := json.Marshal(row)
			r = append(r, string(b))
		}
		sort.Strings(r)
		return r
	}
	if !reflect.DeepEqual(keys(got), keys(want)) {
		t.Fatalf("group rows got %v want %v", got, want)
	}
}
func groupNativeRows(t *testing.T, language, query string, input []planRow) []planRow {
	t.Helper()
	rows := []planRow{}
	for _, row := range input {
		rows = append(rows, clonePlanRow(row))
	}
	if language == "kql" {
		q := kql.AnalyzeQuery(query)
		if len(q.Errors) > 0 || q.ExpressionIncomplete {
			t.Fatalf("native KQL rejected: %+v", q.Errors)
		}
		for _, s := range q.Dataflow.Stages {
			switch s.Command {
			case "where":
				f := filterAtStage(fromKQL(q.Expression), s.PipeStage)
				rows = slices.DeleteFunc(rows, func(row planRow) bool { return !oraclePredicate(t, f, row) })
			case "summarize":
				groups := []string{}
				terms := []aggregateTerm{}
				for _, b := range q.Dataflow.Bindings {
					if b.StageID == s.ID && b.Kind == "group" {
						groups = append(groups, b.Field)
					}
				}
				for _, a := range q.Aggregations {
					if a.StageID == s.ID {
						terms = append(terms, aggregateTerm{function: a.Function, field: a.Field, column: a.Column, empty: "zero"})
					}
				}
				rows = groupNativeAggregate(t, rows, groups, terms, false)
			default:
				t.Fatalf("group KQL oracle stage %q", s.Command)
			}
		}
		return rows
	}
	q := spl.AnalyzeQuery(query)
	if len(q.Errors) > 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
		t.Fatalf("native SPL rejected wrapper: %+v", q)
	}
	for _, s := range q.Dataflow.Stages {
		switch s.Command {
		case "search":
		case "eval":
			bindings := []spl.FieldBinding{}
			for _, b := range q.Dataflow.Bindings {
				if b.StageID == s.ID {
					bindings = append(bindings, b)
				}
			}
			slices.SortFunc(bindings, func(a, b spl.FieldBinding) int { return a.Ordinal - b.Ordinal })
			for _, b := range bindings {
				expr, err := parser.ParseExpr(strings.ReplaceAll(b.Expression, "if(", "choose("))
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					row[b.Field] = groupNativeScalar(t, expr, row)
				}
			}
		case "stats":
			groups := []string{}
			terms := []aggregateTerm{}
			for _, b := range q.Dataflow.Bindings {
				if b.StageID == s.ID && b.Kind == "group" {
					groups = append(groups, b.Field)
				}
			}
			for _, a := range q.Aggregations {
				if a.StageID == s.ID {
					terms = append(terms, aggregateTerm{function: a.Function, field: a.Field, column: a.Column, empty: "null"})
				}
			}
			rows = groupNativeAggregate(t, rows, groups, terms, true)
		case "fields":
			fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s.Source), "fields -")))
			for _, row := range rows {
				for _, f := range fields {
					delete(row, f)
				}
			}
		default:
			t.Fatalf("group SPL oracle stage %q", s.Command)
		}
	}
	return rows
}

func groupNativeRowsWithInitialFilter(t *testing.T, query string, rows []planRow) []planRow {
	t.Helper()
	q := spl.AnalyzeQuery(query)
	var text strings.Builder
	text.WriteString("search index=a")
	for _, stage := range q.Dataflow.Stages {
		if stage.Command == "search" {
			continue
		}
		if stage.Command == "where" {
			f := filterAtStage(fromSPL(q.Expression), stage.PipeStage)
			rows = slices.DeleteFunc(rows, func(row planRow) bool { return !oraclePredicate(t, f, row) })
			continue
		}
		text.WriteString(" | " + strings.TrimSpace(stage.Source))
	}
	return groupNativeRows(t, "spl", text.String(), rows)
}
func groupNativeScalar(t *testing.T, x ast.Expr, row planRow) any {
	t.Helper()
	switch x := x.(type) {
	case *ast.Ident:
		return row[x.Name]
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, e := strconv.Unquote(x.Value)
			if e != nil {
				t.Fatal(e)
			}
			return s
		}
		n, e := strconv.ParseFloat(x.Value, 64)
		if e != nil {
			t.Fatal(e)
		}
		return n
	case *ast.BinaryExpr:
		if x.Op == token.EQL {
			return reflect.DeepEqual(groupNativeScalar(t, x.X, row), groupNativeScalar(t, x.Y, row))
		}
	case *ast.CallExpr:
		name := x.Fun.(*ast.Ident).Name
		switch name {
		case "isnull":
			return groupNativeScalar(t, x.Args[0], row) == nil
		case "null":
			return nil
		case "choose":
			if groupNativeScalar(t, x.Args[0], row) == true {
				return groupNativeScalar(t, x.Args[1], row)
			}
			return groupNativeScalar(t, x.Args[2], row)
		case "coalesce":
			for _, a := range x.Args {
				if v := groupNativeScalar(t, a, row); v != nil {
					return v
				}
			}
			return nil
		}
	}
	t.Fatalf("independent group scalar oracle lacks %T", x)
	return nil
}
func groupNativeAggregate(t *testing.T, rows []planRow, fields []string, terms []aggregateTerm, dropNull bool) []planRow {
	t.Helper()
	groups := map[string][]planRow{}
	if len(fields) == 0 {
		groups[""] = rows
	}
	for _, row := range rows {
		if len(fields) == 0 {
			break
		}
		key := []any{}
		missing := false
		for _, f := range fields {
			key = append(key, row[f])
			missing = missing || row[f] == nil
		}
		if dropNull && missing {
			continue
		}
		b, _ := json.Marshal(key)
		groups[string(b)] = append(groups[string(b)], row)
	}
	out := []planRow{}
	for _, rows := range groups {
		row := planRow{}
		if len(rows) > 0 {
			for _, f := range fields {
				row[f] = rows[0][f]
			}
		}
		for _, a := range terms {
			if a.function == "count" {
				row[a.column] = float64(len(rows))
				continue
			}
			values := []float64{}
			for _, r := range rows {
				if x, ok := r[a.field].(float64); ok {
					values = append(values, x)
				}
			}
			if len(values) == 0 {
				if a.function == "sum" && a.empty == "zero" {
					row[a.column] = float64(0)
				} else {
					row[a.column] = nil
				}
				continue
			}
			v := values[0]
			if a.function == "sum" {
				v = 0
			}
			for _, x := range values {
				switch a.function {
				case "sum":
					v += x
				case "min":
					v = min(v, x)
				case "max":
					v = max(v, x)
				default:
					t.Fatal(fmt.Sprintf("group oracle aggregate %q", a.function))
				}
			}
			row[a.column] = v
		}
		out = append(out, row)
	}
	return out
}
