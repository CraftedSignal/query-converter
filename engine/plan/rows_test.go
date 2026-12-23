package plan

import "testing"

func rowsOf(names []string, rows ...[]Expr) *Query {
	return &Query{Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceRows, Names: names, Rows: rows}}}
}

// Failure way 18 of plan_test.go.
func TestSourceRows(t *testing.T) {
	n := func(text string) Expr { return &Lit{Kind: Int, Text: text} }
	base := func() *Query {
		return rowsOf([]string{"name", "port"}, []Expr{Str("ssh"), n("22")}, []Expr{Str("rdp"), n("3389")})
	}
	if a, b := Canon(base(), Loose{}), Canon(base(), Loose{}); a != b {
		t.Errorf("the same rows give two texts:\n%s\n%s", a, b)
	}
	differ := map[string]*Query{
		"another cell":        rowsOf([]string{"name", "port"}, []Expr{Str("ssh"), n("22")}, []Expr{Str("rdp"), n("3390")}),
		"a row less":          rowsOf([]string{"name", "port"}, []Expr{Str("ssh"), n("22")}),
		"another column name": rowsOf([]string{"name", "p"}, []Expr{Str("ssh"), n("22")}, []Expr{Str("rdp"), n("3389")}),
		"cells the other way": rowsOf([]string{"name", "port"}, []Expr{n("22"), Str("ssh")}, []Expr{n("3389"), Str("rdp")}),
		"no rows at all":      {Lang: KQL, Root: &Pipeline{Source: &Source{Kind: SourceNone}}},
	}
	for name, q := range differ {
		if Canon(q, Loose{}) == Canon(base(), Loose{}) {
			t.Errorf("%s: the same text as the two rows", name)
		}
	}
	if got, want := Dump(base()), "kql\nsource rows [name, port] [(\"ssh\" 22) (\"rdp\" 3389)]\n"; got != want {
		t.Errorf("Dump:\n got  %q\n want %q", got, want)
	}
	// A copy owns its rows.
	q := base()
	c := MapPipeline(q.Root, func(e Expr) Expr {
		if lit, ok := e.(*Lit); ok && lit.Text == "22" {
			return n("23")
		}
		return e
	})
	if got := DumpPipeline(c); got != "{source rows [name, port] [(\"ssh\" 23) (\"rdp\" 3389)]}" {
		t.Errorf("the copy: %s", got)
	}
	c.Source.Rows[1][0] = Str("vnc")
	c.Source.Names[0] = "service"
	if got, want := Dump(q), Dump(base()); got != want {
		t.Errorf("changing the copy changed the plan:\n%s", got)
	}
}
