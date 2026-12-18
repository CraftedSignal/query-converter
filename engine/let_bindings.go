package converter

import (
	"context"
	"slices"
	"strconv"
	"strings"

	kql "github.com/craftedsignal/kql-parser"
)

// Binding bodies are occurrence-owned computations. Lowering a reference visits
// its native invocation body each time; it never substitutes a source name or
// turns a declaration into a cached/materialized result.
type kqlLetLowering struct {
	ctx            context.Context
	query          string
	physicalSource string
	graph          *kql.SemanticQueryBindingGraph
	flat           kql.SemanticQuery
	declarations   map[string]kql.BindingDeclaration
	environments   map[string]kql.BindingEnvironment
	invocations    map[string]int
	visited        map[string]bool
	letNames       map[string]bool
	bodyBindings   map[string]map[string]string
	conditions     []*kql.SemanticExpression
}

func kqlLetPlan(ctx context.Context, q *kql.SemanticQuery, query string) parsedSource {
	failure := result(q.ExpressionIncomplete, q.Errors, nil, "This KQL binding's occurrence, lexical environment or evaluation policy could not be represented faithfully.")
	b := kqlLetLowering{ctx: ctx, query: query, graph: q.BindingGraph, declarations: map[string]kql.BindingDeclaration{}, environments: map[string]kql.BindingEnvironment{}, invocations: map[string]int{}, visited: map[string]bool{}, letNames: map[string]bool{}, bodyBindings: map[string]map[string]string{}}
	b.flat.Dataflow = &kql.QueryDataflow{Complete: true}
	for _, declaration := range q.LetStatements {
		b.letNames[declaration.Name] = true
	}
	if !b.readGraph() {
		return failure
	}
	environment := ""
	if b.graph != nil {
		environment = b.graph.RootEnvironmentID
	}
	_, ok := b.lower(q, "", environment, 0)
	if !ok || len(b.visited) != len(b.invocations) || len(b.flat.DataSources) != 1 {
		if ctx.Err() != nil {
			failure.complete, failure.resource = false, true
		}
		return failure
	}
	if len(b.conditions) == 1 {
		b.flat.Expression = b.conditions[0]
	} else if len(b.conditions) > 1 {
		b.flat.Expression = &kql.SemanticExpression{Operator: kql.BooleanOperator("and"), Children: b.conditions}
	}
	b.flat.Pipelines = []kql.Pipeline{{Parent: -1, Source: b.physicalSource, Operators: len(b.flat.Dataflow.Stages)}}
	return sourceFromKQLLinear(ctx, &b.flat, b.physicalSource)
}

func (b *kqlLetLowering) readGraph() bool {
	if b.graph == nil {
		return true
	}
	if !b.graph.Complete || len(b.graph.Diagnostics) != 0 {
		return false
	}
	for _, d := range b.graph.Declarations {
		if b.ctx.Err() != nil || d.ID == "" || d.Kind != "let" || len(d.Formals) != 0 || !b.spanEquals(d.ExpressionSpan, d.Expression) || d.BodySpan != d.ExpressionSpan || !b.spanNames(d.NameSpan, d.Name) {
			return false
		}
		if _, duplicate := b.declarations[d.ID]; duplicate {
			return false
		}
		b.declarations[d.ID] = d
		b.letNames[d.Name] = true
	}
	for _, e := range b.graph.Environments {
		if b.ctx.Err() != nil || e.ID == "" || e.InvocationID != "" || e.FormalOrdinal != nil {
			return false
		}
		if _, duplicate := b.environments[e.ID]; duplicate {
			return false
		}
		b.environments[e.ID] = e
	}
	if _, ok := b.environments[b.graph.RootEnvironmentID]; !ok {
		return false
	}
	for _, e := range b.environments {
		if b.ctx.Err() != nil {
			return false
		}
		if e.ParentID == "" {
			if e.DeclarationID != "" || e.Name != "" {
				return false
			}
			continue
		}
		d, exists := b.declarations[e.DeclarationID]
		if _, ok := b.environments[e.ParentID]; !ok || !exists || d.Name != e.Name || d.EnvironmentID != e.ParentID {
			return false
		}
	}
	for i, invocation := range b.graph.Invocations {
		if b.ctx.Err() != nil || invocation.ID == "" || !invocation.Complete || len(invocation.Diagnostics) != 0 || invocation.Kind != "let" || len(invocation.Arguments) != 0 || invocation.Body == nil {
			return false
		}
		if _, duplicate := b.invocations[invocation.ID]; duplicate {
			return false
		}
		d, ok := b.declarations[invocation.DeclarationID]
		if !ok || !d.Tabular || d.EnvironmentID != invocation.EnvironmentID || d.BodySpan != invocation.BodySpan {
			return false
		}
		b.invocations[invocation.ID] = i
	}
	return true
}

func (b *kqlLetLowering) spanEquals(span kql.AuthoredSourceSpan, text string) bool {
	return span.StartByte >= 0 && span.EndByte >= span.StartByte && span.EndByte <= len(b.query) && b.query[span.StartByte:span.EndByte] == text
}

func kqlBindingName(source string) (string, bool) {
	if plainTableName.MatchString(source) {
		return source, true
	}
	return accessQuotedIdentifier(source)
}

func (b *kqlLetLowering) spanNames(span kql.AuthoredSourceSpan, name string) bool {
	if span.StartByte < 0 || span.EndByte <= span.StartByte || span.EndByte > len(b.query) {
		return false
	}
	decoded, ok := kqlBindingName(b.query[span.StartByte:span.EndByte])
	return ok && decoded == name
}

func (b *kqlLetLowering) lexicalDeclaration(environment, name string) (kql.BindingDeclaration, bool) {
	for hops := 0; environment != "" && hops <= len(b.environments); hops++ {
		e, ok := b.environments[environment]
		if !ok {
			break
		}
		if e.Name == name {
			d, found := b.declarations[e.DeclarationID]
			return d, found
		}
		environment = e.ParentID
	}
	return kql.BindingDeclaration{}, false
}

func (b *kqlLetLowering) lower(q *kql.SemanticQuery, parent, environment string, depth int) (string, bool) {
	if b.ctx.Err() != nil || depth > len(b.invocations)+1 || len(q.Errors) != 0 || q.Dataflow == nil || !q.Dataflow.Complete || len(q.Dataflow.Diagnostics) != 0 || len(q.Pipelines) != 1 || len(q.Joins) != 0 || len(q.DataSourcePatterns) != 0 || len(q.PartitionPredicateScopes) != 0 || len(q.MvApplyPredicateScopes) != 0 {
		return "", false
	}
	flow, pipeline := q.Dataflow, q.Pipelines[0]
	if pipeline.Parent != -1 || pipeline.Operator != "" || pipeline.Operators != len(flow.Stages) || len(flow.Scopes) != len(flow.Stages)+1 {
		return "", false
	}
	scopes := map[string]kql.FieldScope{}
	var root kql.FieldScope
	for _, scope := range flow.Scopes {
		if scope.ID == "" || scope.Pipeline != 0 || scope.FormalOrdinal != nil || len(scope.ParameterFields) != 0 || scope.SourceKind != "" {
			return "", false
		}
		if _, duplicate := scopes[scope.ID]; duplicate {
			return "", false
		}
		scopes[scope.ID] = scope
		if scope.ParentID == "" {
			if root.ID != "" {
				return "", false
			}
			root = scope
		}
	}
	pipelineSource, nameOK := kqlBindingName(pipeline.Source)
	physicalName, physicalSourceOK := kqlPhysicalSourceName(b.ctx, pipeline.Source)
	rootMatchesSource := root.Source == pipelineSource
	if root.Mode == "input" {
		// Native physical input scopes retain the full authored envelope;
		// reference scopes instead name the decoded lexical binding.
		rootMatchesSource = physicalSourceOK && root.Source == pipeline.Source
	}
	if root.ID == "" || !nameOK || !rootMatchesSource || len(root.BindingIDs) != 0 || len(root.RemovedFields) != 0 {
		return "", false
	}
	scopeIDs, bindingIDs, stageIDs := map[string]string{}, map[string]string{}, map[string]string{}
	bodyPath := ""
	if parent != "" {
		bodyPath = "/binding_graph/invocations/" + strconv.Itoa(b.invocations[parent]) + "/body"
	}
	b.bodyBindings[bodyPath] = bindingIDs
	previous := ""
	if root.Mode == "reference" {
		i, ok := b.invocations[root.InvocationID]
		if !ok || root.Target == nil || root.Target.QueryPath != "/binding_graph/invocations/"+strconv.Itoa(i)+"/body" || b.visited[root.InvocationID] {
			return "", false
		}
		invocation := b.graph.Invocations[i]
		declaration, found := b.lexicalDeclaration(environment, root.Source)
		if !found || declaration.ID != invocation.DeclarationID || invocation.ParentID != parent || invocation.Body.Dataflow == nil || root.Target.ScopeID != invocation.Body.Dataflow.OutputScopeID || !b.spanNames(invocation.SourceSpan, root.Source) {
			return "", false
		}
		b.visited[root.InvocationID] = true
		previous, ok = b.lower(invocation.Body, invocation.ID, invocation.EnvironmentID, depth+1)
		if !ok {
			return "", false
		}
	} else if root.Mode == "input" && root.InvocationID == "" && root.Target == nil && physicalSourceOK && !b.letNames[physicalName] && len(b.flat.DataSources) == 0 {
		previous = "s" + strconv.Itoa(len(b.flat.Dataflow.Scopes))
		b.flat.Dataflow.Scopes = append(b.flat.Dataflow.Scopes, kql.FieldScope{ID: previous, Mode: "input", Source: root.Source})
		b.flat.DataSources = []string{physicalName}
		b.physicalSource = pipeline.Source
	} else {
		return "", false
	}
	if q.ExpressionIncomplete && root.Mode != "reference" {
		return "", false
	}
	scopeIDs[root.ID] = previous
	coveredFilters := map[string]bool{}
	for i, stage := range flow.Stages {
		if b.ctx.Err() != nil || stage.ID == "" || stage.Pipeline != 0 || stage.PipeStage != i || stage.InvocationID != "" || len(stage.Inputs) != 1 || stage.Inputs[0].QueryPath != "" || scopeIDs[stage.Inputs[0].ScopeID] != previous {
			return "", false
		}
		if _, duplicate := stageIDs[stage.ID]; duplicate {
			return "", false
		}
		scope, ok := scopes[stage.OutputScopeID]
		if !ok || scope.ParentID != stage.Inputs[0].ScopeID || scope.Target != nil || scope.InvocationID != "" || scope.Source != "" || !slices.Equal(scope.BindingIDs, stage.BindingIDs) {
			return "", false
		}
		newID := "t" + strconv.Itoa(len(b.flat.Dataflow.Stages))
		stageIDs[stage.ID] = newID
		newScope := "s" + strconv.Itoa(len(b.flat.Dataflow.Scopes))
		if _, duplicate := scopeIDs[scope.ID]; duplicate {
			return "", false
		}
		scopeIDs[scope.ID] = newScope
		for _, id := range stage.BindingIDs {
			if id == "" || bindingIDs[id] != "" {
				return "", false
			}
			bindingIDs[id] = "b" + strconv.Itoa(len(b.flat.Dataflow.Bindings)+len(bindingIDs))
		}
		copyStage := stage
		copyStage.ID, copyStage.PipeStage, copyStage.OutputScopeID = newID, len(b.flat.Dataflow.Stages), newScope
		copyStage.Inputs = []kql.ScopeReference{{ScopeID: previous}}
		copyStage.BindingIDs = remapBindingIDs(stage.BindingIDs, bindingIDs)
		copyScope := scope
		copyScope.ID, copyScope.ParentID, copyScope.BindingIDs = newScope, previous, copyStage.BindingIDs
		b.flat.Dataflow.Stages = append(b.flat.Dataflow.Stages, copyStage)
		b.flat.Dataflow.Scopes = append(b.flat.Dataflow.Scopes, copyScope)
		if stage.Command == "where" {
			expression, ok := ownedKQLLetExpression(q, stage.ID)
			if !ok {
				return "", false
			}
			expression, ok = b.resolveFilterBindings(expression, q, environment)
			if !ok {
				return "", false
			}
			copy, ok := b.remapExpression(expression, stage.ID, newID, copyStage.PipeStage, scopeIDs, bindingIDs)
			if !ok {
				return "", false
			}
			b.conditions = append(b.conditions, copy)
			coveredFilters[stage.ID] = true
		}
		previous = newScope
	}
	if scopeIDs[flow.OutputScopeID] != previous || len(bindingIDs) != len(flow.Bindings) {
		return "", false
	}
	seenBindings := map[string]bool{}
	for _, binding := range flow.Bindings {
		if b.ctx.Err() != nil || bindingIDs[binding.ID] == "" || seenBindings[binding.ID] || stageIDs[binding.StageID] == "" || scopeIDs[binding.InputScopeID] == "" || b.scalarUsesLetName(binding.Expression) {
			return "", false
		}
		seenBindings[binding.ID] = true
		copy := binding
		copy.ID, copy.StageID, copy.InputScopeID = bindingIDs[binding.ID], stageIDs[binding.StageID], scopeIDs[binding.InputScopeID]
		b.flat.Dataflow.Bindings = append(b.flat.Dataflow.Bindings, copy)
	}
	for _, aggregate := range q.Aggregations {
		if stageIDs[aggregate.StageID] == "" || bindingIDs[aggregate.BindingID] == "" {
			return "", false
		}
		copy := aggregate
		copy.StageID, copy.BindingID = stageIDs[aggregate.StageID], bindingIDs[aggregate.BindingID]
		for _, stage := range b.flat.Dataflow.Stages {
			if stage.ID == copy.StageID {
				copy.PipeStage = stage.PipeStage
			}
		}
		b.flat.Aggregations = append(b.flat.Aggregations, copy)
	}
	for _, condition := range q.Conditions {
		if !coveredFilters[condition.StageID] {
			return "", false
		}
	}
	b.flat.Dataflow.OutputScopeID = previous
	return previous, true
}

func remapBindingIDs(ids []string, mapping map[string]string) []string {
	result := make([]string, len(ids))
	for i, id := range ids {
		result[i] = mapping[id]
	}
	return result
}

func ownedKQLLetExpression(q *kql.SemanticQuery, id string) (*kql.SemanticExpression, bool) {
	if q.Expression != nil {
		tree, ok := kqlStageExpression(q.Expression, id)
		return tree, ok && tree != nil
	}
	var found *kql.SemanticExpression
	for _, fragment := range q.ExpressionFragments {
		tree, ok := kqlStageExpression(fragment, id)
		if !ok || (tree != nil && found != nil) {
			return nil, false
		}
		if tree != nil {
			found = tree
		}
	}
	return found, found != nil
}

func (b *kqlLetLowering) remapExpression(e *kql.SemanticExpression, oldID, newID string, ordinal int, scopes, bindings map[string]string) (*kql.SemanticExpression, bool) {
	copy := *e
	if e.Condition != nil {
		c := *e.Condition
		if c.StageID != oldID || scopes[c.InputScopeID] == "" {
			return nil, false
		}
		c.StageID, c.InputScopeID, c.PipeStage = newID, scopes[c.InputScopeID], ordinal
		var ok bool
		c.FieldBinding, ok = b.remapFieldBinding(c.FieldBinding, scopes, bindings)
		if !ok {
			return nil, false
		}
		c.RHS, ok = b.remapOperand(c.RHS, scopes, bindings)
		if !ok {
			return nil, false
		}
		copy.Condition = &c
	}
	if e.Scalar != nil {
		s := *e.Scalar
		if s.StageID != oldID || scopes[s.InputScopeID] == "" {
			return nil, false
		}
		s.StageID, s.InputScopeID, s.PipeStage = newID, scopes[s.InputScopeID], ordinal
		copy.Scalar = &s
	}
	copy.Children = make([]*kql.SemanticExpression, 0, len(e.Children))
	for _, child := range e.Children {
		part, ok := b.remapExpression(child, oldID, newID, ordinal, scopes, bindings)
		if !ok {
			return nil, false
		}
		copy.Children = append(copy.Children, part)
	}
	return &copy, true
}

func (b *kqlLetLowering) remapFieldBinding(ref *kql.FieldBindingRef, scopes, bindings map[string]string) (*kql.FieldBindingRef, bool) {
	if ref == nil {
		return nil, true
	}
	copy := *ref
	if scopes[ref.ScopeID] == "" {
		return nil, false
	}
	copy.ScopeID = scopes[ref.ScopeID]
	if ref.BindingQueryPath != "" {
		var exists bool
		bindings, exists = b.bodyBindings[ref.BindingQueryPath]
		if !exists {
			return nil, false
		}
	}
	if ref.BindingID != "" {
		copy.BindingID = bindings[ref.BindingID]
		if copy.BindingID == "" {
			return nil, false
		}
	}
	copy.BindingQueryPath = ""
	return &copy, true
}

func (b *kqlLetLowering) remapOperand(o *kql.Operand, scopes, bindings map[string]string) (*kql.Operand, bool) {
	if o == nil {
		return nil, true
	}
	copy := *o
	var ok bool
	copy.FieldBinding, ok = b.remapFieldBinding(o.FieldBinding, scopes, bindings)
	if !ok {
		return nil, false
	}
	copy.Items = make([]kql.Operand, len(o.Items))
	for i := range o.Items {
		item, ok := b.remapOperand(&o.Items[i], scopes, bindings)
		if !ok {
			return nil, false
		}
		copy.Items[i] = *item
	}
	return &copy, true
}

func (b *kqlLetLowering) scalarUsesLetName(text string) bool {
	x, ok := parseScalar(text, "kql")
	if !ok {
		// Unsupported scalar syntax remains unsupported in the stage adapter.
		return false
	}
	var uses func(*scalarExpr) bool
	uses = func(x *scalarExpr) bool {
		if x.kind == "field" && b.letNames[x.text] {
			return true
		}
		for _, child := range x.args {
			if uses(child) {
				return true
			}
		}
		return false
	}
	return uses(x)
}

// A native Binding identifies the lexical scalar reference even when the pinned
// parser's eager literal summary retained an earlier root declaration. Resolve
// that occurrence against its native environment, or ordered root declarations;
// never substitute unowned scalar syntax by identifier spelling.
func (b *kqlLetLowering) resolveFilterBindings(e *kql.SemanticExpression, q *kql.SemanticQuery, environment string) (*kql.SemanticExpression, bool) {
	if e.Scalar != nil || e.Search != nil {
		return nil, false
	}
	copy := *e
	if e.Condition != nil {
		c := *e.Condition
		if b.letNames[c.Field] || b.letNames[c.ValueReference] {
			return nil, false
		}
		var resolve func(*kql.Operand) (*kql.Operand, bool)
		resolve = func(o *kql.Operand) (*kql.Operand, bool) {
			if o == nil {
				return nil, true
			}
			result := *o
			if o.Binding != "" {
				text := ""
				if b.graph != nil {
					d, found := b.lexicalDeclaration(environment, o.Binding)
					if !found || d.Tabular {
						return nil, false
					}
					text = d.Expression
				} else {
					for _, d := range q.LetStatements {
						if d.Name == o.Binding {
							text = d.Expression
						}
					}
				}
				literal, ok := parseScalar(strings.TrimSpace(text), "kql")
				if !ok {
					return nil, false
				}
				kind, value := literal.kind, literal.text
				if kind == "unary" && (value == "-" || value == "+") && len(literal.args) == 1 && literal.args[0].kind == "number" {
					kind, value = "number", value+literal.args[0].text
				}
				if kind != "number" && kind != "string" && kind != "bool" && kind != "null" {
					return nil, false
				}
				result.Kind, result.Value, result.Source = kql.OperandKind(kind), value, text
				result.Type, result.Items, result.FieldBinding = "", nil, nil
				return &result, true
			}
			if o.Kind == kql.OperandField && b.letNames[o.Value] {
				return nil, false
			}
			result.Items = make([]kql.Operand, len(o.Items))
			for i := range o.Items {
				item, ok := resolve(&o.Items[i])
				if !ok {
					return nil, false
				}
				result.Items[i] = *item
			}
			return &result, true
		}
		rhs, ok := resolve(c.RHS)
		if !ok {
			return nil, false
		}
		c.RHS = rhs
		if rhs != nil && rhs.Binding != "" {
			c.Value = rhs.Value
		}
		copy.Condition = &c
	}
	copy.Children = make([]*kql.SemanticExpression, len(e.Children))
	for i, child := range e.Children {
		result, ok := b.resolveFilterBindings(child, q, environment)
		if !ok {
			return nil, false
		}
		copy.Children[i] = result
	}
	return &copy, true
}
