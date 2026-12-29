package converter

import (
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Read actual query syntax, independent of parser bindings (which omit an
// authored absent pair), source normalization, and converter IR.
func renameSyntaxBag(t *testing.T, language, text string, data map[string][]planRow) []planRow {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	root := strings.TrimSpace(parts[0])
	if language == "spl" {
		root = strings.TrimPrefix(strings.TrimPrefix(root, "search "), "index=")
	}
	input, ok := data[root]
	if !ok {
		t.Fatalf("unknown literal source %q", root)
	}
	rows := []planRow{}
	for _, r := range input {
		rows = append(rows, clonePlanRow(r))
	}
	for _, raw := range parts[1:] {
		raw = strings.TrimSpace(raw)
		command, args, _ := strings.Cut(raw, " ")
		switch command {
		case "union", "append":
			open, close := "[", "]"
			if language == "kql" {
				open, close = "(", ")"
			}
			for _, branch := range splStringSyntaxParts(t, args, ',') {
				branch = strings.TrimSpace(branch)
				if !strings.HasPrefix(branch, open) || !strings.HasSuffix(branch, close) {
					t.Fatalf("unmodeled union %q", branch)
				}
				rows = append(rows, renameSyntaxBag(t, language, branch[1:len(branch)-1], data)...)
			}
		case "join":
			open, close := "[", "]"
			if language == "kql" {
				open, close = "(", ")"
			}
			start, end := strings.Index(args, open), strings.LastIndex(args, close)
			if start < 0 || end <= start {
				t.Fatal("bad join fixture")
			}
			keys := strings.Fields(strings.TrimSpace(args[:start]))
			key := "key"
			if language == "spl" && strings.Join(keys, " ") != "type=inner max=0 key" {
				t.Fatal("unmodeled SPL join options")
			}
			if language == "kql" && (strings.TrimSpace(args[:start]) != "kind=inner" || strings.TrimSpace(args[end+1:]) != "on key") {
				t.Fatal("unmodeled KQL join")
			}
			right := renameSyntaxBag(t, language, args[start+1:end], data)
			joined := []planRow{}
			for _, left := range rows {
				for _, r := range right {
					a, aok := left[key]
					b, bok := r[key]
					if !aok || !bok || a == nil || b == nil || a != b {
						continue
					}
					out := clonePlanRow(left)
					for name, value := range r {
						if name == key && language == "kql" {
							out[key+"1"] = value
						} else {
							out[name] = value
						}
					}
					joined = append(joined, out)
				}
			}
			rows = joined
		case "sort":
			key := strings.TrimSpace(args)
			if language == "spl" {
				key = strings.TrimPrefix(key, "0 +")
			} else {
				key = strings.TrimSuffix(strings.TrimPrefix(key, "by "), " asc nulls last")
			}
			key = strings.TrimSuffix(key, " asc")
			if key != "rightid" && key != "a" {
				t.Fatalf("unmodeled row sort %q", raw)
			}
			sort.SliceStable(rows, func(i, j int) bool {
				a, aok := rows[i][key].(float64)
				b, bok := rows[j][key].(float64)
				if !aok {
					return false
				}
				if !bok {
					return true
				}
				return a < b
			})
		case "head", "take":
			n, e := strconv.Atoi(strings.TrimSpace(args))
			if e != nil || n < 0 {
				t.Fatal("bad finite cut")
			}
			if n < len(rows) {
				rows = rows[:n]
			}
		default:
			prefix := "Source"
			if language == "spl" {
				prefix = "search index=alpha"
			}
			next, e := absentRenameSyntaxRows(language, prefix+" | "+raw, rows)
			if e != nil {
				t.Fatalf("actual %s syntax %q: %v", language, raw, e)
			}
			rows = next
		}
	}
	return rows
}

func TestSPLRenameCompositeAndJoinLiteralBags(t *testing.T) {
	data := map[string][]planRow{
		"alpha": {{"id": float64(7), "key": float64(7), "x": nil, "z": "old"}, {"id": float64(7), "key": float64(7), "x": "input", "z": float64(9)}, {"id": float64(0), "key": nil, "z": "old"}, {"id": float64(3), "z": "old"}},
		"beta":  {{"id": float64(8), "key": float64(7), "rightid": float64(1), "z": "kept?"}, {"id": float64(8), "key": float64(7), "rightid": float64(1), "x": "input"}, {"id": float64(9), "key": nil, "rightid": float64(2)}},
	}
	ids := []planRow{{"id": float64(7)}, {"id": float64(7)}, {"id": float64(0)}, {"id": float64(3)}, {"id": float64(8)}, {"id": float64(8)}, {"id": float64(9)}}
	for _, tc := range []struct {
		name, source string
		want         []planRow
	}{
		{"local", `search index=alpha | fields - x | rename x AS z | union [search index=beta | fields - x | rename x AS z] | table id`, ids},
		{"common", `search index=alpha | fields - x | union [search index=beta | fields - x] | rename x AS z | table id`, ids},
		{"mixed_local", `search index=alpha | fields - x | eval a=1,b=7,z=9 | rename a AS b,x AS z | union [search index=beta | fields - x | eval a=2,b=8,z=3 | rename x AS z,a AS b] | table id b`, []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}, {"id": float64(3), "b": float64(1)}, {"id": float64(8), "b": float64(2)}, {"id": float64(8), "b": float64(2)}, {"id": float64(9), "b": float64(2)}}},
		{"right_join_duplicate_null_keys", `search index=alpha | table key id | join type=inner max=0 key [search index=beta | fields - x | rename x AS z | sort 0 +rightid | head 2 | table key rightid] | table id rightid`, []planRow{{"id": float64(7), "rightid": float64(1)}, {"id": float64(7), "rightid": float64(1)}, {"id": float64(7), "rightid": float64(1)}, {"id": float64(7), "rightid": float64(1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if got.Status != "warning" || got.Output == "" {
				t.Fatalf("actual public source refused: %+v", got)
			}
			targetData := map[string][]planRow{"Source_1": data["alpha"], "Source_2": data["beta"]}
			if strings.Contains(tc.source, "join ") {
				// Independently declared target key schema is nullable long. KQL
				// missing long cells are null, while source SPL omits the cell.
				for name, rows := range targetData {
					detached := make([]planRow, len(rows))
					for i, row := range rows {
						detached[i] = clonePlanRow(row)
						if _, exists := row["key"]; !exists {
							detached[i]["key"] = nil
						}
					}
					targetData[name] = detached
				}
			}
			assertPlanRows(t, renameSyntaxBag(t, "spl", tc.source, data), tc.want)
			assertPlanRows(t, renameSyntaxBag(t, "kql", got.Output, targetData), tc.want)
			native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
			if native.Status != "success" || native.Output != tc.source {
				t.Fatal("native original bytes changed")
			}
		})
	}
}

func TestSPLRenameInventoryKeepsLiteralSuffixNamesAbsentInSPL(t *testing.T) {
	// Retains the exact previously withheld source. SPL APPEND does not synthesize
	// KQL type-suffix names. Both inputs produce only numeric a, then b is erased.
	const source = `search index=events | eval a=1 | table a | append [search index=other | eval a=2 | sort 0 +a | head 1 | table a] | eval b=a_string`
	const want = `Source_1 | extend a=1 | project a | union (Source_2 | extend a=2 | sort by a asc | take 1 | project a) | project-away b`
	data := map[string][]planRow{"events": {{"a": "old", "b": float64(9)}, {"a": nil, "b": "old"}}, "other": {{"a": "old", "b": float64(3)}}}
	expected := []planRow{{"a": float64(1)}, {"a": float64(1)}, {"a": float64(2)}}
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output != want || r.Status != "warning" {
		t.Fatalf("actual source lost definite absence: %+v", r)
	}
	assertPlanRows(t, renameSyntaxBag(t, "spl", source, data), expected)
	assertPlanRows(t, renameSyntaxBag(t, "kql", r.Output, map[string][]planRow{"Source_1": data["events"], "Source_2": data["other"]}), expected)
}

func TestSPLRenameCommonExplicitSuffixAbsenceStaysSourceSPL(t *testing.T) {
	const source = `search index=alpha | fields - a_string | union [search index=beta | fields - a_string] | rename a_string AS z | table id`
	const want = `Source_1 | project-away a_string | union (Source_2 | project-away a_string) | project-away z | project id`
	data := map[string][]planRow{"alpha": {{"id": float64(1), "a_string": "old", "z": float64(9)}, {"id": float64(1), "a_string": nil, "z": "old"}}, "beta": {{"id": float64(2), "z": "old"}}}
	expected := []planRow{{"id": float64(1)}, {"id": float64(1)}, {"id": float64(2)}}
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output != want || r.Status != "warning" {
		t.Fatalf("explicit source-SPL absence was lost to target suffix uncertainty: %+v", r)
	}
	assertPlanRows(t, renameSyntaxBag(t, "spl", source, data), expected)
	assertPlanRows(t, renameSyntaxBag(t, "kql", r.Output, map[string][]planRow{"Source_1": data["alpha"], "Source_2": data["beta"]}), expected)
}

func TestSPLRenameCommonExplicitAbsenceRetainsEmptyBranchWork(t *testing.T) {
	const source = `search index=alpha | fields - a_string | head 0 | union [search index=beta | fields - a_string] | rename a_string AS z | table id`
	data := map[string][]planRow{"alpha": {{"id": float64(1), "z": float64(9)}}, "beta": {{"id": float64(2), "z": "old"}, {"id": float64(2), "z": nil}}}
	want := []planRow{{"id": float64(2)}, {"id": float64(2)}}
	r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
	if r.Output == "" || r.Status != "warning" {
		t.Fatalf("explicit absence failed after real empty cut: %+v", r)
	}
	assertPlanRows(t, renameSyntaxBag(t, "spl", source, data), want)
	assertPlanRows(t, renameSyntaxBag(t, "kql", r.Output, map[string][]planRow{"Source_1": data["alpha"], "Source_2": data["beta"]}), want)
}
