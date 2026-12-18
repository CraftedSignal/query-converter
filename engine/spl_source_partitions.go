package converter

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	spl "github.com/craftedsignal/spl-parser"
)

type splSourcePartition struct {
	name      string
	predicate *filter
}

type splSourcePartitionResult struct {
	applies     bool
	partitions  []splSourcePartition
	emptySource string
}

// partitionSPLInitialSearch is called only after the original owned SEARCH
// source/Boolean coverage proof succeeds. A nil original native tree is never
// that proof; branch reconstruction must retain its separate coverage gate.
func partitionSPLInitialSearch(ctx context.Context, stage spl.DataflowStage, owned *filter) (splSourcePartitionResult, error) {
	w := splSourcePartitionWork{ctx: ctx, coverage: newSPLSearchCoverage(ctx), stage: stage.PipeStage, seen: map[string]bool{}}
	if err := w.charge(1, stage.ID, stage.Command, stage.Source); err != nil {
		return splSourcePartitionResult{}, err
	}
	if stage.Command != "search" || stage.ID == "" || stage.Pipeline != 0 || len(stage.Inputs) != 1 || stage.Inputs[0].QueryPath != "" {
		return splSourcePartitionResult{}, fmt.Errorf("The SPL source partition does not have one owned initial SEARCH stage.")
	}
	// This walk proves every original leaf before any routing atom is folded or
	// dead branch is discarded. Unknown event syntax cannot hide in an empty
	// source branch, nor can a nil Boolean node become evidence of TRUE.
	if err := w.validate(owned, map[*filter]bool{}, 0); err != nil {
		return splSourcePartitionResult{}, err
	}
	if len(w.names) == 0 {
		return splSourcePartitionResult{}, ctx.Err()
	}
	outside, err := w.specialize(owned, "", 0)
	if err != nil {
		return splSourcePartitionResult{}, err
	}
	if outside.truth != -1 {
		return splSourcePartitionResult{}, fmt.Errorf("The SEARCH index constraint can match physical sources outside its finite named source set.")
	}
	if err := w.charge(len(w.names)); err != nil {
		return splSourcePartitionResult{}, err
	}
	result := splSourcePartitionResult{applies: true}
	for _, name := range w.names {
		if err := w.charge(1, name); err != nil {
			return splSourcePartitionResult{}, err
		}
		part, err := w.specialize(owned, strings.ToLower(name), 0)
		if err != nil {
			return splSourcePartitionResult{}, err
		}
		if part.truth == -1 {
			continue
		}
		result.partitions = append(result.partitions, splSourcePartition{name, part.predicate})
	}
	if len(result.partitions) == 0 {
		// Keep the physical scope and an empty input before any common count or
		// aggregate; the caller must not replace the entire pipeline with zero rows.
		result.emptySource = w.names[0]
	}
	if err := ctx.Err(); err != nil {
		return splSourcePartitionResult{}, err
	}
	return result, nil
}

type splSourcePartitionWork struct {
	ctx      context.Context
	coverage *splSearchCoverageWork
	stage    int
	names    []string
	seen     map[string]bool
}

type splSourcePartitionExpr struct {
	predicate *filter
	truth     int // -1 FALSE, 0 residual, 1 TRUE; routing indices are never null.
}

func splSourcePartitionResource() error {
	return &conversionResourceError{"SPL source partition proof is incomplete or exceeds its bounded work budget."}
}

// Every edge is charged before following it or allocating its output slot.
// The coverage object shares the caller's original SEARCH proof allowance.
func (w *splSourcePartitionWork) charge(nodes int, texts ...string) error {
	// The shared allowance can have been installed on a parent context. Its
	// original deadline stays intact, while this invocation must also respect
	// cancellation or a shorter deadline on the derived context it received.
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if nodes < 0 {
		return splSourcePartitionResource()
	}
	for i := 0; i < nodes; i++ {
		if err := w.coverage.spend(); err != nil {
			return err
		}
	}
	for _, text := range texts {
		if err := w.coverage.chargeBytes(len(text)); err != nil {
			return err
		}
		if !utf8.ValidString(text) {
			return splSourcePartitionResource()
		}
	}
	return nil
}

func (w *splSourcePartitionWork) node(f *filter) error {
	if f == nil {
		return splSourcePartitionResource()
	}
	if err := w.charge(1, f.op, f.field, f.kind, f.value, f.truthPolicy); err != nil {
		return err
	}
	for _, edges := range []int{len(f.children), len(f.items), len(f.pattern)} {
		if err := w.charge(edges); err != nil {
			return err
		}
	}
	for _, token := range f.pattern {
		if err := w.charge(0, token.kind, token.text); err != nil {
			return err
		}
	}
	return nil
}

func (w *splSourcePartitionWork) validate(f *filter, path map[*filter]bool, depth int) error {
	if err := w.node(f); err != nil {
		return err
	}
	if depth > 128 || path[f] || !filterOwnedArity(f) {
		return splSourcePartitionResource()
	}
	path[f] = true
	defer delete(path, f)
	switch f.op {
	case "and", "or", "not":
		if f.op != "not" && len(f.children) < 2 || f.field != "" || f.kind != "" || f.value != "" || len(f.items) != 0 || len(f.pattern) != 0 || f.ci {
			return splSourcePartitionResource()
		}
		for _, child := range f.children {
			if err := w.validate(child, path, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if f.stage != w.stage || f.truthPolicy != "search" {
		return fmt.Errorf("Every SPL source partition predicate must belong to the initial SEARCH truth policy and stage.")
	}
	// IN/coalesced lists are already fully expanded by the typed SPL adapter.
	// An unconsumed list payload or extra pattern on another operator must not
	// disappear during source specialization.
	if len(f.items) != 0 || f.op != "glob" && len(f.pattern) != 0 {
		return splSourcePartitionResource()
	}
	if f.op == "constant" && (f.kind != "bool" || f.field != "" || f.value != "true" && f.value != "false") {
		return splSourcePartitionResource()
	}
	for _, token := range f.pattern {
		if token.kind != "literal" && token.kind != "star" && token.kind != "any" {
			return splSourcePartitionResource()
		}
	}
	if err := validateFilter(f, ""); err != nil {
		return err
	}
	if f.field == "index" {
		if f.kind != "string" || f.ci || f.op != "eq" && f.op != "ne" || !literalIndexName.MatchString(f.value) {
			return fmt.Errorf("The SEARCH index selector requires exact physical names and equality or inequality routing semantics.")
		}
		if err := w.charge(1, f.value); err != nil {
			return err
		}
		key := strings.ToLower(f.value)
		if !w.seen[key] {
			w.seen[key] = true
			w.names = append(w.names, f.value)
		}
	}
	return nil
}

func (w *splSourcePartitionWork) specialize(f *filter, index string, depth int) (splSourcePartitionExpr, error) {
	if err := w.node(f); err != nil {
		return splSourcePartitionExpr{}, err
	}
	if depth > 128 {
		return splSourcePartitionExpr{}, splSourcePartitionResource()
	}
	if f.field == "index" {
		truth := -1
		if (strings.ToLower(f.value) == index) == (f.op == "eq") {
			truth = 1
		}
		return splSourcePartitionExpr{truth: truth}, nil
	}
	if f.op == "constant" {
		truth := -1
		if f.value == "true" {
			truth = 1
		}
		return splSourcePartitionExpr{truth: truth}, nil
	}
	if f.op != "not" && f.op != "and" && f.op != "or" {
		copy := *f
		copy.children = nil
		copy.items = nil
		copy.pattern = append([]matchToken(nil), f.pattern...)
		return splSourcePartitionExpr{predicate: &copy}, nil
	}
	children := make([]*filter, 0, len(f.children))
	for _, child := range f.children {
		part, err := w.specialize(child, index, depth+1)
		if err != nil {
			return splSourcePartitionExpr{}, err
		}
		if f.op == "not" {
			if part.truth != 0 {
				return splSourcePartitionExpr{truth: -part.truth}, nil
			}
			copy := *f
			copy.items, copy.pattern = nil, nil
			copy.children = append(children, part.predicate)
			return splSourcePartitionExpr{predicate: &copy}, nil
		}
		if part.truth != 0 {
			if f.op == "and" && part.truth == -1 || f.op == "or" && part.truth == 1 {
				return part, nil
			}
			continue
		}
		children = append(children, part.predicate)
	}
	if len(children) == 0 {
		truth := -1
		if f.op == "and" {
			truth = 1
		}
		return splSourcePartitionExpr{truth: truth}, nil
	}
	if len(children) == 1 {
		return splSourcePartitionExpr{predicate: children[0]}, nil
	}
	copy := *f
	copy.items, copy.pattern = nil, nil
	copy.children = children
	return splSourcePartitionExpr{predicate: &copy}, nil
}
