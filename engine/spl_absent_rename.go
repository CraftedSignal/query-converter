package converter

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	spl "github.com/craftedsignal/spl-parser"
)

const renameSPLExact = "spl-exact"

type splRenameProofKey struct{}
type splRenameProofCache map[*spl.SemanticQuery]*splRenameGraph
type splRenameScope struct {
	id, mode, parent, source string
	pipeline                 int
	bindings, removed        []string
}
type splRenameBinding struct {
	valueBinding
	stage string
}
type splRenameGraph struct {
	stages                         map[string]int
	scopes                         map[string]splRenameScope
	bindings                       map[string][]splRenameBinding
	conditions                     map[string]bool
	diagnostics                    map[string][]string
	compositeDone, compositeActive bool
	occurrences                    int
	bindingOwners                  map[string]string
	chainDone, chainActive         bool
	chainOccurrences               int
}

func withSPLRenameProof(ctx context.Context) context.Context {
	if _, ok := ctx.Value(splRenameProofKey{}).(splRenameProofCache); ok {
		return ctx
	}
	return context.WithValue(ctx, splRenameProofKey{}, splRenameProofCache{})
}

func splRenameFailure() error {
	return fmt.Errorf("SPL RENAME requires every authored exact pair and its original stage, scope, binding and removal ownership.")
}

type splRenameWork struct{ coverage *splSearchCoverageWork }

func (w splRenameWork) spend(n int, text ...string) error {
	if n < 0 {
		return splSearchCoverageResource()
	}
	for i := 0; i < n; i++ {
		if err := w.coverage.spend(); err != nil {
			return err
		}
	}
	for _, value := range text {
		if err := w.coverage.contextErr(); err != nil {
			return err
		}
		if err := w.coverage.chargeBytes(len(value)); err != nil {
			return err
		}
	}
	return w.coverage.contextErr()
}

func (w splRenameWork) graph(q *spl.SemanticQuery) (*splRenameGraph, error) {
	if err := w.spend(len(q.Dataflow.Stages) + len(q.Dataflow.Scopes) + len(q.Dataflow.Bindings)); err != nil {
		return nil, err
	}
	g := &splRenameGraph{stages: map[string]int{}, scopes: map[string]splRenameScope{}, bindings: map[string][]splRenameBinding{}, conditions: map[string]bool{}, diagnostics: map[string][]string{}, bindingOwners: map[string]string{}}
	for i, s := range q.Dataflow.Stages {
		if err := w.spend(len(s.Inputs)+len(s.BindingIDs), s.ID, s.OutputScopeID); err != nil {
			return nil, err
		}
		if _, duplicate := g.stages[s.ID]; s.ID == "" || duplicate {
			return nil, splRenameFailure()
		}
		if s.Command == "rename" && len(q.Subsearches) == 0 && len(q.Joins) == 0 && (s.Pipeline != 0 || s.PipeStage != i) {
			return nil, splRenameFailure()
		}
		g.stages[s.ID] = i
	}
	for _, s := range q.Dataflow.Scopes {
		if err := w.spend(len(s.BindingIDs)+len(s.RemovedFields), s.ID, s.ParentID, s.Source); err != nil {
			return nil, err
		}
		if _, duplicate := g.scopes[s.ID]; s.ID == "" || duplicate {
			return nil, splRenameFailure()
		}
		g.scopes[s.ID] = splRenameScope{s.ID, s.Mode, s.ParentID, s.Source, s.Pipeline, s.BindingIDs, s.RemovedFields}
	}
	seen := map[string]bool{}
	for _, b := range q.Dataflow.Bindings {
		if err := w.spend(1, b.ID, b.StageID, b.Field, b.Expression, b.InputScopeID); err != nil {
			return nil, err
		}
		if _, owned := g.stages[b.StageID]; b.ID == "" || seen[b.ID] || !owned {
			return nil, splRenameFailure()
		}
		seen[b.ID] = true
		g.bindingOwners[b.ID] = b.StageID
		g.bindings[b.StageID] = append(g.bindings[b.StageID], splRenameBinding{valueBinding{b.ID, b.Field, b.Kind, b.Expression, b.Ordinal, b.InputScopeID}, b.StageID})
	}
	for _, c := range q.Conditions {
		if err := w.spend(1, c.StageID); err != nil {
			return nil, err
		}
		if _, ok := g.stages[c.StageID]; !ok {
			return nil, splRenameFailure()
		}
		g.conditions[c.StageID] = true
	}
	for _, d := range q.Dataflow.Diagnostics {
		if err := w.spend(1, d.StageID, d.Code, d.Message); err != nil {
			return nil, err
		}
		if _, ok := g.stages[d.StageID]; !ok {
			return nil, splRenameFailure()
		}
		g.diagnostics[d.StageID] = append(g.diagnostics[d.StageID], d.Code+":"+d.Message)
	}
	return g, nil
}

func (w splRenameWork) original(ctx context.Context, q *spl.SemanticQuery) (*splRenameGraph, error) {
	if q == nil || q.Dataflow == nil {
		return nil, splRenameFailure()
	}
	cache, _ := ctx.Value(splRenameProofKey{}).(splRenameProofCache)
	if g := cache[q]; g != nil {
		return g, w.coverage.contextErr()
	}
	g, err := w.graph(q)
	if err == nil && cache != nil {
		cache[q] = g
	}
	return g, err
}

func (w splRenameWork) name(token splSearchCoverageToken) (string, error) {
	if err := w.spend(1, token.text); err != nil {
		return "", err
	}
	if fieldName.MatchString(token.text) {
		return token.text, nil
	}
	// This is an explicit native field role. A single quoted token can name a
	// field; an arbitrary string expression cannot. The decoded logical name is
	// still subject to the existing converter identifier contract.
	if token.kind == "QUOTED_STRING" {
		x, ok := parseTypedScalar(token.text, "spl", nil)
		if ok && (x.kind == "field" || x.kind == "string") && fieldName.MatchString(x.text) {
			return x.text, nil
		}
	}
	return "", splRenameFailure()
}

func (w splRenameWork) pairs(source string) ([]fieldAssignment, error) {
	tokens, err := w.coverage.lexExact(source)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 || !strings.EqualFold(tokens[0].text, "rename") {
		return nil, splRenameFailure()
	}
	var pairs []fieldAssignment
	oldNames, destinations := map[string]bool{}, map[string]bool{}
	for at := 1; at < len(tokens); {
		if at+2 >= len(tokens) || !strings.EqualFold(tokens[at+1].text, "AS") {
			return nil, splRenameFailure()
		}
		old, err := w.name(tokens[at])
		if err != nil {
			return nil, err
		}
		output, err := w.name(tokens[at+2])
		if err != nil {
			return nil, err
		}
		if oldNames[old] || destinations[output] {
			return nil, splRenameFailure()
		}
		if err := w.spend(3, old, output); err != nil {
			return nil, err
		}
		oldNames[old], destinations[output] = true, true
		pairs = append(pairs, fieldAssignment{field: output, value: &scalarExpr{kind: "field", text: old, valueType: scalarType{nullable: true}}})
		at += 3
		if at < len(tokens) && tokens[at].kind == "COMMA" {
			at++
			if at == len(tokens) {
				return nil, splRenameFailure()
			}
		}
	}
	if len(pairs) == 0 {
		return nil, splRenameFailure()
	}
	for _, pair := range pairs {
		if err := w.spend(1); err != nil {
			return nil, err
		}
		if pair.field != pair.value.text && (oldNames[pair.field] || destinations[pair.value.text]) {
			return nil, fmt.Errorf("SPL RENAME cross-dependent pairs require an explicit evaluation policy.")
		}
	}
	return pairs, nil
}

// Whole original stage ownership is established before a composite caller may
// reparse ordinary stages. An unbound pair remains a deferred absence obligation;
// it is never discarded or inferred absent from its missing binding alone.
func ownedSPLRenameStage(ctx context.Context, q *spl.SemanticQuery, stageIndex int) (queryStage, bool, error) {
	w := splRenameWork{coverage: newSPLSearchCoverage(ctx)}
	if err := w.coverage.contextErr(); err != nil {
		return queryStage{}, false, err
	}
	if q == nil || q.Dataflow == nil || stageIndex < 0 || stageIndex >= len(q.Dataflow.Stages) {
		return queryStage{}, false, splRenameFailure()
	}
	s := q.Dataflow.Stages[stageIndex]
	if s.Command != "rename" {
		return queryStage{}, false, nil
	}
	fail := func() (queryStage, bool, error) { return queryStage{}, true, splRenameFailure() }
	if len(q.Errors) > 0 || s.ID == "" || s.Pipeline != 0 || (s.Effect != "rename" && s.Effect != "opaque") || len(s.Inputs) != 1 || s.Inputs[0].QueryPath != "" || s.Inputs[0].ScopeID == "" || s.OutputScopeID == "" || s.OutputScopeID == s.Inputs[0].ScopeID {
		return fail()
	}
	g, err := w.original(ctx, q)
	if err != nil {
		return queryStage{}, true, err
	}
	if _, err := w.chain(ctx, q, 0); err != nil {
		return queryStage{}, true, err
	}
	if g.stages[s.ID] != stageIndex {
		return fail()
	}
	input, ok := g.scopes[s.Inputs[0].ScopeID]
	if !ok || input.pipeline != s.Pipeline || input.mode != "input" && input.mode != "inherit" && input.mode != "closed" && input.mode != "opaque" {
		return fail()
	}
	out, ok := g.scopes[s.OutputScopeID]
	opaque := s.Effect == "opaque"
	if !ok || out.pipeline != s.Pipeline || out.parent != input.id || out.source != "" || !slices.Equal(out.bindings, s.BindingIDs) || g.conditions[s.ID] {
		return fail()
	}
	if opaque {
		if out.mode != "opaque" || len(out.removed) != 0 || len(s.BindingIDs) != 0 || len(g.bindings[s.ID]) != 0 || !slices.Equal(g.diagnostics[s.ID], []string{"unsupported_stage_dataflow:unsupported field scope for rename"}) {
			return fail()
		}
		if _, err := w.composite(ctx, q, 0); err != nil {
			return queryStage{}, true, err
		}
	} else if out.mode != "inherit" || len(g.diagnostics[s.ID]) != 0 {
		return fail()
	}
	pairs, err := w.pairs(s.Source)
	if err != nil {
		return queryStage{}, true, err
	}
	if err := w.spend(2*len(pairs) + len(s.BindingIDs)); err != nil {
		return queryStage{}, true, err
	}
	indices := map[string]int{}
	for i, pair := range pairs {
		indices[pair.value.text] = i
	}
	unbound := make([]bool, len(pairs))
	for i := range unbound {
		unbound[i] = true
	}
	owned := g.bindings[s.ID]
	if len(owned) != len(s.BindingIDs) {
		return fail()
	}
	byOrdinal := make([]int, len(owned))
	seen := map[string]bool{}
	for _, b := range owned {
		if b.id == "" || seen[b.id] || b.ordinal < 0 || b.ordinal >= len(s.BindingIDs) || s.BindingIDs[b.ordinal] != b.id || b.kind != "alias" || b.inputScope != input.id {
			return fail()
		}
		ts, err := w.coverage.lexExact(b.expression)
		if err != nil {
			return queryStage{}, true, err
		}
		if len(ts) != 1 {
			return fail()
		}
		old, err := w.name(ts[0])
		if err != nil {
			return queryStage{}, true, err
		}
		index, exists := indices[old]
		if !exists || pairs[index].field != b.field || !unbound[index] {
			return fail()
		}
		seen[b.id], unbound[index], byOrdinal[b.ordinal] = true, false, index
	}
	last := -1
	for _, index := range byOrdinal {
		if index <= last {
			return fail()
		}
		last = index
	}
	removed := make([]string, 0, len(pairs)*2)
	seenRemoved := map[string]bool{}
	for _, pair := range pairs {
		removed = append(removed, pair.value.text)
		seenRemoved[pair.value.text] = true
	}
	for i, pair := range pairs {
		if unbound[i] && !seenRemoved[pair.field] {
			removed = append(removed, pair.field)
			seenRemoved[pair.field] = true
		}
	}
	if !opaque && !slices.Equal(removed, out.removed) {
		return fail()
	}
	if err := w.coverage.contextErr(); err != nil {
		return queryStage{}, true, err
	}
	return queryStage{kind: "rename", assignments: pairs, renamePolicy: renameSPLExact, renameUnbound: unbound, renameWholeSource: opaque}, true, nil
}

// A common RENAME can inherit an opaque UNION scope even when every input is
// recoverable. This proof accounts for the complete original occurrence tree;
// it does not manufacture bindings or infer absence. That final obligation is
// resolved against the reconstructed source-SPL input by the lowerer.
// An opaque common operation is evidence of syntax/ownership, not absence; only
// inherited omitted aliases retain the native-removal absence obligation.
func (w splRenameWork) composite(ctx context.Context, q *spl.SemanticQuery, depth int) (int, error) {
	if err := w.spend(1); err != nil {
		return 0, err
	}
	if depth > 128 || q == nil || q.Dataflow == nil || len(q.Errors) != 0 || len(q.Joins) != 0 {
		return 0, splRenameFailure()
	}
	g, err := w.original(ctx, q)
	if err != nil {
		return 0, err
	}
	if g.compositeActive {
		return 0, splRenameFailure()
	}
	if g.compositeDone {
		return g.occurrences, w.coverage.contextErr()
	}
	count, err := w.chain(ctx, q, depth)
	if err != nil {
		return 0, err
	}
	g.compositeActive = true
	defer func() { g.compositeActive = false }()
	usedChildren := map[int]bool{}
	for _, s := range q.Dataflow.Stages {
		if err := w.spend(1+len(s.Inputs), s.Source); err != nil {
			return 0, err
		}
		ts, err := w.coverage.lexExact(s.Source)
		if err != nil {
			return 0, err
		}
		if len(ts) == 0 {
			return 0, splRenameFailure()
		}
		// Every root source is one stage, never an omitted trailing pipeline.
		brackets := 0
		for _, t := range ts {
			if err := w.spend(1); err != nil {
				return 0, err
			}
			if t.text == "[" {
				brackets++
			}
			if t.text == "]" {
				brackets--
			}
			if brackets < 0 || brackets == 0 && t.kind == "PIPE" {
				return 0, splRenameFailure()
			}
		}
		if brackets != 0 {
			return 0, splRenameFailure()
		}
		if s.Command != "search" && !strings.EqualFold(ts[0].text, s.Command) {
			return 0, splRenameFailure()
		}
		if s.Command == "union" {
			branches, ok := splUnionBranches(s.Source)
			if !ok || len(s.Inputs) != len(branches)+1 || s.Effect != "opaque" {
				return 0, splRenameFailure()
			}
			for j, edge := range s.Inputs[1:] {
				if !strings.HasPrefix(edge.QueryPath, "subsearches/") {
					return 0, splRenameFailure()
				}
				childIndex, err := strconv.Atoi(strings.TrimPrefix(edge.QueryPath, "subsearches/"))
				if err != nil || childIndex < 0 || childIndex >= len(q.Subsearches) || usedChildren[childIndex] {
					return 0, splRenameFailure()
				}
				child := q.Subsearches[childIndex]
				if _, err := w.composite(ctx, child, depth+1); err != nil {
					return 0, err
				}
				usedChildren[childIndex] = true
				authored, err := w.coverage.lexExact(branches[j])
				if err != nil {
					return 0, err
				}
				actual := []splSearchCoverageToken{}
				for k, stage := range child.Dataflow.Stages {
					part, err := w.coverage.lexExact(stage.Source)
					if err != nil {
						return 0, err
					}
					if err := w.spend(len(part) + 1); err != nil {
						return 0, err
					}
					if k > 0 {
						actual = append(actual, splSearchCoverageToken{kind: "PIPE", text: "|"})
					}
					actual = append(actual, part...)
				}
				if !slices.Equal(authored, actual) {
					return 0, splRenameFailure()
				}
			}
		} else if len(s.Inputs) != 1 {
			return 0, splRenameFailure()
		}
		for _, d := range g.diagnostics[s.ID] {
			if err := w.spend(1); err != nil {
				return 0, err
			}
			allowed := d == "unsupported_stage_dataflow:unsupported field scope for union" && s.Command == "union" || d == "unsupported_stage_dataflow:unsupported field scope for rename" && s.Command == "rename" || strings.HasPrefix(d, "unresolved_field_binding:") && s.Command == "where"
			if !allowed {
				return 0, splRenameFailure()
			}
		}
	}
	if len(usedChildren) != len(q.Subsearches) {
		return 0, splRenameFailure()
	}
	if err := w.coverage.contextErr(); err != nil {
		return 0, err
	}
	g.occurrences = count
	g.compositeDone = true
	return count, nil
}

// A valid source KQL project-rename excludes an already-existing destination.
// A generated SPL rename may carry the source-only pending marker after target
// reparse; accept it only when every pair is independently owned and bound.
// Unbound nonidentity pairs still require the full source absence lowering.
func sameRenamePolicy(expected, actual queryStage, target string) bool {
	if expected.renamePolicy == actual.renamePolicy && expected.renameWholeSource == actual.renameWholeSource && slices.Equal(expected.renameUnbound, actual.renameUnbound) {
		return true
	}
	if target != "spl" || expected.kind != "rename" || actual.kind != "rename" || expected.renamePolicy != "" || len(expected.renameUnbound) != 0 || actual.renamePolicy != renameSPLExact || len(actual.renameUnbound) != len(actual.assignments) {
		return false
	}
	for i, unbound := range actual.renameUnbound {
		if unbound && (actual.assignments[i].value == nil || actual.assignments[i].field != actual.assignments[i].value.text) {
			return false
		}
	}
	return true
}

// Validate original predecessor/occurrence ownership once per semantic query.
// Scope names alone are not proof: a coherently rewired rename must not borrow
// an earlier input even if its binding and output parent were rewired too.
func (w splRenameWork) chain(ctx context.Context, q *spl.SemanticQuery, depth int) (int, error) {
	if err := w.spend(1); err != nil {
		return 0, err
	}
	if depth > 128 || q == nil || q.Dataflow == nil {
		return 0, splRenameFailure()
	}
	g, err := w.original(ctx, q)
	if err != nil {
		return 0, err
	}
	if g.chainActive {
		return 0, splRenameFailure()
	}
	if g.chainDone {
		return g.chainOccurrences, w.coverage.contextErr()
	}
	g.chainActive = true
	defer func() { g.chainActive = false }()
	previous := ""
	ordinal := 0
	usedEdges := map[string]bool{}
	usedScopes := map[string]bool{}
	for i, s := range q.Dataflow.Stages {
		if err := w.spend(1 + len(s.Inputs)); err != nil {
			return 0, err
		}
		if s.Pipeline != 0 || s.PipeStage != ordinal || len(s.Inputs) == 0 || s.Inputs[0].QueryPath != "" {
			return 0, splRenameFailure()
		}
		if i == 0 {
			root, ok := g.scopes[s.Inputs[0].ScopeID]
			if !ok || root.mode != "input" || root.parent != "" || root.pipeline != 0 {
				return 0, splRenameFailure()
			}
			previous = root.id
			usedScopes[root.id] = true
		}
		if previous == "" || s.Inputs[0].ScopeID != previous || s.OutputScopeID == previous {
			return 0, splRenameFailure()
		}
		ordinal++
		for _, edge := range s.Inputs[1:] {
			var child *spl.SemanticQuery
			if usedEdges[edge.QueryPath] {
				return 0, splRenameFailure()
			}
			usedEdges[edge.QueryPath] = true
			switch {
			case strings.HasPrefix(edge.QueryPath, "subsearches/"):
				n, err := strconv.Atoi(strings.TrimPrefix(edge.QueryPath, "subsearches/"))
				if err != nil || n < 0 || n >= len(q.Subsearches) {
					return 0, splRenameFailure()
				}
				child = q.Subsearches[n]
			case strings.HasPrefix(edge.QueryPath, "joins/"):
				n, err := strconv.Atoi(strings.TrimPrefix(edge.QueryPath, "joins/"))
				if err != nil || n < 0 || n >= len(q.Joins) {
					return 0, splRenameFailure()
				}
				child = q.Joins[n].Subquery
			default:
				return 0, splRenameFailure()
			}
			if child == nil || child.Dataflow == nil || child.Dataflow.OutputScopeID != edge.ScopeID {
				return 0, splRenameFailure()
			}
			count, err := w.chain(ctx, child, depth+1)
			if err != nil {
				return 0, err
			}
			ordinal += count
		}
		cursor := s.OutputScopeID
		seen := map[string]bool{}
		for cursor != previous {
			if err := w.spend(1); err != nil {
				return 0, err
			}
			scope, ok := g.scopes[cursor]
			if !ok || seen[cursor] || usedScopes[cursor] || scope.pipeline != 0 || scope.parent == "" {
				return 0, splRenameFailure()
			}
			seen[cursor] = true
			usedScopes[cursor] = true
			if cursor != s.OutputScopeID {
				if scope.mode != "inherit" || len(scope.bindings) == 0 {
					return 0, splRenameFailure()
				}
				for _, id := range scope.bindings {
					if err := w.spend(1); err != nil {
						return 0, err
					}
					if g.bindingOwners[id] != s.ID {
						return 0, splRenameFailure()
					}
				}
			}
			cursor = scope.parent
		}
		previous = s.OutputScopeID
	}
	if previous == "" || previous != q.Dataflow.OutputScopeID || len(usedScopes) != len(g.scopes) {
		return 0, splRenameFailure()
	}
	g.chainOccurrences = ordinal
	g.chainDone = true
	return ordinal, w.coverage.contextErr()
}
