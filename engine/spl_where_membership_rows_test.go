package converter

import (
	"reflect"
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
)

// Read complete native syntax independently of the converter's predicate IR.
// This extends the finite row reader with membership; all other fixture stages
// are consumed by the existing independent syntax reader, including dead input.
func membershipPipelineRows(t *testing.T, text string, data map[string][]planRow) []planRow {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	source := strings.TrimPrefix(strings.TrimSpace(parts[0]), "search ")
	source = strings.TrimPrefix(source, "index=")
	if source == "" || strings.ContainsAny(source, " =()[]") {
		t.Fatalf("unknown fixture source %q", parts[0])
	}
	rows := []planRow{}
	for _, r := range data[source] {
		rows = append(rows, clonePlanRow(r))
	}
	for _, part := range parts[1:] {
		cmd, args, _ := strings.Cut(strings.TrimSpace(part), " ")
		switch cmd {
		case "where":
			p := membershipRowReader{t: t, tokens: splStringTruthTokens(t, membershipFixtureComments(t, args))}
			f := p.or()
			if p.at != len(p.tokens) {
				t.Fatalf("unconsumed WHERE %v", p.tokens[p.at:])
			}
			kept := []planRow{}
			for _, r := range rows {
				if f(r) == 1 {
					kept = append(kept, r)
				}
			}
			rows = kept
		case "union":
			for _, branch := range splStringSyntaxParts(t, args, ',') {
				branch = strings.TrimSpace(branch)
				if len(branch) < 2 || branch[0] != '[' || branch[len(branch)-1] != ']' {
					t.Fatalf("unknown branch %q", branch)
				}
				rows = append(rows, membershipPipelineRows(t, branch[1:len(branch)-1], data)...)
			}
		default:
			rows = splStringNativeRows(t, "spl", "index=fixture | "+part, map[string][]planRow{"fixture": rows})
		}
	}
	return rows
}

func TestSPLOwnedWhereMembershipPreservesOrderedBags(t *testing.T) {
	alpha := []planRow{{"id": float64(0)}, {"id": float64(1), "x": nil, "y": float64(1)}, {"id": float64(2), "x": float64(-2), "y": float64(-2)}, {"id": float64(3), "x": float64(-1), "y": float64(0)}, {"id": float64(4), "x": float64(0), "y": float64(0)}, {"id": float64(5), "x": float64(1), "y": float64(1)}, {"id": float64(6), "x": float64(2), "y": float64(1)}, {"id": float64(7), "x": float64(3), "y": float64(3)}, {"id": float64(8), "x": float64(-1), "y": nil}, {"id": float64(9), "x": float64(4)}, {"id": float64(10), "x": float64(2), "y": float64(2)}, {"id": float64(11), "x": nil, "y": nil}, {"id": float64(12), "x": float64(4), "y": float64(0)}}
	beta := []planRow{{"id": float64(14), "x": float64(-1)}, {"id": float64(15), "x": float64(9)}, {"id": float64(16), "x": nil}, {"id": float64(17), "x": float64(2)}, {"id": float64(17), "x": float64(2)}}
	for _, tc := range []struct {
		name, source, want string
		ids                []int
	}{
		{"two Scalars", `index=alpha | where in(x,-1,2) AND in(y,-1,1) | table id`, `Source | where ((x == -1 or x == 2) and (y == -1 or y == 1)) | project id`, []int{6}},
		{"repeated Scalar", `index=alpha | where in(x,-1,2) OR in(x,-1,2) | table id`, `Source | where (x == -1 or x == 2) | project id`, []int{3, 6, 8, 10}},
		{"two WHERE stages", `index=alpha | where in(x,-1,2) | where NOT in(y,-2,3) | table id`, `Source | where ((x == -1 or x == 2) and ((not (isnull(y)) and not (y == -2)) and (not (isnull(y)) and not (y == 3)))) | project id`, []int{3, 6, 10}},
		{"after selecting cut", `index=alpha | sort 0 +id | head 2 | where in(x,-1,2) | table id`, `Source | sort by id asc nulls last | take 2 | where (x == -1 or x == 2) | project id`, []int{}},
		{"before selecting cut", `index=alpha | where in(x,-1,2) | sort 0 +id | head 2 | table id`, `Source | where (x == -1 or x == 2) | sort by id asc nulls last | take 2 | project id`, []int{3, 6}},
		{"prior overwrite", `index=alpha | eval copy=x | eval x=7 | where in(copy,-1,2) | table id`, `Source | extend copy=x | extend x=7 | where (copy == -1 or copy == 2) | project id`, []int{3, 6, 8, 10}},
		{"branch-local", `index=alpha | union [search index=beta | where in(x,-1,2)] | table id`, `Source_1 | union (Source_2 | where (x == -1 or x == 2)) | project id`, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 17, 17}},
		{"common after branch", `index=alpha | union [search index=beta] | where in(x,-1,2) | table id`, `Source_1 | union (Source_2) | where (x == -1 or x == 2) | project id`, []int{3, 6, 8, 10, 14, 17, 17}},
		{"signed zero", `index=alpha | where in(x,-0,2) | table id`, `Source | where (x == -0 or x == 2) | project id`, []int{4, 6, 10}},
		{"duplicate members", `index=alpha | where in(x,-1,-1,2) | table id`, `Source | where (x == -1 or x == -1 or x == 2) | project id`, []int{3, 6, 8, 10}},
		{"comments", "index=alpha | where in(x,```member```-1,2) | table id", `Source | where (x == -1 or x == 2) | project id`, []int{3, 6, 8, 10}},
		{"empty input still parsed", `index=alpha | head 0 | where in(x,-1,2) | table id`, `Source | take 0 | where (x == -1 or x == 2) | project id`, []int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceRows := membershipPipelineRows(t, tc.source, map[string][]planRow{"alpha": alpha, "beta": beta})
			ids := []int{}
			for _, row := range sourceRows {
				ids = append(ids, int(row["id"].(float64)))
			}
			if !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("authored source bag: %v want %v", ids, tc.ids)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("ordered source changed/refused: %+v; want %q", r, tc.want)
			}
			native := kql.AnalyzeQuery(r.Output)
			if len(native.Errors) != 0 {
				t.Fatalf("emitted target not accepted by pinned public syntax: %+v", native)
			}
			data := map[string][]planRow{"Source": alpha, "Source_1": alpha, "Source_2": beta}
			target := splStringNativeRows(t, "kql", r.Output, data)
			ids = []int{}
			for _, row := range target {
				ids = append(ids, int(row["id"].(float64)))
			}
			if !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("target bag: %v want %v", ids, tc.ids)
			}
			same := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
			if same.Output != tc.source || same.Status != "success" {
				t.Fatalf("native source bytes changed: %+v", same)
			}
		})
	}
}

// Independent comment lexer: quotes preserve their exact payload; only an
// entire triple-backtick comment becomes lexical whitespace.
func membershipFixtureComments(t *testing.T, s string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(s); {
		if quote != 0 {
			b.WriteByte(s[i])
			if s[i] == '\\' {
				i++
				if i == len(s) {
					t.Fatal("unclosed fixture escape")
				}
				b.WriteByte(s[i])
			} else if s[i] == quote {
				quote = 0
			}
			i++
			continue
		}
		if s[i] == '"' || s[i] == '\'' {
			quote = s[i]
			b.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "```") {
			end := strings.Index(s[i+3:], "```")
			if end < 0 {
				t.Fatal("unclosed fixture comment")
			}
			i += 3 + end + 3
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	if quote != 0 {
		t.Fatal("unclosed fixture quote")
	}
	return b.String()
}
