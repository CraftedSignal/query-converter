package converter

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	kql "github.com/craftedsignal/kql-parser"
	spl "github.com/craftedsignal/spl-parser"
)

func sourceFromKQL(q *kql.SemanticQuery, query string) parsedSource {
	return sourceFromKQLContext(context.Background(), q, query)
}
func sourceFromSPL(q *spl.SemanticQuery) parsedSource {
	return sourceFromSPLContext(context.Background(), q)
}
func sourceFromKQLContext(ctx context.Context, q *kql.SemanticQuery, query string) (p parsedSource) {
	ctx, outerSnapshotPlan := beginSnapshotPlan(ctx)
	defer func() {
		if ctx.Err() != nil {
			p.complete = false
			p.resource = true
		} else if issue := validateKQLClosedScopes(ctx, q, p); issue != nil {
			if issue.invalid != "" {
				p.invalid = issue.invalid
			} else {
				p.unsupported = issue.mapping
			}
		}
		if outerSnapshotPlan && p.invalid == "" && ctx.Err() == nil {
			p = prepareAssignmentSnapshots(ctx, p)
		}
		if ctx.Err() != nil {
			p.complete = false
			p.resource = true
		}
	}()
	if len(q.LetStatements) != 0 || len(q.LetDeclarations) != 0 || q.BindingGraph != nil {
		if duplicate := duplicateRootKQLLet(ctx, query); duplicate != "" && len(q.Errors) == 0 {
			p = result(q.ExpressionIncomplete, q.Errors, nil, "")
			p.invalid = fmt.Sprintf("KQL variable %q is already declared in the same scope. Use distinct names or a genuine nested scope; repeated root declarations have no latest-wins execution semantics.", duplicate)
			return p
		}
		return kqlLetPlan(ctx, q, query)
	}
	if q.Dataflow != nil {
		for _, stage := range q.Dataflow.Stages {
			if stage.Command == "join" {
				return kqlBranchPlan(ctx, q, query)
			}
			if stage.Command == "union" {
				if _, ok := plainKQLUnionSources(ctx, q, query); !ok {
					return kqlBranchPlan(ctx, q, query)
				}
				break
			}
		}
	}
	return sourceFromKQLLinear(ctx, q, query)
}
func sourceFromSPLContext(ctx context.Context, q *spl.SemanticQuery) (p parsedSource) {
	ctx, outerSnapshotPlan := beginSnapshotPlan(ctx)
	ctx = withSPLRenameProof(ctx)
	defer func() {
		if outerSnapshotPlan && ctx.Err() == nil {
			p = prepareAssignmentSnapshots(ctx, p)
		}
		if ctx.Err() != nil {
			p.complete = false
			p.resource = true
		}
	}()
	if q.Dataflow != nil {
		for _, stage := range q.Dataflow.Stages {
			if stage.Command == "union" || stage.Command == "join" || stage.Command == "append" {
				return splBranchPlan(ctx, q)
			}
		}
	}
	return sourceFromSPLLinear(ctx, q)
}
func streamingPlan(p parsedSource) bool {
	for _, stage := range p.stages {
		switch stage.kind {
		case "filter", "assign", "rename":
		case "union":
			for _, branch := range stage.branches {
				if !streamingPlan(branch) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}
func hasPlanBranches(p parsedSource) bool {
	for _, stage := range p.stages {
		if len(stage.branches) > 0 {
			return true
		}
	}
	return false
}
func walkPlanSources(p *parsedSource, visit func(*selector)) {
	visit(&p.selector)
	for i := range p.stages {
		for j := range p.stages[i].branches {
			walkPlanSources(&p.stages[i].branches[j], visit)
		}
	}
}
func scopeSourceNames(scope selector) []string {
	if len(scope.names) > 0 {
		return scope.names
	}
	return []string{scope.name}
}
func mapPlanSources(p parsedSource, target string) parsedSource {
	if target != "kql" && target != "spl" {
		return p
	}
	keys := []string{}
	slots := map[string]int{}
	walkPlanSources(&p, func(scope *selector) {
		for _, name := range scopeSourceNames(*scope) {
			key := physicalSourceMapKey(*scope, name)
			if _, ok := slots[key]; !ok {
				slots[key] = len(keys)
				keys = append(keys, key)
			}
		}
	})
	prefix := "Source"
	if target == "spl" {
		prefix = "YOUR_INDEX"
	}
	walkPlanSources(&p, func(scope *selector) {
		scope.mapped = nil
		for _, name := range scopeSourceNames(*scope) {
			mapped := prefix
			if len(keys) > 1 {
				mapped += "_" + strconv.Itoa(slots[physicalSourceMapKey(*scope, name)]+1)
			}
			scope.mapped = append(scope.mapped, mapped)
		}
	})
	return p
}
func planSourceMappings(p parsedSource, target string) []string {
	messages := []string{}
	seen := map[string]bool{}
	walkPlanSources(&p, func(scope *selector) {
		for i, name := range scopeSourceNames(*scope) {
			mapped := mappedSourceNames(*scope, target)[i]
			if seen[mapped] {
				continue
			}
			seen[mapped] = true
			messages = append(messages, fmt.Sprintf("Map %s source %q to %s", scope.kind, name, mapped))
		}
	})
	return messages
}

// splitNested consumes one complete delimited item. Strings and nested groups
// are recognized structurally; the returned text is reparsed, never emitted.
func splitNested(text string, open, close byte) (string, string, bool) {
	text = strings.TrimSpace(text)
	if len(text) == 0 || text[0] != open {
		return "", text, false
	}
	depth := 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				if i+1 < len(text) && text[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		if c == open {
			depth++
		}
		if c == close {
			depth--
			if depth == 0 {
				return text[1:i], text[i+1:], true
			}
		}
	}
	return "", text, false
}
func kqlUnionBranches(ctx context.Context, source string) ([]string, bool) {
	source = strings.TrimSpace(source)
	if !strings.HasPrefix(strings.ToLower(source), "union ") {
		return nil, false
	}
	source = strings.TrimSpace(source[len("union"):])
	branches := []string{}
	for source != "" {
		var branch, rest string
		var ok bool
		if source[0] == '(' {
			branch, rest, ok = splitNested(source, '(', ')')
		} else {
			var comma bool
			branch, rest, comma = strings.Cut(source, ",")
			if comma {
				rest = "," + rest
			}
			branch = strings.TrimSpace(branch)
			_, ok = kqlPhysicalSourceName(ctx, branch)
		}
		if !ok {
			return nil, false
		}
		branches = append(branches, strings.TrimSpace(branch))
		rest = strings.TrimSpace(rest)
		if rest == "" {
			break
		}
		if rest[0] != ',' {
			return nil, false
		}
		source = strings.TrimSpace(rest[1:])
		if source == "" {
			return nil, false
		}
	}
	return branches, len(branches) > 0
}
func splUnionBranches(source string) ([]string, bool) {
	source = strings.TrimSpace(source)
	if !strings.HasPrefix(strings.ToLower(source), "union ") {
		return nil, false
	}
	source = strings.TrimSpace(source[len("union"):])
	branches := []string{}
	for source != "" {
		branch, rest, ok := splitNested(source, '[', ']')
		if !ok {
			return nil, false
		}
		branches = append(branches, strings.TrimSpace(branch))
		source = strings.TrimSpace(rest)
		if strings.HasPrefix(source, ",") {
			source = strings.TrimSpace(source[1:])
		}
	}
	return branches, len(branches) > 0
}
func kqlStageExpression(e *kql.SemanticExpression, id string) (*kql.SemanticExpression, bool) {
	if e == nil {
		return nil, true
	}
	if e.Condition != nil {
		if e.Condition.StageID == id {
			return e, true
		}
		return nil, true
	}
	if e.Scalar != nil {
		if e.Scalar.StageID == id {
			return e, true
		}
		return nil, true
	}
	children := []*kql.SemanticExpression{}
	for _, child := range e.Children {
		part, ok := kqlStageExpression(child, id)
		if !ok {
			return nil, false
		}
		if part != nil {
			children = append(children, part)
		}
	}
	if len(children) == 0 {
		return nil, true
	}
	if len(children) != len(e.Children) && string(e.Operator) != "and" {
		return nil, false
	}
	if len(children) == 1 && string(e.Operator) != "not" {
		return children[0], true
	}
	copy := *e
	copy.Children = children
	return &copy, true
}
func kqlOwnedFilter(q *kql.SemanticQuery, id string) (*filter, bool) {
	if q.Expression != nil {
		tree, ok := kqlStageExpression(q.Expression, id)
		return fromKQL(tree), ok && tree != nil
	}
	var found *filter
	for _, fragment := range q.ExpressionFragments {
		tree, ok := kqlStageExpression(fragment, id)
		if !ok {
			return nil, false
		}
		if tree != nil {
			if found != nil {
				return nil, false
			}
			found = fromKQL(tree)
		}
	}
	return found, found != nil
}
func kqlBranchPlan(ctx context.Context, q *kql.SemanticQuery, query string) parsedSource {
	failure := result(q.ExpressionIncomplete, q.Errors, nil, "The authored KQL query plan could not be reconstructed completely.")
	if len(q.Errors) > 0 || q.Dataflow == nil || len(q.Pipelines) == 0 || len(q.LetStatements) > 0 || len(q.LetDeclarations) > 0 || len(q.DataSourcePatterns) > 0 {
		return failure
	}
	stageByID := map[string]kql.DataflowStage{}
	for _, stage := range q.Dataflow.Stages {
		stageByID[stage.ID] = stage
	}
	for _, d := range q.Dataflow.Diagnostics {
		stage, ok := stageByID[d.StageID]
		if !ok {
			return failure
		}
		if d.Code == "unresolved_field_binding" && stage.Command == "where" {
			continue
		}
		if d.Code == "unsupported_stage_dataflow" && (stage.Command == "union" || stage.Command == "project" || stage.Command == "join") && d.Message == "unrepresented "+stage.Command+" output" {
			continue
		}
		return failure
	}
	root := q.Pipelines[0]
	if root.Parent != -1 {
		return failure
	}
	if root.Source != "" {
		prefix, _, _ := strings.Cut(query, "|")
		if strings.TrimSpace(prefix) != root.Source {
			return failure
		}
	} else if len(q.Dataflow.Stages) == 0 || !strings.HasPrefix(strings.TrimSpace(query), strings.TrimSpace(q.Dataflow.Stages[0].Source)) {
		return failure
	}
	used := map[int]bool{}
	usedJoins := map[int]bool{}
	coveredFilters := map[string]bool{}
	var build func(int) (parsedSource, bool)
	build = func(pipeline int) (parsedSource, bool) {
		if used[pipeline] {
			return parsedSource{}, false
		}
		used[pipeline] = true
		native := q.Pipelines[pipeline]
		p := parsedSource{complete: true, selector: selector{kind: "kql"}}
		if native.Source != "" {
			name, ok := kqlPhysicalSourceName(ctx, native.Source)
			if !ok {
				return p, false
			}
			p.selector.name = name
		}
		stages := []kql.DataflowStage{}
		for _, stage := range q.Dataflow.Stages {
			if stage.Pipeline == pipeline {
				stages = append(stages, stage)
			}
		}
		if len(stages) != native.Operators {
			return p, false
		}
		for _, stage := range stages {
			if ctx.Err() != nil {
				return p, false
			}
			if stage.Command == "join" {
				join, index, ok := kqlJoinPlanStage(ctx, q, stage)
				if !ok || usedJoins[index] {
					return p, false
				}
				usedJoins[index] = true
				for i, child := range q.Pipelines {
					if child.Parent == pipeline && child.Operator == "join" && child.PipeStage == stage.PipeStage {
						used[i] = true
						for changed := true; changed; {
							changed = false
							for j, descendant := range q.Pipelines {
								if used[descendant.Parent] && !used[j] && descendant.Parent != pipeline {
									used[j] = true
									changed = true
								}
							}
						}
					}
				}
				p.stages = append(p.stages, join)
				continue
			}
			if stage.Command == "union" {
				authored, ok := kqlUnionBranches(ctx, stage.Source)
				if !ok {
					return p, false
				}
				children := []int{}
				for i, child := range q.Pipelines {
					if child.Parent == pipeline && child.Operator == "union" && child.PipeStage == stage.PipeStage {
						children = append(children, i)
					}
				}
				if len(children) != len(authored) || len(stage.Inputs) != len(children)+1 {
					return p, false
				}
				branches := []parsedSource{}
				for i, child := range children {
					head, _, _ := strings.Cut(authored[i], "|")
					if q.Pipelines[child].Source != "" && strings.TrimSpace(head) != q.Pipelines[child].Source {
						return p, false
					}
					branch, ok := build(child)
					if !ok {
						return p, false
					}
					if stage.Inputs[i+1].QueryPath != "" {
						return p, false
					}
					scope := stage.Inputs[i+1].ScopeID
					scopeFound := false
					for _, s := range q.Dataflow.Scopes {
						if s.ID == scope && s.Pipeline == child {
							scopeFound = true
							break
						}
					}
					if !scopeFound {
						return p, false
					}
					branches = append(branches, branch)
				}
				if p.selector.name == "" && len(p.stages) == 0 {
					p = branches[0]
					branches = branches[1:]
				}
				if len(branches) > 0 {
					p.stages = append(p.stages, queryStage{kind: chooseUnionKind(p, branches), branches: branches})
				}
				continue
			}
			if p.selector.name == "" {
				return p, false
			}
			part := parseSource(ctx, "kql", "Source | "+strings.TrimSpace(stage.Source))
			if part.resource {
				failure.complete = false
				failure.resource = true
			}
			if !part.complete || part.unsupported != "" {
				return p, false
			}
			if stage.Command == "where" {
				original, ok := kqlOwnedFilter(q, stage.ID)
				if !ok || len(part.stages) != 1 || !sameFilter(original, part.stages[0].expression) {
					return p, false
				}
				coveredFilters[stage.ID] = true
			}
			if foldJoinKeyDrops(&p, part) {
				continue
			}
			p.stages = append(p.stages, part.stages...)
		}
		return p, p.selector.name != ""
	}
	p, ok := build(0)
	if !ok || len(used) != len(q.Pipelines) || len(usedJoins) != len(q.Joins) {
		return failure
	}
	for _, condition := range q.Conditions {
		if !coveredFilters[condition.StageID] {
			return failure
		}
	}
	names := []string{}
	walkPlanSources(&p, func(scope *selector) {
		if !slices.Contains(names, scope.name) {
			names = append(names, scope.name)
		}
	})
	if !slices.Equal(names, q.DataSources) {
		return failure
	}
	p.stages = normalizeStages(p.stages)
	return p
}

const splSourcePartitionUnsupportedPrefix = "SPL source partition: "

func isSPLSourcePartitionUnsupported(reason string) bool {
	return strings.HasPrefix(reason, splSourcePartitionUnsupportedPrefix)
}

func isSPLBranchCapabilityUnsupported(reason string) bool {
	return isSPLSearchCoverageUnsupported(reason) || isSPLSourcePartitionUnsupported(reason) || strings.HasPrefix(reason, splSnapshotUnsupportedPrefix)
}

func splBranchPlan(ctx context.Context, q *spl.SemanticQuery) parsedSource {
	failure := result(q.ExpressionIncomplete, q.Errors, nil, "The authored SPL union plan could not be reconstructed completely.")
	if len(q.Errors) > 0 || q.Dataflow == nil {
		return failure
	}
	stageByID := map[string]spl.DataflowStage{}
	for _, stage := range q.Dataflow.Stages {
		stageByID[stage.ID] = stage
		if stage.Pipeline != 0 {
			return failure
		}
	}
	opaqueRenames := map[string]queryStage{}
	for i, stage := range q.Dataflow.Stages {
		if stage.Command == "rename" && stage.Effect == "opaque" {
			renamed, _, err := ownedSPLRenameStage(ctx, q, i)
			if err != nil {
				applySPLSearchCoverageFailure(&failure, err)
				return failure
			}
			opaqueRenames[stage.ID] = renamed
		}
	}
	for _, d := range q.Dataflow.Diagnostics {
		stage, ok := stageByID[d.StageID]
		if !ok {
			return failure
		}
		if _, proved := opaqueRenames[d.StageID]; proved && stage.Command == "rename" && d.Code == "unsupported_stage_dataflow" && d.Message == "unsupported field scope for rename" {
			continue
		}
		if d.Code == "unresolved_field_binding" && stage.Command == "where" {
			continue
		}
		if d.Code == "unsupported_stage_dataflow" && (stage.Command == "union" || stage.Command == "join" || stage.Command == "append") && d.Message == "unsupported field scope for "+stage.Command {
			continue
		}
		return failure
	}
	p := parsedSource{complete: true, selector: selector{kind: "spl"}}
	regions, regionErr := splAssignmentSnapshotRegions(ctx, q)
	if regionErr != nil {
		applySPLSearchCoverageFailure(&p, regionErr)
		return p
	}
	skippedSnapshotStages := map[int]bool{}
	coverageFailure := ""
	used := map[int]bool{}
	usedJoins := map[int]bool{}
	for i, stage := range q.Dataflow.Stages {
		if ctx.Err() != nil {
			return failure
		}
		if region, ok := regions[i]; ok {
			p.stages = append(p.stages, region.stage)
			for j := 1; j < region.count; j++ {
				skippedSnapshotStages[i+j] = true
			}
			continue
		}
		if skippedSnapshotStages[i] {
			continue
		}
		if sorting, applies, err := splOwnedSortReverse(ctx, q, i); applies {
			if err != nil {
				applySPLSearchCoverageFailure(&p, err)
				return p
			}
			p.stages = append(p.stages, sorting)
			skippedSnapshotStages[i+1] = true
			continue
		}
		if stage.Command == "join" || stage.Command == "append" {
			join, index, ok := splJoinPlanStage(ctx, q, stage)
			if !ok || usedJoins[index] {
				return failure
			}
			usedJoins[index] = true
			p.stages = append(p.stages, join)
			continue
		}
		if stage.Command == "union" {
			authored, ok := splUnionBranches(stage.Source)
			if !ok || len(stage.Inputs) != len(authored)+1 {
				return failure
			}
			branches := []parsedSource{}
			for j, input := range stage.Inputs[1:] {
				if !strings.HasPrefix(input.QueryPath, "subsearches/") {
					return failure
				}
				index, err := strconv.Atoi(strings.TrimPrefix(input.QueryPath, "subsearches/"))
				if err != nil || index < 0 || index >= len(q.Subsearches) || used[index] {
					return failure
				}
				used[index] = true
				child := q.Subsearches[index]
				if child.Dataflow == nil || child.Dataflow.OutputScopeID != input.ScopeID {
					return failure
				}
				branch := sourceFromSPLContext(ctx, child)
				if branch.resource {
					failure.complete = false
					failure.resource = true
				}
				if !branch.complete || branch.unsupported != "" && !isSPLBranchCapabilityUnsupported(branch.unsupported) {
					return failure
				}
				if isSPLBranchCapabilityUnsupported(branch.unsupported) && coverageFailure == "" {
					coverageFailure = branch.unsupported
				}
				// The authoritative input edge already owns this typed child.
				// Re-parsing the whole child here would duplicate every recursive
				// subtree and turn deeply nested unions into exponential work.
				if len(preflight("spl", authored[j])) != 0 {
					return failure
				}
				branches = append(branches, branch)
			}
			if i == 0 && p.selector.name == "" && len(p.stages) == 0 {
				p = branches[0]
				branches = branches[1:]
			}
			if len(branches) > 0 {
				p.stages = append(p.stages, queryStage{kind: "union", branches: branches})
			}
			continue
		}
		if stage.Command == "rename" {
			if coverageFailure != "" {
				p.unsupported = coverageFailure
				return p
			}
			if renamed, ok := opaqueRenames[stage.ID]; ok {
				p.stages = append(p.stages, renamed)
				continue
			}
			renamed, _, err := ownedSPLRenameStage(ctx, q, i)
			if err != nil {
				applySPLSearchCoverageFailure(&p, err)
				return p
			}
			p.stages = append(p.stages, renamed)
			continue
		}
		text := strings.TrimSpace(stage.Source)
		if stage.Command == "eval" && foldSPLSumDefaults(&p, q, stage) {
			continue
		}
		if stage.Command != "search" {
			text = "| " + text
		}
		var part parsedSource
		if stage.Command == "search" {
			exact := spl.AnalyzeQueryContext(ctx, text)
			if err := newSPLSearchCoverage(ctx).branchSearchStage(stage, q.Conditions, exact); err != nil {
				applySPLSearchCoverageFailure(&failure, err)
				if failure.resource {
					return failure
				}
				if coverageFailure == "" {
					coverageFailure = err.Error()
				}
			}
			part = sourceFromSPLLinear(ctx, exact)
		} else {
			part = parseSource(ctx, "spl", text)
		}
		if part.resource {
			failure.complete = false
			failure.resource = true
		}
		if !part.complete || part.unsupported != "" && !isSPLBranchCapabilityUnsupported(part.unsupported) {
			return failure
		}
		if isSPLBranchCapabilityUnsupported(part.unsupported) && coverageFailure == "" {
			coverageFailure = part.unsupported
		}
		if i == 0 {
			p.selector = part.selector
		} else if part.selector.name != "" || len(part.selector.names) > 0 {
			return failure
		}
		p.stages = append(p.stages, part.stages...)
	}
	// The public SPL inventory also includes copies of explicitly owned join
	// subqueries. Account only exact duplicate models, never an unrelated input.
	for i, child := range q.Subsearches {
		if used[i] {
			continue
		}
		for j, join := range q.Joins {
			if usedJoins[j] && reflect.DeepEqual(child, join.Subquery) {
				used[i] = true
				break
			}
		}
	}
	if len(used) != len(q.Subsearches) || len(usedJoins) != len(q.Joins) || p.selector.name == "" && len(p.selector.names) == 0 && !isSPLSourcePartitionUnsupported(coverageFailure) {
		return failure
	}
	p.stages = normalizeStages(p.stages)
	if coverageFailure != "" {
		p.unsupported = coverageFailure
	}
	return p
}
