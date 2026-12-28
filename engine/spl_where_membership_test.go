package converter

import (
	"context"
	spl "github.com/craftedsignal/spl-parser"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Handwritten ID bags cover missing/null and field-reference comparisons.
func TestSPLOwnedWhereMembershipOriginalSixteen(t *testing.T) {
	rows := []planRow{}
	rows = append(rows, planRow{"id": float64(0)})
	rows = append(rows, planRow{"id": float64(1), "x": nil, "y": float64(1)})
	rows = append(rows, planRow{"id": float64(2), "x": float64(-2), "y": float64(-2)})
	rows = append(rows, planRow{"id": float64(3), "x": float64(-1), "y": float64(0)})
	rows = append(rows, planRow{"id": float64(4), "x": float64(0), "y": float64(0)})
	rows = append(rows, planRow{"id": float64(5), "x": float64(1), "y": float64(1)})
	rows = append(rows, planRow{"id": float64(6), "x": float64(2), "y": float64(1)})
	rows = append(rows, planRow{"id": float64(7), "x": float64(3), "y": float64(3)})
	rows = append(rows, planRow{"id": float64(8), "x": float64(-1), "y": nil})
	rows = append(rows, planRow{"id": float64(9), "x": float64(4)})
	rows = append(rows, planRow{"id": float64(10), "x": float64(2), "y": float64(2)})
	rows = append(rows, planRow{"id": float64(11), "x": nil, "y": nil})
	rows = append(rows, planRow{"id": float64(12), "x": float64(4), "y": float64(0)})
	for _, tc := range []struct {
		name, source, want string
		ids                []int
	}{
		{"function-negative", "index=alpha | where in(x,-1,2,3) | table id", "Source | where (x == -1 or x == 2 or x == 3) | project id", []int{3, 6, 7, 8, 10}},
		{"function-positive", "index=alpha | where in(x,1,2,3) | table id", "Source | where (x == 1 or x == 2 or x == 3) | project id", []int{5, 6, 7, 10}},
		{"keyword-negative", "index=alpha | where x IN(-1,2,3) | table id", "Source | where (x == -1 or x == 2 or x == 3) | project id", []int{3, 6, 7, 8, 10}},
		{"keyword-positive", "index=alpha | where x IN(1,2,3) | table id", "Source | where (x == 1 or x == 2 or x == 3) | project id", []int{5, 6, 7, 10}},
		{"not-function-negative", "index=alpha | where NOT in(x,-1,2,3) | table id", "Source | where ((not (isnull(x)) and not (x == -1)) and (not (isnull(x)) and not (x == 2)) and (not (isnull(x)) and not (x == 3))) | project id", []int{2, 4, 5, 9, 12}},
		{"not-function-positive", "index=alpha | where NOT in(x,1,2,3) | table id", "Source | where ((not (isnull(x)) and not (x == 1)) and (not (isnull(x)) and not (x == 2)) and (not (isnull(x)) and not (x == 3))) | project id", []int{2, 3, 4, 8, 9, 12}},
		{"and-field-reference-negative", "index=alpha | where in(x,-1,2,3) AND x=y | table id", "Source | where ((x == -1 or x == 2 or x == 3) and x == y) | project id", []int{7, 10}},
		{"and-field-reference-positive", "index=alpha | where in(x,1,2,3) AND x=y | table id", "Source | where ((x == 1 or x == 2 or x == 3) and x == y) | project id", []int{5, 7, 10}},
		{"or-field-inequality-negative", "index=alpha | where in(x,-1,2,3) OR x!=y | table id", "Source | where ((x == -1 or x == 2 or x == 3) or (not ((not (isnull(x)) and isnull(y))) and (not ((isnull(x) and not (isnull(y)))) and x != y))) | project id", []int{3, 6, 7, 8, 10, 12}},
		{"or-field-inequality-positive", "index=alpha | where in(x,1,2,3) OR x!=y | table id", "Source | where ((x == 1 or x == 2 or x == 3) or (not ((not (isnull(x)) and isnull(y))) and (not ((isnull(x) and not (isnull(y)))) and x != y))) | project id", []int{3, 5, 6, 7, 10, 12}},
		{"null-presence-or-negative", "index=alpha | where isnull(x) OR in(x,-1,2,3) | table id", "Source | where (isnull(x) or (x == -1 or x == 2 or x == 3)) | project id", []int{0, 1, 3, 6, 7, 8, 10, 11}},
		{"null-presence-or-positive", "index=alpha | where isnull(x) OR in(x,1,2,3) | table id", "Source | where (isnull(x) or (x == 1 or x == 2 or x == 3)) | project id", []int{0, 1, 5, 6, 7, 10, 11}},
		{"nested-not-negative", "index=alpha | where NOT (in(x,-1,2,3) OR x=y) | table id", "Source | where (((not (isnull(x)) and not (x == -1)) and (not (isnull(x)) and not (x == 2)) and (not (isnull(x)) and not (x == 3))) and (not ((not (isnull(x)) and isnull(y))) and (not ((isnull(x) and not (isnull(y)))) and not (x == y)))) | project id", []int{12}},
		{"nested-not-positive", "index=alpha | where NOT (in(x,1,2,3) OR x=y) | table id", "Source | where (((not (isnull(x)) and not (x == 1)) and (not (isnull(x)) and not (x == 2)) and (not (isnull(x)) and not (x == 3))) and (not ((not (isnull(x)) and isnull(y))) and (not ((isnull(x) and not (isnull(y)))) and not (x == y)))) | project id", []int{3, 12}},
		{"prior-sequential-copy-negative", "index=alpha | eval copy=x | where in(copy,-1,2,3) AND NOT (copy=y) | table id", "Source | extend copy=x | where ((copy == -1 or copy == 2 or copy == 3) and (not ((not (isnull(copy)) and isnull(y))) and (not ((isnull(copy) and not (isnull(y)))) and not (copy == y)))) | project id", []int{3, 6}},
		{"prior-sequential-copy-positive", "index=alpha | eval copy=x | where in(copy,1,2,3) AND NOT (copy=y) | table id", "Source | extend copy=x | where ((copy == 1 or copy == 2 or copy == 3) and (not ((not (isnull(copy)) and isnull(y))) and (not ((isnull(copy) and not (isnull(y)))) and not (copy == y)))) | project id", []int{6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := spl.AnalyzeQueryContext(context.Background(), tc.source)
			if len(q.Errors) != 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
				t.Fatalf("ownership lost: %+v", q)
			}
			if ids := membershipSourceIDs(t, tc.source, rows); !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("source IDs %v want %v", ids, tc.ids)
			}
			native := convertProven(Request{Source: "spl", Target: "spl", Query: tc.source})
			if native.Status != "success" || native.Output != tc.source {
				t.Fatalf("native bytes changed: %+v", native)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("owned WHERE refused/changed: %+v; want %q", r, tc.want)
			}
			ids := []int{}
			for _, row := range splStringNativeRows(t, "kql", r.Output, map[string][]planRow{"Source": rows}) {
				ids = append(ids, int(row["id"].(float64)))
			}
			if !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("target bag %v want %v", ids, tc.ids)
			}
		})
	}
}

// Independent complete-source numeric fixture reader. Neither native metadata nor
// converter IR supplies the expected operations or three-valued row semantics.
func membershipSourceIDs(t *testing.T, text string, input []planRow) []int {
	t.Helper()
	parts := splStringSyntaxParts(t, text, '|')
	if parts[0] != "index=alpha" {
		t.Fatalf("unknown source %q", parts[0])
	}
	rows := []planRow{}
	for _, r := range input {
		rows = append(rows, clonePlanRow(r))
	}
	for _, part := range parts[1:] {
		cmd, args, _ := strings.Cut(strings.TrimSpace(part), " ")
		switch cmd {
		case "eval":
			if args != "copy=x" {
				t.Fatalf("unknown assignment %q", part)
			}
			for _, r := range rows {
				if r["x"] == nil {
					delete(r, "copy")
				} else {
					r["copy"] = r["x"]
				}
			}
		case "where":
			p := membershipRowReader{t: t, tokens: splStringTruthTokens(t, args)}
			f := p.or()
			if p.at != len(p.tokens) {
				t.Fatalf("unconsumed tokens %v", p.tokens[p.at:])
			}
			kept := []planRow{}
			for _, r := range rows {
				if f(r) == 1 {
					kept = append(kept, r)
				}
			}
			rows = kept
		case "table":
			if args != "id" {
				t.Fatalf("unknown projection %q", part)
			}
		default:
			t.Fatalf("unknown stage %q", part)
		}
	}
	ids := []int{}
	for _, r := range rows {
		ids = append(ids, int(r["id"].(float64)))
	}
	return ids
}

type membershipRowReader struct {
	t      *testing.T
	tokens []string
	at     int
}

func (p *membershipRowReader) take(s string) bool {
	if p.at < len(p.tokens) && strings.EqualFold(p.tokens[p.at], s) {
		p.at++
		return true
	}
	return false
}
func (p *membershipRowReader) word() string {
	if p.at == len(p.tokens) {
		p.t.Fatal("missing token")
	}
	s := p.tokens[p.at]
	p.at++
	return s
}
func (p *membershipRowReader) need(s string) {
	if !p.take(s) {
		p.t.Fatalf("missing %s", s)
	}
}
func (p *membershipRowReader) or() splStringRowTruth {
	left := p.and()
	for p.take("OR") {
		a, b := left, p.and()
		left = func(r planRow) int {
			x, y := a(r), b(r)
			if x == 1 || y == 1 {
				return 1
			}
			if x < 0 || y < 0 {
				return -1
			}
			return 0
		}
	}
	return left
}
func (p *membershipRowReader) and() splStringRowTruth {
	left := p.atom()
	for p.take("AND") {
		a, b := left, p.atom()
		left = func(r planRow) int {
			x, y := a(r), b(r)
			if x == 0 || y == 0 {
				return 0
			}
			if x < 0 || y < 0 {
				return -1
			}
			return 1
		}
	}
	return left
}
func (p *membershipRowReader) atom() splStringRowTruth {
	if p.take("NOT") {
		f := p.atom()
		return func(r planRow) int {
			x := f(r)
			if x < 0 {
				return x
			}
			return 1 - x
		}
	}
	if p.take("(") {
		f := p.or()
		p.need(")")
		return f
	}
	first := p.word()
	field := first
	if strings.EqualFold(first, "isnull") {
		p.need("(")
		field = p.word()
		p.need(")")
		return func(r planRow) int {
			if r[field] == nil {
				return 1
			}
			return 0
		}
	}
	function := strings.EqualFold(first, "in")
	if function {
		p.need("(")
		field = p.word()
		p.need(",")
	}
	if function || p.take("IN") {
		if !function {
			p.need("(")
		}
		members := []float64{}
		for {
			n, err := strconv.ParseFloat(p.word(), 64)
			if err != nil {
				p.t.Fatal(err)
			}
			members = append(members, n)
			if p.take(")") {
				break
			}
			p.need(",")
		}
		return func(r planRow) int {
			if r[field] == nil {
				return -1
			}
			for _, n := range members {
				if r[field] == n {
					return 1
				}
			}
			return 0
		}
	}
	op, right := p.word(), p.word()
	if op != "=" && op != "!=" {
		p.t.Fatalf("unknown comparison %s", op)
	}
	return func(r planRow) int {
		a, b := r[field], r[right]
		if a == nil || b == nil {
			return -1
		}
		v := reflect.DeepEqual(a, b)
		if op == "!=" {
			v = !v
		}
		if v {
			return 1
		}
		return 0
	}
}

func TestSPLOwnedWhereMembershipQuotedIdentity(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`index=alpha | where in('a.b',-1,2) | table id`, `Source | where (["a.b"] == -1 or ["a.b"] == 2) | project id`},
		{`index=alpha | where in('and',-1,2) | table id`, `Source | where (["and"] == -1 or ["and"] == 2) | project id`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			q := spl.AnalyzeQuery(tc.source)
			if q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
				t.Fatalf("complete owned original lost: %+v", q)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want {
				t.Fatalf("literal field/number identity changed: %+v; want %q", r, tc.want)
			}
		})
	}
}

func TestSPLOwnedWhereMembershipDigitWordsStayExplicitBoundary(t *testing.T) {
	// The complete original Scalar owns these tokens, but DIGIT_WORD does not
	// prove a numeric member. Do not silently reinterpret its text as NUMBER.
	for _, source := range []string{`index=alpha | where in(x,-1e1,2e0) | table id`, `index=alpha | where in(x,-1,2e0) | table id`} {
		q := spl.AnalyzeQuery(source)
		if q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
			t.Fatalf("valid original lost native ownership: %+v", q)
		}
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" || r.Status != "unsupported" {
			t.Fatalf("unmodeled numeric token guessed: %+v", r)
		}
		native := convertProven(Request{Source: "spl", Target: "spl", Query: source})
		if native.Output != source || native.Status != "success" {
			t.Fatalf("native original changed: %+v", native)
		}
	}
}
