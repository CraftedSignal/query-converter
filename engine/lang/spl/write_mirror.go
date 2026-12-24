package spl

// SPL joins from the left only. A join that keeps the rows of its right side is
// the join from the left with the two sides changed.

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var fromTheLeft = map[plan.JoinKind]plan.JoinKind{
	plan.JoinRightOuter: plan.JoinLeftOuter,
	plan.JoinRightSemi:  plan.JoinLeftSemi,
	plan.JoinRightAnti:  plan.JoinLeftAnti,
}

func fromTheRight(st plan.Stage) bool {
	j, ok := st.(*plan.Join)
	return ok && fromTheLeft[j.Kind] != "" && j.Right != nil
}

// turned is q with every join from the right turned around. q itself is not
// changed.
func turned(q *plan.Query) *plan.Query {
	found := false
	for _, p := range plan.Pipelines(q) {
		found = found || slices.ContainsFunc(p.Stages, fromTheRight)
	}
	if !found {
		return q
	}
	// Mapping gives copies of the pipelines, which may then be changed.
	out := *q
	out.Root = plan.MapPipeline(q.Root, func(e plan.Expr) plan.Expr { return e })
	for _, p := range plan.Pipelines(&out) {
		for i := 0; i < len(p.Stages); i++ {
			if !fromTheRight(p.Stages[i]) {
				continue
			}
			join := *p.Stages[i].(*plan.Join)
			rows := &plan.Pipeline{Span: p.Span, Source: p.Source, Stages: slices.Clip(p.Stages[:i])}
			right := join.Right
			join.Kind, join.Right = fromTheLeft[join.Kind], rows
			join.Keys = slices.Clone(join.Keys)
			for k := range join.Keys {
				join.Keys[k].Left, join.Keys[k].Right = join.Keys[k].Right, join.Keys[k].Left
			}
			stages := append(slices.Clip(right.Stages), &join)
			p.Source, p.Stages, i = right.Source, append(stages, p.Stages[i+1:]...), len(right.Stages)
		}
	}
	return &out
}
