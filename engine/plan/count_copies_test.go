package plan

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Failure inventory is frozen in the lane's expectations.json before the
// implementation: scope/schema/binding admission, partial mutation, each mutable
// accepted-owner view, and source span accounting. These are isolated IR rules
// whose public Convert counterparts are covered in count_copy_normal_form_test.
func copyNFCount() *Aggregate {
	return &Aggregate{Span: Span{Start: 10, End: 30}, Aggs: []Agg{{Span: Span{Start: 20, End: 30}, Name: "n", Fn: AggCount, Native: "count"}}}
}

func copyNFExtend() *Extend {
	return &Extend{Span: Span{Start: 33, End: 48}, Sets: []Assign{{Span: Span{Start: 40, End: 48}, Name: "copy", Value: F("n")}}}
}

func copyNFDump(stages []Stage) string {
	return Dump(&Query{Root: &Pipeline{Source: &Source{Kind: SourceNone}, Stages: stages}})
}

func TestNormalizeCountCopiesValues(t *testing.T) {
	for _, c := range []struct {
		name string
		rows []map[string]any
		keys []Key
		want []map[string]any
	}{
		{"empty", nil, nil, []map[string]any{{"n": 0, "copy": 0}}},
		{"two rows", []map[string]any{{}, {}}, nil, []map[string]any{{"n": 2, "copy": 2}}},
		{"groups", []map[string]any{{"k": "A"}, {"k": "A"}, {"k": "B"}}, []Key{{Name: "k"}}, []map[string]any{{"k": "A", "n": 2, "copy": 2}, {"k": "B", "n": 1, "copy": 1}}},
		{"empty groups", nil, []Key{{Name: "k"}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, e := copyNFCount(), copyNFExtend()
			a.Keys = c.keys
			stages := []Stage{a, e}
			before := copyNFDump(stages)
			got := NormalizeCountCopies(stages)
			if len(got) != 1 {
				t.Fatalf("normal form: %s", copyNFDump(got))
			}
			out := got[0].(*Aggregate)
			if out.Scope != PerGroup || len(out.Aggs) != 2 || out.Aggs[0].Name != "n" || out.Aggs[1].Name != "copy" || out.Span != (Span{Start: 10, End: 48}) || out.Aggs[1].Span != e.Sets[0].Span {
				t.Fatalf("output owner: %+v", out)
			}
			// Execute the actual returned count nodes on the independent finite
			// rows. Expected schemas/values above come from count and grouping.
			groups := map[any][]map[string]any{}
			var order []any
			if len(out.Keys) == 0 {
				groups[nil], order = c.rows, []any{nil}
			} else {
				for _, row := range c.rows {
					key := row[out.Keys[0].Name]
					if _, present := groups[key]; !present {
						order = append(order, key)
					}
					groups[key] = append(groups[key], row)
				}
			}
			var values []map[string]any
			for _, key := range order {
				row := map[string]any{}
				if len(out.Keys) > 0 {
					row[out.Keys[0].Name] = key
				}
				for _, agg := range out.Aggs {
					if agg.Fn != AggCount || len(agg.Args) != 0 || agg.Cond != nil {
						t.Fatalf("not the promised count: %+v", agg)
					}
					row[agg.Name] = len(groups[key])
				}
				values = append(values, row)
			}
			if !reflect.DeepEqual(values, c.want) {
				t.Fatalf("values = %v, want %v", values, c.want)
			}
			if copyNFDump(stages) != before {
				t.Fatal("normalization changed its input")
			}
			if twice := NormalizeCountCopies(got); copyNFDump(twice) != copyNFDump(got) {
				t.Fatal("normal form is not idempotent")
			}
		})
	}
}

func TestNormalizeCountCopiesAdmission(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*Aggregate, *Extend)
	}{
		{"empty", func(a *Aggregate, e *Extend) { e.Sets = nil }},
		{"per row", func(a *Aggregate, e *Extend) { a.Scope = PerRow }},
		{"running", func(a *Aggregate, e *Extend) { a.Scope = Running }},
		{"key target", func(a *Aggregate, e *Extend) { a.Keys = []Key{{Name: "copy"}} }},
		{"aggregate target", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "copy", Fn: AggSum, Args: []Expr{F("x")}})
		}},
		{"overwritten source", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "n", Fn: AggSum, Args: []Expr{F("x")}})
		}},
		{"duplicate source", func(a *Aggregate, e *Extend) { a.Aggs = append(a.Aggs, a.Aggs[0]) }},
		{"duplicate destination", func(a *Aggregate, e *Extend) { e.Sets = append(e.Sets, e.Sets[0]) }},
		{"mixed", func(a *Aggregate, e *Extend) {
			e.Sets = append(e.Sets, Assign{Name: "b", Value: &Lit{Kind: Int, Text: "1"}})
		}},
		{"same step chain", func(a *Aggregate, e *Extend) {
			e.Sets = append(e.Sets, Assign{Name: "b", Value: F("copy")})
			e.Sequential = true
		}},
		{"conditional", func(a *Aggregate, e *Extend) { a.Aggs[0].Cond = &Cmp{Op: Eq, L: F("x"), R: &Lit{Kind: Int, Text: "1"}} }},
		{"field count", func(a *Aggregate, e *Extend) { a.Aggs[0].Args = []Expr{F("x")} }},
		{"limited count", func(a *Aggregate, e *Extend) { a.Aggs[0].Max = "2" }},
		{"tuple count", func(a *Aggregate, e *Extend) { a.Aggs[0].Names = []string{"n", "other"} }},
		{"nondeterministic source", func(a *Aggregate, e *Extend) { a.Aggs[0].Fn = AggAny; a.Aggs[0].Args = []Expr{F("x")} }},
		{"unknown sibling", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "m", Native: "mystery", Args: []Expr{F("x")}})
		}},
		{"star sibling", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "m", Fn: AggValues, Args: []Expr{&Star{}}})
		}},
		{"argmax returned field", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "t", Fn: AggArgMax, Args: []Expr{F("t"), F("copy")}})
		}},
		{"argmin returned field", func(a *Aggregate, e *Extend) {
			a.Aggs = append(a.Aggs, Agg{Name: "t", Fn: AggArgMin, Args: []Expr{F("t"), F("copy")}})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, e := copyNFCount(), copyNFExtend()
			c.change(a, e)
			stages := []Stage{a, e}
			before := copyNFDump(stages)
			if got := NormalizeCountCopies(stages); len(got) != 2 || got[0] != a || got[1] != e || copyNFDump(got) != before {
				t.Fatalf("excluded input changed: %s", copyNFDump(got))
			}
			if copyNFDump(stages) != before {
				t.Fatal("rejected input mutated")
			}
		})
	}
}

func TestNormalizeCountCopiesOwnsAcceptedView(t *testing.T) {
	a, e := copyNFCount(), copyNFExtend()
	a.Keys = []Key{{Name: "k", Value: &Call{Fn: FnToString, Args: []Expr{F("raw_key")}}}}
	a.Aggs = append(a.Aggs, Agg{Name: "sample", Names: []string{"sample"}, Fn: AggAny, Args: []Expr{&Call{Fn: FnToInt, Args: []Expr{F("x")}}}, Cond: &Cmp{Op: Eq, L: F("flag"), R: Str("yes")}})
	stages := []Stage{a, e}
	before, _ := json.Marshal(stages)
	got := NormalizeCountCopies(stages)[0].(*Aggregate)
	for _, mutate := range []func(){
		func() { got.Aggs[0].Name = "changed_count" },
		func() { got.Aggs[1].Names[0] = "changed_tuple" },
		func() { got.Keys[0].Value.(*Call).Args[0].(*Field).Name = "changed_key" },
		func() { got.Aggs[1].Args[0].(*Call).Args[0].(*Field).Name = "changed_argument" },
		func() { got.Aggs[1].Cond.(*Cmp).L.(*Field).Name = "changed_condition" },
	} {
		mutate()
		now, _ := json.Marshal(stages)
		if !bytes.Equal(before, now) {
			t.Fatal("mutating returned owner changed input view")
		}
	}
	returned, _ := json.Marshal(got)
	for _, mutate := range []func(){
		func() { a.Aggs[0].Name = "input_count" },
		func() { a.Aggs[1].Names[0] = "input_tuple" },
		func() { a.Keys[0].Value.(*Call).Args[0].(*Field).Name = "input_key" },
		func() { a.Aggs[1].Args[0].(*Call).Args[0].(*Field).Name = "input_argument" },
		func() { a.Aggs[1].Cond.(*Cmp).L.(*Field).Name = "input_condition" },
	} {
		mutate()
		now, _ := json.Marshal(got)
		if !bytes.Equal(returned, now) {
			t.Fatal("mutating input changed returned view")
		}
	}
}

func TestCountCopyCanonicalAdmissionBeforeSplitting(t *testing.T) {
	a, e := copyNFCount(), copyNFExtend()
	e.Sets = append(e.Sets, Assign{Name: "other", Value: &Lit{Kind: Int, Text: "1"}})
	got := Canon(&Query{Root: &Pipeline{Source: &Source{Kind: SourceNone}, Stages: []Stage{a, e}}}, Loose{})
	if strings.Contains(got, "copy=count()") || !strings.Contains(got, "extend copy=$n") {
		t.Fatalf("mixed assignment was admitted after splitting: %s", got)
	}
}
