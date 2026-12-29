package plan

import "testing"

func hasOpaqueIdentity(items []*Opaque, want *Opaque) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestExpandedDeclarationOwnershipDischargesOnlyConsumedOrigins(t *testing.T) {
	staleExpanded := &Opaque{Span: Span{Start: 10, End: 11}, Lang: KQL, Text: "x", Reason: DataSource}
	ordinaryOrigin := &Opaque{Span: Span{Start: 12, End: 19}, Lang: KQL, Text: "Events", Reason: DataSource}
	expanded := &Let{Name: "F", Expanded: true, Params: []Param{{Name: "arg", Type: "long"}}, Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"x"}, Origin: staleExpanded}}, Span: Span{Start: 0, End: 12}}
	text := "let F=(arg:long){x}"
	q := &Query{Lang: KQL, Text: text, Lets: []*Let{expanded}, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}, Origin: ordinaryOrigin}}}
	expanded.Span = Span{Start: 0, End: len(text)}
	got := Opaques(q)
	if hasOpaqueIdentity(got, staleExpanded) || !hasOpaqueIdentity(got, ordinaryOrigin) {
		t.Fatalf("consumed body origin or ordinary named source ownership was mishandled: %#v", got)
	}
	if q.Lets[0] != expanded || expanded.Table == nil || expanded.Table.Source.Origin != staleExpanded || expanded.Params[0].Name != "arg" {
		t.Fatal("consumption mutated or replaced the original declaration")
	}
	if err := Coverage(q); err != nil {
		t.Fatalf("original source coverage changed: %v", err)
	}

	staleUnexpanded := &Opaque{Span: staleExpanded.Span, Lang: KQL, Text: staleExpanded.Text, Reason: DataSource}
	unexpanded := &Let{Name: "F", Params: []Param{{Name: "arg", Type: "long"}}, Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"x"}, Origin: staleUnexpanded}}, Span: expanded.Span}
	q.Lets = []*Let{unexpanded}
	if got := Opaques(q); !hasOpaqueIdentity(got, staleUnexpanded) {
		t.Fatalf("unexpanded unused declaration lost its origin: %#v", got)
	}

	staleHidden := &Opaque{Span: staleExpanded.Span, Lang: KQL, Text: staleExpanded.Text, Reason: DataSource}
	stage := &Opaque{Span: Span{Start: 13, End: 17}, Lang: KQL, Text: "myst", Reason: NotMapped}
	block := &Opaque{Span: Span{Start: 18, End: 21}, Lang: KQL, Text: "//x", Reason: Comment}
	q.Lets = []*Let{{Name: "F", Expanded: true, Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"x"}, Origin: staleHidden}}}}
	q.Blocks = []*Opaque{block}
	q.Root.Stages = []Stage{&Filter{Cond: &OpaqueExpr{Span: Span{Start: 12, End: 13}, Lang: KQL, Text: "F?", Reason: NotMapped}}}
	got = Opaques(q)
	foundExpression := false
	for _, opaque := range got {
		foundExpression = foundExpression || opaque.Text == "F?"
	}
	if !hasOpaqueIdentity(got, staleHidden) || !foundExpression || !hasOpaqueIdentity(got, block) {
		t.Fatalf("opaque expression uncertainty or root/block ownership was lost: %#v", got)
	}

	q.Root.Stages = []Stage{stage}
	got = Opaques(q)
	if !hasOpaqueIdentity(got, staleHidden) || !hasOpaqueIdentity(got, stage) || !hasOpaqueIdentity(got, block) {
		t.Fatalf("opaque stage uncertainty or root/block ownership was lost: %#v", got)
	}
}

func TestExpandedDeclarationOwnershipRetainsScalarWithRawUse(t *testing.T) {
	value := &OpaqueExpr{Span: Span{Start: 5, End: 10}, Lang: KQL, Text: "legacy()", Reason: NotMapped}
	let := &Let{Name: "F", Expanded: true, Value: value, Span: Span{Start: 0, End: 11}}
	q := &Query{Lang: KQL, Text: "let F=legacy()", Lets: []*Let{let}, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}, Stages: []Stage{&Filter{Cond: &Cmp{Op: Eq, L: F("F"), R: F("Score")}}}}}
	got := Opaques(q)
	foundValue := false
	for _, opaque := range got {
		if opaque.Span == value.Span && opaque.Text == value.Text {
			foundValue = true
		}
	}
	if !foundValue {
		t.Fatalf("expanded scalar with remaining raw use lost its value obligation: %#v", got)
	}
	if q.Lets[0] != let || let.Value != value || let.Span != (Span{Start: 0, End: 11}) {
		t.Fatal("raw-use accounting mutated original scalar declaration")
	}
}

func TestExpandedDeclarationOwnershipUsesExactPointerAndConservativeShadowing(t *testing.T) {
	span := Span{Start: 0, End: 8}
	firstOpaque := &Opaque{Span: Span{Start: 4, End: 5}, Lang: KQL, Text: "x", Reason: DataSource}
	secondOpaque := &Opaque{Span: firstOpaque.Span, Lang: firstOpaque.Lang, Text: firstOpaque.Text, Reason: firstOpaque.Reason}
	first := &Let{Name: "Shared", Expanded: true, Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"x"}, Origin: firstOpaque}}, Span: span}
	second := &Let{Name: "Shared", Table: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"x"}, Origin: secondOpaque}}, Span: span}
	q := &Query{Lang: KQL, Lets: []*Let{first, second}, Root: &Pipeline{Source: &Source{Kind: SourceNamed, Names: []string{"Events"}}}}
	got := Opaques(q)
	if hasOpaqueIdentity(got, firstOpaque) || !hasOpaqueIdentity(got, secondOpaque) {
		t.Fatalf("same-name no-use decision did not use exact declaration pointer: %#v", got)
	}

	q.Root.Stages = []Stage{&Filter{Cond: F("Shared")}}
	got = Opaques(q)
	if !hasOpaqueIdentity(got, firstOpaque) || !hasOpaqueIdentity(got, secondOpaque) {
		t.Fatalf("same-name raw use should retain both declaration obligations: %#v", got)
	}
}
