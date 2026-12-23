package converter

import (
	"context"
	"fmt"
	eql "github.com/craftedsignal/eql-parser"
	fql "github.com/craftedsignal/fql-parser"
	kql "github.com/craftedsignal/kql-parser"
	leql "github.com/craftedsignal/leql-parser"
	sigma "github.com/craftedsignal/sigma-parser"
	spl "github.com/craftedsignal/spl-parser"
	"regexp"
	"slices"
	"strings"
)

func addFilter(p *parsedSource, f *filter) {
	if f != nil {
		p.stages = append(p.stages, queryStage{kind: "filter", expression: f})
	}
}
func sourceFromEQL(q *eql.SemanticQuery) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromEQL(q.Expression), "")
	p.selector = selector{kind: "eql"}
	if q.Sequence != nil {
		p.unsupported = "Temporal EQL sequences/correlations have no equivalent event-filter pipeline in this target."
	}
	body := filterAtStage(p.expression, 0)
	if !q.EventCategoryAny && len(q.EventCategories) == 1 {
		p.selector.category = q.EventCategories[0]
		cat := predicate("event.category", "eq", operand{kind: "string", text: q.EventCategories[0]}, false, false, 0)
		if body == nil {
			body = cat
		} else {
			body = group("and", cat, body)
		}
	}
	addFilter(&p, body)
	for i, pipe := range q.Pipes {
		switch pipe.Name {
		case "filter":
			addFilter(&p, filterAtStage(p.expression, i+1))
		case "head":
			if len(pipe.Args) != 1 {
				p.unsupported = "This EQL head pipe has nonliteral parameters."
				continue
			}
			if n, ok := stageCount(pipe.Args[0]); ok {
				p.stages = append(p.stages, queryStage{kind: "limit", count: n})
			} else {
				p.unsupported = "The head count is not a literal integer."
			}
		case "sort":
			fields := []sortField{}
			for _, arg := range pipe.Args {
				desc := strings.HasPrefix(arg, "-")
				fields = append(fields, sortField{field: strings.TrimPrefix(arg, "-"), descending: desc, nullOrder: "last"})
			}
			p.stages = append(p.stages, queryStage{kind: "sort", sorting: fields})
		default:
			p.unsupported = fmt.Sprintf("EQL pipe %q requires source-native execution semantics.", pipe.Name)
		}
	}
	return p
}

func sourceFromFQL(q *fql.SemanticQuery) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromFQL(q.Expression), "")
	p.selector = selector{kind: "fql"}
	addFilter(&p, p.expression)
	if len(q.Pipes) != 0 || len(q.Searches) != 0 {
		p.unsupported = "Classic FQL free-text searches/pipes do not define a portable endpoint-independent query pipeline."
	}
	return p
}

func sourceFromKQLLinear(ctx context.Context, q *kql.SemanticQuery, query string) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromKQL(q.Expression), "")
	p.selector = selector{kind: "kql"}
	sourceName, literalSource := kqlLinearSourceName(ctx, q, query)
	if literalSource {
		p.selector.name = sourceName
	}
	names, plainUnion := plainKQLUnionSources(ctx, q, query)
	if plainUnion {
		p.selector.name, p.selector.names = "", names
	}
	if len(q.LetStatements) != 0 || len(q.LetDeclarations) != 0 || len(q.Joins) != 0 || (!plainUnion && (!literalSource || len(q.DataSources) != 1 || q.Dataflow == nil || !q.Dataflow.Complete)) {
		p.unsupported = "This KQL source, binding, aggregation or join requires a target-specific execution model."
	}
	if q.Dataflow == nil {
		return p
	}
	allAccesses := []fieldAccess{}
	for i, stage := range q.Dataflow.Stages {
		firstStage := len(p.stages)
		accesses, err := kqlStageFieldAccesses(ctx, stage)
		if err != nil {
			if ctx.Err() != nil {
				p.complete = false
				p.resource = true
				return p
			}
			p.unsupported = err.Error()
		}
		allAccesses = append(allAccesses, accesses...)
		stage.Source = strings.TrimSpace(stage.Source)
		if stage.Pipeline != 0 {
			p.unsupported = "Nested KQL pipelines cannot be flattened without changing their scope."
			continue
		}
		switch stage.Command {
		case "union":
			if !plainUnion || i != 0 {
				p.unsupported = "Only a plain initial KQL union of distinct tables can be mapped to target datasets."
			}
		case "where":
			owned, ok := kqlOwnedFilter(q, stage.ID)
			if !ok || owned == nil {
				p.unsupported = "This KQL WHERE lacks a completely owned typed predicate; its source stage cannot be omitted."
				return p
			}
			addFilter(&p, owned)
		case "take", "limit":
			n, ok := countAfterCommand(stage.Source, stage.Command)
			if !ok {
				p.unsupported = "This KQL limit uses a computed/nonliteral count."
			} else {
				p.stages = append(p.stages, queryStage{kind: "limit", count: n})
			}
		case "sort", "order":
			fields, ok := parseSort(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(stage.Source, stage.Command)), "by")), true)
			if !ok {
				p.unsupported = "This KQL sort has an unsupported field/expression or null-ordering option."
			} else {
				p.stages = append(p.stages, queryStage{kind: "sort", sorting: fields})
			}
		case "extend", "project", "project-rename", "summarize":
			stages, err := kqlValueStages(q, stage)
			if err != nil {
				p.unsupported = err.Error()
			} else {
				p.stages = append(p.stages, stages...)
			}
		case "project-away":
			fields, ok := simpleFields(strings.TrimSpace(strings.TrimPrefix(stage.Source, "project-away")), ",")
			if !ok {
				p.unsupported = "A projection drop requires explicit field names."
			} else {
				p.stages = append(p.stages, queryStage{kind: "drop", fields: fields})
			}
		default:
			p.unsupported = fmt.Sprintf("KQL stage %q has no implemented faithful counterpart in this target.", stage.Command)
		}
		for j := firstStage; j < len(p.stages); j++ {
			p.stages[j].fieldAccesses = accesses
		}
	}
	if p.unsupported != "" {
		if reason := structuredFieldMappingReason(allAccesses); reason != "" {
			p.unsupported = reason
		}
	}
	return p
}

var plainKQLUnion = regexp.MustCompile(`(?i)^union\s+([A-Za-z_][A-Za-z0-9_]*(?:\s*,\s*[A-Za-z_][A-Za-z0-9_]*)*)$`)
var plainTableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func distinctSourceNames(names []string) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		// Refuse case-only distinctions too: mapping these to distinct target
		// datasets would require a dialect-specific name-resolution policy.
		key := strings.ToLower(name)
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return len(names) != 0
}

// The pinned public model records union inputs faithfully, but deliberately
// marks the combined field environment opaque. Recover only the exact plain
// table envelope below, using its authored stage, pipelines and scope edges.
// This does not relax expression completeness or unrelated dataflow failures.
func plainKQLUnionSources(ctx context.Context, q *kql.SemanticQuery, query string) ([]string, bool) {
	flow := q.Dataflow
	if flow == nil || len(flow.Stages) == 0 || len(q.Pipelines) < 2 || len(q.DataSourcePatterns) != 0 || len(q.ComputedFields) != 0 || len(q.ComputedExpressions) != 0 || len(flow.Bindings) != 0 {
		return nil, false
	}
	first := flow.Stages[0]
	match := plainKQLUnion.FindStringSubmatch(strings.TrimSpace(first.Source))
	if first.Command != "union" || first.Pipeline != 0 || first.PipeStage != 0 || match == nil {
		return nil, false
	}
	root := q.Pipelines[0]
	if root.Parent != -1 || root.Operator != "" || root.Operators != len(flow.Stages) {
		return nil, false
	}
	// Raw prefix checking excludes parenthesized/computed sources, comments,
	// union options and any operation before this union.
	prefix, remaining, _ := strings.Cut(query, "|")
	if root.Source != "" {
		if _, ok := kqlPhysicalSourceName(ctx, root.Source); !ok || strings.TrimSpace(prefix) != root.Source {
			return nil, false
		}
		prefix, _, _ = strings.Cut(remaining, "|")
	}
	if strings.TrimSpace(prefix) != strings.TrimSpace(first.Source) {
		return nil, false
	}
	branches := strings.Split(match[1], ",")
	names := make([]string, 0, len(branches)+1)
	if root.Source != "" {
		names = append(names, root.Source)
	}
	if len(q.Pipelines) != len(branches)+1 || len(first.Inputs) != len(branches)+1 {
		return nil, false
	}
	for i, branch := range branches {
		name := strings.TrimSpace(branch)
		if _, ok := kqlPhysicalSourceName(ctx, name); !ok {
			return nil, false
		}
		pipeline := q.Pipelines[i+1]
		if pipeline.Parent != 0 || pipeline.Operator != "union" || pipeline.PipeStage != 0 || pipeline.Operators != 0 || pipeline.Source != name {
			return nil, false
		}
		names = append(names, name)
	}
	if len(names) < 2 || !distinctSourceNames(names) || !slices.Equal(names, q.DataSources) || len(flow.Scopes) != len(flow.Stages)+len(branches)+1 {
		return nil, false
	}
	scopes := make(map[string]kql.FieldScope, len(flow.Scopes))
	for _, scope := range flow.Scopes {
		if scope.ID == "" || scope.Target != nil || scope.InvocationID != "" || scope.SourceKind != "" || len(scope.BindingIDs) != 0 || len(scope.RemovedFields) != 0 {
			return nil, false
		}
		if _, exists := scopes[scope.ID]; exists {
			return nil, false
		}
		scopes[scope.ID] = scope
	}
	for i, input := range first.Inputs {
		scope, ok := scopes[input.ScopeID]
		source := root.Source
		if i > 0 {
			source = strings.TrimSpace(branches[i-1])
		}
		if !ok || input.QueryPath != "" || scope.Mode != "input" || scope.ParentID != "" || scope.Pipeline != i || scope.Source != source {
			return nil, false
		}
	}
	stages := make(map[string]kql.DataflowStage, len(flow.Stages))
	previous := first.Inputs[0].ScopeID
	for i, stage := range flow.Stages {
		if stage.ID == "" || stage.Pipeline != 0 || stage.PipeStage != i || stage.InvocationID != "" || len(stage.BindingIDs) != 0 || len(stage.Inputs) == 0 || stage.Inputs[0].QueryPath != "" || stage.Inputs[0].ScopeID != previous {
			return nil, false
		}
		if _, exists := stages[stage.ID]; exists {
			return nil, false
		}
		mode, effect := "inherit", "retain"
		switch stage.Command {
		case "union":
			if i != 0 {
				return nil, false
			}
			mode, effect = "opaque", "opaque"
		case "where":
			effect = "filter"
		case "take", "limit", "sort", "order":
		case "project":
			// With opaque union lineage, even this plain projection is marked
			// opaque. Computed/renamed fields are never recovered this way.
			if _, ok := simpleFields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(stage.Source), "project")), ","); !ok {
				return nil, false
			}
			mode, effect = "opaque", "opaque"
		default:
			return nil, false
		}
		scope, ok := scopes[stage.OutputScopeID]
		if !ok || (i > 0 && len(stage.Inputs) != 1) || stage.Effect != effect || scope.Mode != mode || scope.ParentID != previous || scope.Pipeline != 0 || scope.Source != "" {
			return nil, false
		}
		stages[stage.ID] = stage
		previous = stage.OutputScopeID
	}
	if flow.OutputScopeID != previous {
		return nil, false
	}
	unionDiagnostic := false
	for _, diagnostic := range flow.Diagnostics {
		stage, ok := stages[diagnostic.StageID]
		if !ok {
			return nil, false
		}
		switch diagnostic.Code {
		case "unsupported_stage_dataflow":
			if stage.Command != "union" && stage.Command != "project" || diagnostic.Message != "unrepresented "+stage.Command+" output" {
				return nil, false
			}
			unionDiagnostic = unionDiagnostic || stage.Command == "union"
		case "unresolved_field_binding":
			if stage.Command != "where" {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return names, unionDiagnostic
}

func sourceFromSPLLinear(ctx context.Context, q *spl.SemanticQuery) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromSPL(q.Expression), "")
	p.selector = selector{kind: "spl"}
	if q.Dataflow == nil || !q.Dataflow.Complete || len(q.Joins) != 0 || len(q.Subsearches) != 0 {
		p.unsupported = "This SPL source, aggregation or subsearch requires target-specific execution semantics."
	}
	if q.Dataflow == nil {
		return p
	}
	regions, regionErr := splAssignmentSnapshotRegions(ctx, q)
	if regionErr != nil {
		applySPLSearchCoverageFailure(&p, regionErr)
		return p
	}
	skippedSortStages := map[int]bool{}
	for i, stage := range q.Dataflow.Stages {
		if region, ok := regions[i]; ok {
			p.stages = append(p.stages, region.stage)
			for j := 1; j < region.count; j++ {
				skippedSortStages[i+j] = true
			}
			continue
		}
		if skippedSortStages[i] {
			continue
		}
		stage.Source = strings.TrimSpace(stage.Source)
		if stage.Pipeline != 0 {
			p.unsupported = "Nested SPL pipelines cannot be flattened."
			continue
		}
		switch stage.Command {
		case "search":
			coverageError := newSPLSearchCoverage(ctx).searchStage(stage, q.Expression)
			if coverageError != nil {
				applySPLSearchCoverageFailure(&p, coverageError)
				if p.resource {
					return p
				}
			}
			owned := filterAtStage(p.expression, stage.PipeStage)
			var ok bool
			var names []string
			f, names, ok := extractIndexes(owned)
			if !ok && i == 0 && coverageError == nil {
				scope, err := partitionSPLInitialSearch(ctx, stage, owned)
				if err != nil {
					applySPLSearchCoverageFailure(&p, fmt.Errorf("%s%w", splSourcePartitionUnsupportedPrefix, err))
					return p
				}
				if scope.applies {
					// Charge the new rowset/stage edges before allocating the
					// branch inventory; predicate copies share this context budget.
					work := newSPLSearchCoverage(ctx)
					for _, part := range scope.partitions {
						if err := work.spend(); err != nil {
							applySPLSearchCoverageFailure(&p, err)
							return p
						}
						if part.predicate != nil {
							if err := work.spend(); err != nil {
								applySPLSearchCoverageFailure(&p, err)
								return p
							}
						}
					}
					if err := work.spend(); err != nil {
						applySPLSearchCoverageFailure(&p, err)
						return p
					}
					if len(scope.partitions) == 0 {
						p.selector.name = scope.emptySource
						p.stages = append(p.stages, queryStage{kind: "limit", count: "0"})
					} else {
						p.selector.name = scope.partitions[0].name
						addFilter(&p, scope.partitions[0].predicate)
						if len(scope.partitions) > 1 {
							branches := make([]parsedSource, 0, len(scope.partitions)-1)
							for _, part := range scope.partitions[1:] {
								branch := parsedSource{complete: true, selector: selector{kind: "spl", name: part.name}}
								addFilter(&branch, part.predicate)
								branches = append(branches, branch)
							}
							p.stages = append(p.stages, queryStage{kind: "union", branches: branches})
						}
					}
					continue
				}
			}
			if len(names) != 0 {
				// An index SEARCH after a previous operation is an ordered
				// predicate, not a replacement data-source envelope.
				if i != 0 {
					ok = false
				}
				if len(names) == 1 {
					p.selector.name = names[0]
				} else {
					p.selector.names = names
				}
			}
			if !ok && p.unsupported == "" {
				p.unsupported = "The SEARCH index constraint cannot be separated from its Boolean group safely."
			}
			addFilter(&p, f)
		case "where":
			owned, applies, err := splOwnedWhereFilter(ctx, q, stage)
			if err != nil {
				previous := p.unsupported
				applySPLSearchCoverageFailure(&p, err)
				if previous != "" {
					p.unsupported = previous
				}
				return p
			}
			if applies {
				addFilter(&p, owned)
			} else {
				addFilter(&p, filterAtStage(p.expression, stage.PipeStage))
			}
		case "head":
			n, ok := countAfterCommand(stage.Source, "head")
			if !ok {
				p.unsupported = "This SPL head has predicate/options rather than a literal count."
			} else {
				p.stages = append(p.stages, queryStage{kind: "limit", count: n})
			}
		case "sort":
			args := strings.TrimSpace(strings.TrimPrefix(stage.Source, "sort"))
			words := strings.Fields(args)
			limit := "10000"
			if len(words) > 0 {
				countText := strings.TrimPrefix(words[0], "limit=")
				if n, ok := stageCount(countText); ok {
					limit = n
					args = strings.TrimSpace(strings.TrimPrefix(args, words[0]))
				}
			}
			fields, ok := parseSort(args, false)
			if !ok {
				p.unsupported = "This SPL sort has unsupported options or computed keys."
			} else {
				p.stages = append(p.stages, queryStage{kind: "sort", sorting: fields})
				if limit != "0" {
					p.stages = append(p.stages, queryStage{kind: "limit", count: limit})
				}
			}
		case "reverse":
			if stage.Source != "reverse" || len(p.stages) == 0 || p.stages[len(p.stages)-1].kind != "sort" {
				p.unsupported = "Reversing results requires an immediately preceding unbounded, represented sort; a limit or other stage cannot be moved across the reversal."
			} else {
				last := &p.stages[len(p.stages)-1]
				last.sorting = slices.Clone(last.sorting)
				for j := range last.sorting {
					last.sorting[j].descending = !last.sorting[j].descending
					if last.sorting[j].nullOrder == "first" {
						last.sorting[j].nullOrder = "last"
					} else {
						last.sorting[j].nullOrder = "first"
					}
				}
			}
		case "table":
			fields, ok := simpleFieldsFor(strings.TrimSpace(strings.TrimPrefix(stage.Source, "table")), " ", "spl")
			if !ok {
				p.unsupported = "This SPL table projection uses patterns/expressions rather than explicit fields."
			} else {
				p.stages = append(p.stages, queryStage{kind: "project", fields: fields})
			}
		case "fields":
			args := strings.TrimSpace(strings.TrimPrefix(stage.Source, "fields"))
			if !strings.HasPrefix(args, "- ") {
				p.unsupported = "An inclusive fields stage needs an explicit internal-field schema policy."
				continue
			}
			fields, ok := simpleFieldsFor(strings.ReplaceAll(strings.TrimSpace(args[1:]), ",", " "), " ", "spl")
			if !ok {
				p.unsupported = "A projection drop requires explicit field names."
			} else {
				p.stages = append(p.stages, queryStage{kind: "drop", fields: fields})
			}
		case "eval", "rename", "stats":
			if stage.Command == "rename" {
				if p.unsupported != "" {
					return p
				}
				renamed, _, err := ownedSPLRenameStage(ctx, q, i)
				if err != nil {
					applySPLSearchCoverageFailure(&p, err)
					return p
				}
				p.stages = append(p.stages, renamed)
				continue
			}
			if stage.Command == "eval" {
				if sorting, ok := splSortNullEnvelope(p, q, i); ok {
					p.stages = append(p.stages, sorting)
					skippedSortStages[i+1], skippedSortStages[i+2] = true, true
					continue
				}
			}
			if stage.Command == "eval" && foldSPLSumDefaults(&p, q, stage) {
				continue
			}
			stages, err := splValueStages(q, stage)
			if err != nil {
				p.unsupported = err.Error()
			} else {
				p.stages = append(p.stages, stages...)
			}
		default:
			p.unsupported = fmt.Sprintf("SPL stage %q has no implemented faithful counterpart in this target.", stage.Command)
		}
	}
	return p
}

var literalIndexName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)

func extractIndexes(f *filter) (*filter, []string, bool) {
	if f == nil {
		return nil, nil, true
	}
	if f.op == "eq" && f.field == "index" && !f.ci && f.kind == "string" {
		return nil, []string{f.value}, literalIndexName.MatchString(f.value)
	}
	if f.op == "or" && containsIndex(f) {
		names := []string{}
		for _, child := range f.children {
			rest, indexes, ok := extractIndexes(child)
			if !ok || rest != nil || len(indexes) == 0 {
				return nil, nil, false
			}
			names = append(names, indexes...)
		}
		return nil, distinctSPLSourceNames(names), true
	}
	if f.op != "and" {
		if containsIndex(f) {
			return nil, nil, false
		}
		return f, nil, true
	}
	children := []*filter{}
	var names []string
	for _, child := range f.children {
		rest, indexes, ok := extractIndexes(child)
		// Two independent source scopes under AND denote an intersection,
		// never an additional union input.
		if !ok || len(indexes) != 0 && len(names) != 0 {
			return nil, nil, false
		}
		if len(indexes) != 0 {
			names = indexes
		}
		if rest != nil {
			children = append(children, rest)
		}
	}
	if len(children) == 0 {
		return nil, names, true
	}
	if len(children) == 1 {
		return children[0], names, true
	}
	return group("and", children...), names, true
}
func containsIndex(f *filter) bool {
	if f == nil {
		return false
	}
	if f.field == "index" {
		return true
	}
	for _, c := range f.children {
		if containsIndex(c) {
			return true
		}
	}
	return false
}

func sourceFromLEQL(q *leql.SemanticQuery) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromLEQL(q.Expression), "")
	p.selector = selector{kind: "leql"}
	addFilter(&p, p.expression)
	if leqlNestedKey(p.expression) {
		p.unsupported = "LEQL dotted input keys can address nested values. An explicit field mapping must preserve this access before emitting a flat target column."
	}
	if q.Loose || q.From != nil || q.Having != nil || q.Timeslice != nil || len(q.GroupByFields) != 0 || len(q.Sort) != 0 || len(q.ComputedFields) != 0 || len(q.Joins) != 0 {
		p.unsupported = "This LEQL FROM/calculation clause needs target-specific execution semantics."
	}
	for _, command := range q.Commands {
		switch strings.ToLower(strings.TrimSpace(command)) {
		case "select", "where", "limit":
		default:
			p.unsupported = "This LEQL calculation/result command needs a target-specific execution model."
		}
	}
	if len(q.Projections) > 0 {
		selection, err := leqlProjectionStages(q.Projections)
		if err != nil {
			p.unsupported = err.Error()
		} else {
			p.stages = append(p.stages, selection...)
		}
	}
	if len(q.LimitValues) != 0 {
		if len(q.LimitValues) == 1 {
			if n, ok := stageCount(q.LimitValues[0]); ok {
				p.stages = append(p.stages, queryStage{kind: "limit", count: n})
			} else {
				p.unsupported = "The LEQL limit is not a literal integer."
			}
		} else {
			p.unsupported = "Multidimensional LEQL limits have no equivalent row limit."
		}
	}
	return p
}

func sourceFromSigma(q *sigma.SemanticQuery) parsedSource {
	p := result(q.ExpressionIncomplete, q.Errors, fromSigma(q.Expression), "")
	p.selector = selector{kind: "sigma"}
	if q.LogSource != nil {
		p.selector.name = strings.TrimSpace(q.LogSource.Product + " " + q.LogSource.Category + " " + q.LogSource.Service)
	}
	addFilter(&p, p.expression)
	if q.Timeframe != "" || len(q.Aggregations) != 0 || len(q.Commands) != 0 || len(q.Scope) != 0 {
		p.unsupported = "Sigma temporal/aggregation/applicability metadata has no equivalent plain event-filter pipeline."
	}
	return p
}

var literalCount = regexp.MustCompile(`^[0-9]+$`)

func countAfterCommand(source, command string) (string, bool) {
	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(source), command))
	if !literalCount.MatchString(args) {
		return "", false
	}
	return stageCount(args)
}
func simpleFields(source, separator string) ([]string, bool) {
	return simpleFieldsFor(source, separator, "kql")
}
func simpleFieldsFor(source, separator, language string) ([]string, bool) {
	parts := strings.Split(source, separator)
	if separator == " " {
		parts = strings.Fields(source)
	}
	fields := []string{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		field, ok := simpleFieldToken(part, language)
		if !ok {
			return nil, false
		}
		fields = append(fields, field)
	}
	return fields, len(fields) != 0
}
func parseSort(source string, kusto bool) ([]sortField, bool) {
	if !kusto {
		return parseSPLSort(source)
	}
	parts := strings.Split(source, ",")
	result := []sortField{}
	for _, part := range parts {
		words := strings.Fields(strings.TrimSpace(part))
		if len(words) == 0 {
			return nil, false
		}
		field, ok := simpleFieldToken(words[0], "kql")
		if !ok {
			return nil, false
		}
		desc := true // Kusto's documented default direction.
		pos := 1
		if pos < len(words) && (words[pos] == "asc" || words[pos] == "desc") {
			desc = words[1] == "desc"
			pos++
		}
		nulls := "last"
		if !desc {
			nulls = "first"
		}
		if pos+2 == len(words) && words[pos] == "nulls" && (words[pos+1] == "first" || words[pos+1] == "last") {
			nulls = words[pos+1]
			pos += 2
		}
		if pos != len(words) {
			return nil, false
		}
		result = append(result, sortField{field: field, descending: desc, nullOrder: nulls})
	}
	return result, len(result) != 0
}

func parseSPLSort(source string) ([]sortField, bool) {
	// Splunk documents terminal d/desc as a reversal of the whole ordering.
	// A comma before it introduces a field instead: `score, d` sorts by d.
	source = strings.TrimSpace(source)
	words := strings.Fields(source)
	reverse := false
	if len(words) > 1 && (words[len(words)-1] == "desc" || words[len(words)-1] == "d") {
		prefix := strings.TrimSpace(source[:strings.LastIndex(source, words[len(words)-1])])
		if !strings.HasSuffix(prefix, ",") {
			reverse = true
			source = prefix
		}
	}
	result := []sortField{}
	for _, part := range strings.Split(source, ",") {
		args := strings.Fields(part)
		if len(args) == 0 {
			return nil, false
		}
		desc := false
		field := args[0]
		if len(args) == 2 && (field == "+" || field == "-") {
			desc = field == "-"
			field = args[1]
		} else {
			if len(args) != 1 {
				return nil, false
			}
			if strings.HasPrefix(field, "+") || strings.HasPrefix(field, "-") {
				desc = strings.HasPrefix(field, "-")
				field = field[1:]
			}
		}
		field, ok := simpleFieldToken(field, "spl")
		if !ok {
			return nil, false
		}
		result = append(result, sortField{field: field, descending: desc != reverse, nullOrder: "last"})
	}
	return result, len(result) != 0
}

func validateQuery(p parsedSource, target string) error {
	if err := validateKnownFilterTypes(p, target); err != nil {
		return err
	}
	if err := validateUnionTypes(p, target); err != nil {
		return err
	}
	if len(p.selector.names) != 0 && target != "kql" && target != "spl" {
		return fmt.Errorf("This target cannot represent the explicit union of source datasets; a source union cannot be reduced to only its filter.")
	}
	if target == "leql" {
		return validateLEQLProjection(p)
	}
	if len(p.stages) == 0 {
		if (len(p.selector.names) > 1 || p.selector.name != "") && (target == "kql" || target == "spl") {
			return nil
		}
		return fmt.Errorf("This query has no represented filter or pipeline stage.")
	}
	if (target == "sigma" || target == "fql" || target == "leql") && p.stages[0].kind != "filter" {
		return fmt.Errorf("This target requires an initial filter; the earlier pipeline stage cannot be reordered safely.")
	}
	explicitSort := false
	selectionBound := rowSelectionBound{}
	for i, stage := range p.stages {
		if stage.renamePolicy != "" || len(stage.renameUnbound) != 0 || stage.renameWholeSource {
			return fmt.Errorf("SPL RENAME has unresolved original-pair absence or overwrite obligations.")
		}
		if reason := structuredFieldMappingReason(stage.fieldAccesses); reason != "" {
			return fmt.Errorf("%s", reason)
		}
		switch stage.kind {
		case "filter":
			if err := validateFilter(lowerFilterTruth(stage.expression, target), target); err != nil {
				return err
			}
			if target == "eql" && i != 0 {
				return fmt.Errorf("Modern Elasticsearch EQL has no filter pipe; a later filter cannot be moved across earlier operations.")
			}
			if (target == "leql" || target == "sigma" || target == "fql") && i != 0 {
				return fmt.Errorf("This target cannot apply a later filter after an earlier pipeline operation without changing order.")
			}
		case "limit":
			if !explicitSort && selectionBound.needsOrder(stage.count) {
				return fmt.Errorf("Cross-language row limits need explicit prior ordering and a mapped timestamp/tiebreaker; implicit source/target row ordering can select different rows.")
			}
			if target == "sigma" || target == "fql" {
				return fmt.Errorf("This target has no equivalent ordered row limit.")
			}
		case "sort":
			explicitSort = true
			if target == "eql" {
				return fmt.Errorf("Modern Elasticsearch EQL has implicit timestamp ordering and no sort pipe; this authored ordering cannot be represented.")
			}
			if target == "sigma" || target == "fql" || target == "leql" {
				return fmt.Errorf("This target cannot preserve this ordered sort stage.")
			}
			stage = normalizedSortStage(p.stages[:i], stage)
			if fields, known := closedPlanFields(parsedSource{stages: p.stages[:i]}); known {
				for _, key := range stage.sorting {
					if !slices.Contains(fields, key.field) {
						return fmt.Errorf("Sort key %q is absent from the preceding projected/aggregated schema; a missing-column sort needs an explicit target policy.", key.field)
					}
				}
			}
			if target == "spl" && sortNullMode(stage) == "mixed" {
				if _, known := closedPlanFields(parsedSource{stages: p.stages[:i]}); !known {
					return fmt.Errorf("Mixed first/last null ordering needs a known input field schema before allocating temporary sort ranks. Project the intended output fields or supply a structured schema mapping; unknown event fields must not be overwritten.")
				}
			}
		case "project", "drop":
			if target != "kql" && target != "spl" {
				return fmt.Errorf("This target cannot preserve a tabular field projection.")
			}
		case "assign", "rename", "aggregate":
			if target != "kql" && target != "spl" {
				return fmt.Errorf("This target has no corresponding computed/aggregate tabular pipeline.")
			}
			for _, assignment := range stage.assignments {
				if err := validateScalar(assignment.value, target); err != nil {
					return err
				}
			}
			if stage.kind == "aggregate" {
				explicitSort = false
				for _, a := range stage.aggregates {
					if target == "spl" && a.function == "avg" && a.empty == "nan" {
						return fmt.Errorf("KQL average can produce numeric NaN for an empty/all-null input; this target has no verified numeric NaN result policy. A grouped input proven non-null avoids that case.")
					}
				}
			}
		case "union":
			if target != "kql" && target != "spl" {
				return fmt.Errorf("This target cannot represent independent tabular union branches.")
			}
			if target == "spl" && !streamingPlan(parsedSource{selector: p.selector, stages: p.stages[:i]}) {
				return fmt.Errorf("A nonstreaming SPL union imposes subsearch result caps; this input needs an explicit bounded-result policy.")
			}
			for _, branch := range stage.branches {
				if err := validateQuery(branch, target); err != nil {
					return err
				}
				if target == "spl" && !streamingPlan(branch) {
					return fmt.Errorf("A nonstreaming SPL union branch imposes subsearch result caps; a streaming or explicitly bounded branch is required.")
				}
			}
			explicitSort = false
		case "append", "join":
			if target != "kql" && target != "spl" {
				return fmt.Errorf("This target cannot represent independent tabular append/join inputs.")
			}
			for _, branch := range stage.branches {
				if err := validateQuery(branch, target); err != nil {
					return err
				}
				bound, ok := planRowBound(branch)
				if !ok || bound > 50000 {
					return fmt.Errorf("This subsearch needs a proven result bound within the native 50,000-row join/append budget.")
				}
			}
			if stage.kind == "join" {
				if err := validateJoinShape(parsedSource{selector: p.selector, stages: p.stages[:i]}, stage); err != nil {
					return err
				}
			}
			explicitSort = false
		default:
			return fmt.Errorf("Unknown pipeline stage.")
		}
		selectionBound.observe(stage)
	}
	return nil
}

// Adjacent filters can be conjoined without moving them across a result
// operation. A constant true WHERE is the neutral body required by EQL syntax.
func normalizeStages(stages []queryStage) []queryStage {
	result := []queryStage{}
	for _, stage := range stages {
		if stage.kind == "filter" && stage.expression != nil && stage.expression.op == "constant" && stage.expression.value == "true" {
			continue
		}
		if stage.kind == "filter" && len(result) > 0 && result[len(result)-1].kind == "filter" {
			last := &result[len(result)-1]
			last.expression = group("and", last.expression, stage.expression)
			last.fieldAccesses = append(slices.Clone(last.fieldAccesses), stage.fieldAccesses...)
		} else {
			result = append(result, stage)
		}
	}
	result = normalizeAggregateDefaults(result)
	for i := range result {
		if result[i].kind == "sort" {
			result[i] = normalizedSortStage(result[:i], result[i])
		}
	}
	return result
}

func sameQuery(a, b parsedSource, target string) bool {
	a.stages = normalizeStages(a.stages)
	b.stages = normalizeStages(b.stages)
	if target == "spl" || target == "kql" {
		names := b.selector.names
		if len(names) == 0 {
			names = []string{b.selector.name}
		}
		if !slices.Equal(mappedSourceNames(a.selector, target), names) {
			return false
		}
	}
	if len(a.stages) != len(b.stages) {
		return false
	}
	for i, x := range a.stages {
		y := b.stages[i]
		if x.kind != y.kind || x.assignmentPolicy != y.assignmentPolicy || !sameRenamePolicy(x, y, target) || x.count != y.count || len(x.fields) != len(y.fields) || len(x.sorting) != len(y.sorting) || len(x.assignments) != len(y.assignments) || !slices.Equal(x.aggregates, y.aggregates) || len(x.branches) != len(y.branches) || x.joinKind != y.joinKind || x.keepRightKeys != y.keepRightKeys || x.groupNullPolicy != y.groupNullPolicy {
			return false
		}
		if x.kind == "filter" && !sameFilter(x.expression, y.expression) {
			return false
		}
		for j := range x.fields {
			if x.fields[j] != y.fields[j] {
				return false
			}
		}
		for j := range x.sorting {
			if x.sorting[j] != y.sorting[j] {
				return false
			}
		}
		for j := range x.assignments {
			if x.assignments[j].field != y.assignments[j].field || !sameScalar(x.assignments[j].value, y.assignments[j].value) {
				return false
			}
		}
		for j := range x.branches {
			if !sameQuery(x.branches[j], y.branches[j], target) {
				return false
			}
		}
	}
	return true
}
