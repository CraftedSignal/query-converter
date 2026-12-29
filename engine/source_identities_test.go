package converter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
)

func TestNativePhysicalSourceLiterals(t *testing.T) {
	for _, tc := range []struct{ source, query, want, name string }{
		{"kql", `["alpha-beta"] | project code`, `search index=YOUR_INDEX | table code`, "alpha-beta"},
		{"kql", `let chosen=["Events.With.Dot"]; chosen | project code`, `search index=YOUR_INDEX | table code`, "Events.With.Dot"},
		{"kql", `let chosen=["事件 表.1"]; chosen | project code`, `search index=YOUR_INDEX | table code`, "事件 表.1"},
		{"kql", `["let"] | project code`, `search index=YOUR_INDEX | table code`, "let"},
		{"kql", `['001'] | project code`, `search index=YOUR_INDEX | table code`, "001"},
		{"kql", `["where"] | project code`, `search index=YOUR_INDEX | table code`, "where"},
		{"kql", `["事件 表.1"] | project code`, `search index=YOUR_INDEX | table code`, "事件 表.1"},
		{"kql", `['Events.With.Dot'] | project code`, `search index=YOUR_INDEX | table code`, "Events.With.Dot"},
		{"kql", `["Events.With.Dot"] | union (["Events.With.Dot"]) | project code`, `search index=YOUR_INDEX | union [ search index=YOUR_INDEX ] | table code`, "Events.With.Dot"},
		{"kql", `union ["alpha-beta"], ["001"] | project code`, `search index=YOUR_INDEX_1 | union [ search index=YOUR_INDEX_2 ] | table code`, "alpha-beta"},
		{"kql", `["Alpha"] | union (["alpha"]) | project code`, `search index=YOUR_INDEX_1 | union [ search index=YOUR_INDEX_2 ] | table code`, "Alpha"},
		{"spl", `search index=001 | table code`, `Source | project code`, "001"},
		{"spl", `search (index=001 OR index=1) | table code`, `union Source_1, Source_2 | project code`, "001"},
		{"kql", `Let | project code`, `search index=YOUR_INDEX | table code`, "Let"},
		{"kql", `Null | project code`, `search index=YOUR_INDEX | table code`, "Null"},
		{"spl", `search index=1e2 | table code`, `Source | project code`, "1e2"},
		{"spl", `search index=001 | union [search index="001"] | table code`, `Source | union (Source) | project code`, "001"},
		{"spl", `search index=alpha | union [search index=ALPHA] | table code`, `Source | union (Source) | project code`, "alpha"},
		{"spl", `search (index=alpha OR index=ALPHA) | table code`, `Source | project code`, "alpha"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			r := convertProven(Request{Source: tc.source, Target: map[string]string{"kql": "spl", "spl": "kql"}[tc.source], Query: tc.query})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("physical source changed: %+v; want %q", r, tc.want)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == "data-source-mapping" && strings.Contains(d.Message, tc.name) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing exact source identity %q: %+v", tc.name, r.Diagnostics)
			}
		})
	}
}

func TestNativePhysicalSourceLiteralsPreserveBags(t *testing.T) {
	for _, tc := range []struct {
		source, query string
		data          map[string][]planRow
		want          []planRow
	}{
		{"kql", `let chosen=["Events.With.Dot"]; chosen | project code`, map[string][]planRow{"Events.With.Dot": {{"code": float64(4)}}}, []planRow{{"code": float64(4)}}},
		{"spl", `search (index=001 OR index=1) | table code`, map[string][]planRow{"001": {{"code": float64(2)}}, "1": {{"code": float64(3)}}}, []planRow{{"code": float64(2)}, {"code": float64(3)}}},
		{"kql", `["事件 表.1"] | project code`, map[string][]planRow{"事件 表.1": {{"code": float64(7)}, {"code": float64(7)}}}, []planRow{{"code": float64(7)}, {"code": float64(7)}}},
		{"kql", `["Events.With.Dot"] | union (["Events.With.Dot"]) | project code`, map[string][]planRow{"Events.With.Dot": {{"code": float64(2)}}}, []planRow{{"code": float64(2)}, {"code": float64(2)}}},
		{"kql", `["Alpha"] | union (["alpha"]) | project code`, map[string][]planRow{"Alpha": {{"code": float64(2)}}, "alpha": {{"code": float64(3)}}}, []planRow{{"code": float64(2)}, {"code": float64(3)}}},
		{"spl", `search index=alpha | union [search index=ALPHA] | table code`, map[string][]planRow{"alpha": {{"code": float64(2)}}, "ALPHA": {{"code": float64(2)}}}, []planRow{{"code": float64(2)}, {"code": float64(2)}}},
		{"spl", `search (index=alpha OR index=ALPHA) | table code`, map[string][]planRow{"alpha": {{"code": float64(2)}}}, []planRow{{"code": float64(2)}}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			target := map[string]string{"kql": "spl", "spl": "kql"}[tc.source]
			r := convertProven(Request{Source: tc.source, Target: target, Query: tc.query})
			if r.Status != "warning" {
				t.Fatalf("no translation: %+v", r)
			}
			p := parseWithTimeout(tc.source, tc.query)
			p.stages = normalizeStages(p.stages)
			assertPlanRows(t, runPlanOracle(t, p, tc.data), tc.want)
			mapped := mapPlanSources(p, target)
			targetData := map[string][]planRow{}
			walkPlanSources(&mapped, func(s *selector) {
				for i, n := range scopeSourceNames(*s) {
					targetData[mappedSourceNames(*s, target)[i]] = tc.data[n]
				}
			})
			q := parseWithTimeout(target, r.Output)
			q.stages = normalizeStages(q.stages)
			assertPlanRows(t, runPlanOracle(t, q, targetData), tc.want)
		})
	}
}

func TestNativePhysicalSourceLiteralsRejectUnrepresentedScope(t *testing.T) {
	for _, q := range []string{`let | project code`, `Events | union (let) | project code`, `union let, Events | project code`, `Events.With.Dot | project code`, `database("prod").Events | project code`, `['database'].['table'] | project code`, `['a*'] | project code`, `['a?'] | project code`, `['a]b'] | project code`, `union withsource=origin ['Alpha'], ['Beta'] | project code`} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: q})
		if r.Output != "" {
			t.Fatalf("source expression lost: %q %+v", q, r)
		}
	}
}

func TestNativePhysicalSourceLiteralsPreserveNativeModel(t *testing.T) {
	q := `["alpha-beta"] | project code`
	native := kql.AnalyzeQuery(q)
	before, _ := json.Marshal(native)
	p := sourceFromKQLContext(context.Background(), native, q)
	if p.unsupported != "" {
		t.Fatalf("literal rejected: %+v", p)
	}
	after, _ := json.Marshal(native)
	if string(before) != string(after) {
		t.Fatal("source model mutated")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = sourceFromKQLContext(ctx, native, q)
	if p.complete || !p.resource {
		t.Fatalf("cancellation ignored: %+v", p)
	}
}

func TestPhysicalSourceTokenOwnershipAndNativeLimits(t *testing.T) {
	for _, name := range []string{"Alpha", "let", "001", "alpha-beta", "事件 表.1", strings.Repeat("é", 1024)} {
		source := "[" + quoted(name) + "]"
		got, ok := kqlPhysicalSourceName(context.Background(), source)
		if !ok || got != name {
			t.Fatalf("literal %q became %q (%v)", source, got, ok)
		}
	}
	for _, source := range []string{`let`, `true`, `where`, `Alpha.Beta`, `database("prod").Alpha`, `['Alpha'].['Beta']`, `["a*"]`, `["a?"]`, `Alpha // comment`, "Alpha\x00", string([]byte{0xff}), "[" + quoted(strings.Repeat("é", 1025)) + "]"} {
		if got, ok := kqlPhysicalSourceName(context.Background(), source); ok {
			t.Fatalf("unowned source %q became %q", source, got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := kqlPhysicalSourceName(ctx, `["Alpha"]`); ok {
		t.Fatal("cancelled source token accepted")
	}
	q := `["Alpha"] | project code`
	for _, mutate := range []func(*kql.SemanticQuery){
		func(p *kql.SemanticQuery) { p.DataSources = []string{"Beta"} },
		func(p *kql.SemanticQuery) { p.Pipelines[0].Source = "Alpha" },
		func(p *kql.SemanticQuery) { p.Pipelines[0].Parent = 1 },
		func(p *kql.SemanticQuery) { p.Pipelines[0].Operator = "union" },
		func(p *kql.SemanticQuery) { p.DataSourcePatterns = []string{"Alpha*"} },
	} {
		p := kql.AnalyzeQuery(q)
		mutate(p)
		plan := sourceFromKQLContext(context.Background(), p, q)
		if plan.unsupported == "" && plan.invalid == "" && plan.complete {
			t.Fatalf("detached source accepted: %+v", plan)
		}
	}
}
