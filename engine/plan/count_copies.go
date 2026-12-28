package plan

import (
	"strings"
)

// NormalizeCountCopies gives a fresh direct copy of an unconditional group
// count the same form as asking for that count under its second output name.
// It works on raw stages, before splitting multi-assignment Extend stages:
// mixed assignments and same-step alias chains are outside this normal form.
//
// Input nodes are never mutated. The returned slice is new; accepted Aggregate
// replacements own their mutable slices and expressions. Unchanged stages are
// borrowed immutable nodes. Use Copy for an independent mutable whole query.
func NormalizeCountCopies(stages []Stage) []Stage {
	var out []Stage
	for _, stage := range stages {
		e, ok := stage.(*Extend)
		if !ok || len(e.Sets) == 0 || len(out) == 0 {
			out = append(out, stage)
			continue
		}
		a, ok := out[len(out)-1].(*Aggregate)
		if !ok || a.Scope != PerGroup {
			out = append(out, stage)
			continue
		}
		counts := map[string]Agg{}
		used := map[string]int{}
		unknown := false
		reserve := func(name string) {
			used[name]++
			unknown = unknown || strings.Contains(name, "*")
		}
		for _, key := range a.Keys {
			reserve(key.Name)
		}
		for _, agg := range a.Aggs {
			if len(agg.Names) == 0 {
				reserve(agg.Name)
			} else {
				for _, name := range agg.Names {
					reserve(name)
				}
			}
			unknown = unknown || agg.Fn == "" || agg.Fn == AggArgMax || agg.Fn == AggArgMin
			for _, arg := range agg.Args {
				Walk(arg, func(e Expr) {
					_, star := e.(*Star)
					unknown = unknown || star
				})
			}
			if agg.Fn == AggCount && len(agg.Args) == 0 && agg.Cond == nil && agg.Max == "" && len(agg.Names) == 0 {
				counts[agg.Name] = agg
			}
		}
		if unknown {
			out = append(out, stage)
			continue
		}
		var copies []Agg
		for _, set := range e.Sets {
			f, field := set.Value.(*Field)
			if !field || used[set.Name] != 0 {
				break
			}
			count, exists := counts[f.Name]
			if !exists || used[f.Name] != 1 {
				break
			}
			count.Name, count.Span = set.Name, set.Span
			copies = append(copies, count)
			used[set.Name]++
		}
		if len(copies) != len(e.Sets) {
			out = append(out, stage)
			continue
		}
		copy := MapStage(a, func(value Expr) Expr { return value }).(*Aggregate)
		for i := range copy.Aggs {
			copy.Aggs[i].Names = append([]string(nil), a.Aggs[i].Names...)
		}
		copy.Aggs = append(copy.Aggs, copies...)
		copy.Span = cover(a.Span, e.Span)
		out[len(out)-1] = copy
	}
	return out
}
