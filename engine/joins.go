package converter

import (
	"context"
	"fmt"
	kql "github.com/craftedsignal/kql-parser"
	spl "github.com/craftedsignal/spl-parser"
	"slices"
	"strconv"
	"strings"
)

func planRowBound(p parsedSource) (uint64, bool) {
	var n uint64
	known := false
	for _, stage := range p.stages {
		switch stage.kind {
		case "limit":
			x, err := strconv.ParseUint(stage.count, 10, 64)
			if err != nil {
				return 0, false
			}
			if !known || x < n {
				n = x
				known = true
			}
		case "aggregate":
			if len(stage.fields) == 0 {
				n = 1
				known = true
			}
		case "union", "append":
			for _, branch := range stage.branches {
				right, ok := planRowBound(branch)
				if !known || !ok || right > ^uint64(0)-n {
					known = false
					break
				}
				n += right
			}
		case "join":
			return 0, false
		}
	}
	return n, known
}
func closedPlanFields(p parsedSource) ([]string, bool) {
	fields := []string{}
	known := false
	for _, stage := range normalizeStages(p.stages) {
		switch stage.kind {
		case "project":
			fields = slices.Clone(stage.fields)
			known = true
		case "aggregate":
			fields = slices.Clone(stage.fields)
			for _, a := range stage.aggregates {
				fields = append(fields, a.column)
			}
			known = true
		case "assign":
			if known {
				for _, a := range stage.assignments {
					if !slices.Contains(fields, a.field) {
						fields = append(fields, a.field)
					}
				}
			}
		case "rename":
			if known {
				for i, field := range fields {
					for _, a := range stage.assignments {
						if a.value.text == field {
							fields[i] = a.field
							break
						}
					}
				}
			}
		case "drop":
			if known {
				fields = slices.DeleteFunc(fields, func(field string) bool { return slices.Contains(stage.fields, field) })
			}
		case "union", "append", "join":
			known = false
		}
	}
	return fields, known
}
func validateJoinShape(left parsedSource, stage queryStage) error {
	if len(stage.branches) != 1 || len(stage.fields) == 0 || (stage.joinKind != "inner" && stage.joinKind != "leftouter") {
		return fmt.Errorf("This join needs explicit inner/leftouter semantics and equal field keys.")
	}
	leftFields, leftKnown := closedPlanFields(left)
	rightFields, rightKnown := closedPlanFields(stage.branches[0])
	if !leftKnown || !rightKnown {
		return fmt.Errorf("A lossless join needs explicit projected/aggregated input schemas to preserve colliding output fields.")
	}
	for _, key := range stage.fields {
		if !slices.Contains(leftFields, key) || !slices.Contains(rightFields, key) || slices.Contains(leftFields, key+"1") || slices.Contains(rightFields, key+"1") {
			return fmt.Errorf("The join key/duplicate-key output schema cannot be mapped unambiguously.")
		}
	}
	for _, field := range rightFields {
		if slices.Contains(leftFields, field) && !slices.Contains(stage.fields, field) {
			return fmt.Errorf("This join has overlapping non-key fields that need an explicit collision mapping.")
		}
	}
	return nil
}
func chooseUnionKind(left parsedSource, branches []parsedSource) string {
	stream := streamingPlan(left)
	for _, branch := range branches {
		stream = stream && streamingPlan(branch)
	}
	if stream {
		return "union"
	}
	for _, branch := range branches {
		n, ok := planRowBound(branch)
		if !ok || n > 50000 {
			return "union"
		}
	}
	return "append"
}
func foldJoinKeyDrops(p *parsedSource, part parsedSource) bool {
	if len(p.stages) == 0 || len(part.stages) != 1 || part.stages[0].kind != "drop" {
		return false
	}
	join := &p.stages[len(p.stages)-1]
	if join.kind != "join" || !join.keepRightKeys {
		return false
	}
	fields := []string{}
	for _, key := range join.fields {
		fields = append(fields, key+"1")
	}
	if !slices.Equal(fields, part.stages[0].fields) {
		return false
	}
	join.keepRightKeys = false
	return true
}
func stripJoinKeyCopies(right parsedSource, keys []string) (parsedSource, bool) {
	if len(right.stages) < len(keys) {
		return right, false
	}
	start := len(right.stages) - len(keys)
	for i, key := range keys {
		stage := right.stages[start+i]
		if stage.kind != "assign" || len(stage.assignments) != 1 || stage.assignments[0].field != key+"1" || stage.assignments[0].value.kind != "field" || stage.assignments[0].value.text != key {
			return right, false
		}
	}
	right.stages = right.stages[:start]
	return right, true
}
func kqlJoinPlanStage(ctx context.Context, q *kql.SemanticQuery, stage kql.DataflowStage) (queryStage, int, bool) {
	if len(stage.Inputs) != 2 || !strings.HasPrefix(stage.Inputs[1].QueryPath, "joins/") {
		return queryStage{}, 0, false
	}
	index, err := strconv.Atoi(strings.TrimPrefix(stage.Inputs[1].QueryPath, "joins/"))
	if err != nil || index < 0 || index >= len(q.Joins) {
		return queryStage{}, 0, false
	}
	join := q.Joins[index]
	if join.Type != "inner" && join.Type != "leftouter" || len(join.LeftFields) > 0 || len(join.RightFields) > 0 || len(join.JoinFields) == 0 || join.Subquery == nil || join.Subquery.Dataflow == nil || join.Subquery.Dataflow.OutputScopeID != stage.Inputs[1].ScopeID {
		return queryStage{}, 0, false
	}
	text := strings.TrimSpace(stage.Source)
	open := strings.IndexByte(text, '(')
	if open < 0 {
		return queryStage{}, 0, false
	}
	prefix := strings.Fields(text[:open])
	if len(prefix) != 2 || prefix[0] != "join" || prefix[1] != "kind="+join.Type {
		return queryStage{}, 0, false
	}
	body, rest, ok := splitNested(text[open:], '(', ')')
	if !ok {
		return queryStage{}, 0, false
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "on ") {
		return queryStage{}, 0, false
	}
	keys, ok := simpleFields(strings.TrimSpace(rest[3:]), ",")
	if !ok || !slices.Equal(keys, join.JoinFields) {
		return queryStage{}, 0, false
	}
	right := sourceFromKQLContext(ctx, join.Subquery, strings.TrimSpace(body))
	if !right.complete || right.unsupported != "" {
		return queryStage{}, 0, false
	}
	return queryStage{kind: "join", joinKind: join.Type, fields: keys, branches: []parsedSource{right}, keepRightKeys: true}, index, true
}
func splJoinPlanStage(ctx context.Context, q *spl.SemanticQuery, stage spl.DataflowStage) (queryStage, int, bool) {
	if len(stage.Inputs) != 2 || !strings.HasPrefix(stage.Inputs[1].QueryPath, "joins/") {
		return queryStage{}, 0, false
	}
	index, err := strconv.Atoi(strings.TrimPrefix(stage.Inputs[1].QueryPath, "joins/"))
	if err != nil || index < 0 || index >= len(q.Joins) {
		return queryStage{}, 0, false
	}
	join := q.Joins[index]
	if join.Subquery == nil || join.Subquery.Dataflow == nil || join.Subquery.Dataflow.OutputScopeID != stage.Inputs[1].ScopeID {
		return queryStage{}, 0, false
	}
	text := strings.TrimSpace(stage.Source)
	open := strings.IndexByte(text, '[')
	if open < 0 {
		return queryStage{}, 0, false
	}
	_, rest, ok := splitNested(text[open:], '[', ']')
	if !ok || strings.TrimSpace(rest) != "" {
		return queryStage{}, 0, false
	}
	right := sourceFromSPLContext(ctx, join.Subquery)
	if !right.complete || right.unsupported != "" {
		return queryStage{}, 0, false
	}
	if join.IsAppend {
		if strings.TrimSpace(text[:open]) != "append" {
			return queryStage{}, 0, false
		}
		return queryStage{kind: "append", branches: []parsedSource{right}}, index, true
	}
	if join.Dataset != nil || join.Alias != nil || len(join.JoinFields) == 0 || join.Options["max"] != "0" || join.Type != "inner" && join.Type != "left" && join.Type != "outer" {
		return queryStage{}, 0, false
	}
	for key, value := range join.Options {
		switch key {
		case "type", "max":
		case "overwrite":
			if value != "true" && value != "false" {
				return queryStage{}, 0, false
			}
		case "usetime":
			if value != "false" {
				return queryStage{}, 0, false
			}
		default:
			return queryStage{}, 0, false
		}
	}
	// Every prefix token must be a modeled option or explicit join key.
	keys := []string{}
	for _, word := range strings.Fields(strings.TrimSpace(strings.TrimPrefix(text[:open], "join"))) {
		if key, value, option := strings.Cut(word, "="); option {
			if join.Options[key] != value {
				return queryStage{}, 0, false
			}
		} else {
			for _, key := range strings.Split(word, ",") {
				if key != "" {
					decoded, ok := simpleFieldToken(key, "spl")
					if !ok {
						return queryStage{}, 0, false
					}
					keys = append(keys, decoded)
				}
			}
		}
	}
	if !slices.Equal(keys, join.JoinFields) {
		return queryStage{}, 0, false
	}
	kind := "inner"
	if join.Type != "inner" {
		kind = "leftouter"
	}
	right, keep := stripJoinKeyCopies(right, keys)
	return queryStage{kind: "join", joinKind: kind, fields: keys, branches: []parsedSource{right}, keepRightKeys: keep}, index, true
}
