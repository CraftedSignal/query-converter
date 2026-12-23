package converter

import (
	"context"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

const assignmentSnapshotProfile = "Snapshot assignment needs proved non-null single-scalar strings or exact integers, with every numeric operand and intermediate within ±(2^53−1); unknown, nullable, multivalue and coercion-dependent values require an explicit profile."

// Internal stage reparses retain typed groups; value proof belongs to the
// completed ordered plan. The immutable context marker is request-local and
// never changes the captured shared budget/context or grants another allowance.
type snapshotPlanContextKey struct{}

func beginSnapshotPlan(ctx context.Context) (context.Context, bool) {
	ctx = withSPLSearchCoverage(ctx)
	if ctx.Value(snapshotPlanContextKey{}) != nil {
		return ctx, false
	}
	return context.WithValue(ctx, snapshotPlanContextKey{}, true), true
}

type snapshotValue struct {
	kind   string
	number int64
	text   string
	known  bool
	exact  bool
}
type snapshotFact struct {
	value snapshotValue
	typ   scalarType
}
type snapshotFacts map[string]snapshotFact
type assignmentSnapshotWork struct {
	ctx      context.Context
	coverage *splSearchCoverageWork
	plans    map[*queryStage]bool
	scalars  map[*scalarExpr]bool
}

func (w *assignmentSnapshotWork) spend(nodes int, texts ...string) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if nodes < 0 {
		return splSearchCoverageResource()
	}
	for i := 0; i < nodes; i++ {
		if err := w.coverage.spend(); err != nil {
			return err
		}
	}
	for _, s := range texts {
		if err := w.coverage.chargeBytes(len(s)); err != nil {
			return err
		}
	}
	return nil
}
func prepareAssignmentSnapshots(ctx context.Context, p parsedSource) parsedSource {
	if !p.complete || p.resource || p.invalid != "" || p.unsupported != "" {
		return p
	}
	w := assignmentSnapshotWork{ctx: ctx, coverage: newSPLSearchCoverage(ctx), plans: map[*queryStage]bool{}, scalars: map[*scalarExpr]bool{}}
	found, err := w.present(p, 0)
	if err == nil && !found {
		return p
	}
	if err == nil {
		var result parsedSource
		result, _, err = w.plan(p, 0)
		if err == nil {
			return result
		}
	}
	applySPLSearchCoverageFailure(&p, err)
	return p
}
func (w *assignmentSnapshotWork) present(p parsedSource, depth int) (bool, error) {
	if err := w.spend(1 + len(p.stages)); err != nil {
		return false, err
	}
	if depth > 128 {
		return false, splSearchCoverageResource()
	}
	if len(p.stages) > 0 {
		key := &p.stages[0]
		if w.plans[key] {
			return false, splSearchCoverageResource()
		}
		w.plans[key] = true
		defer delete(w.plans, key)
	}
	found := false
	for _, s := range p.stages {
		if s.assignmentPolicy != "" {
			if s.kind != "assign" || s.assignmentPolicy != assignmentSnapshot || len(s.assignments) < 2 {
				return false, fmt.Errorf("Unknown or incomplete assignment batch policy.")
			}
			found = true
		}
		if err := w.spend(len(s.branches)); err != nil {
			return false, err
		}
		for _, b := range s.branches {
			x, err := w.present(b, depth+1)
			if err != nil {
				return false, err
			}
			found = found || x
		}
	}
	return found, nil
}
func snapshotInteger(text string) (int64, bool) {
	plain, ok := plainDecimalSpelling(text, 32)
	if !ok || strings.Contains(plain, ".") {
		return 0, false
	}
	n, ok := new(big.Int).SetString(plain, 10)
	if !ok || !n.IsInt64() {
		return 0, false
	}
	v := n.Int64()
	return v, v >= -9007199254740991 && v <= 9007199254740991
}
func snapshotIntegerResult(n *big.Int) snapshotValue {
	if !n.IsInt64() {
		return snapshotValue{}
	}
	v := n.Int64()
	if v < -9007199254740991 || v > 9007199254740991 {
		return snapshotValue{}
	}
	return snapshotValue{kind: "number", number: v, known: true, exact: true}
}
func (w *assignmentSnapshotWork) clone(x *scalarExpr, facts snapshotFacts, depth int) (*scalarExpr, snapshotValue, error) {
	if !scalarOwnedArity(x) {
		return nil, snapshotValue{}, splSearchCoverageResource()
	}
	if err := w.spend(2+2*len(x.args), x.kind, x.text); err != nil {
		return nil, snapshotValue{}, err
	}
	if depth > 128 || w.scalars[x] {
		return nil, snapshotValue{}, splSearchCoverageResource()
	}
	w.scalars[x] = true
	defer delete(w.scalars, x)
	if err := w.coverage.chargeBytes(12 + 4*len(x.args)); err != nil {
		return nil, snapshotValue{}, err
	}
	c := *x
	c.args = make([]*scalarExpr, len(x.args))
	values := make([]snapshotValue, len(x.args))
	for i, arg := range x.args {
		var err error
		c.args[i], values[i], err = w.clone(arg, facts, depth+1)
		if err != nil {
			return nil, snapshotValue{}, err
		}
	}
	value := snapshotValue{}
	switch x.kind {
	case "number":
		if n, ok := snapshotInteger(x.text); ok {
			value = snapshotValue{kind: "number", number: n, known: true, exact: true}
		}
	case "string":
		value = snapshotValue{kind: "string", text: x.text, known: true, exact: true}
	case "field":
		value = facts[x.text].value
	case "unary":
		if len(values) == 1 && values[0].known && values[0].kind == "number" && (x.text == "-" || x.text == "+") {
			value = values[0]
			if x.text == "-" {
				value.number = -value.number
			}
		}
	case "binary":
		if len(values) == 2 && values[0].known && values[1].known && values[0].kind == "number" && values[1].kind == "number" {
			a, b := big.NewInt(values[0].number), big.NewInt(values[1].number)
			switch x.text {
			case "+":
				value = snapshotIntegerResult(a.Add(a, b))
			case "-":
				value = snapshotIntegerResult(a.Sub(a, b))
			case "*":
				value = snapshotIntegerResult(a.Mul(a, b))
			}
		}
	case "call":
		if x.text == "abs" && len(values) == 1 && values[0].known && values[0].kind == "number" {
			value = values[0]
			if value.number < 0 {
				value.number = -value.number
			}
		}
		if x.text == "concat" && len(values) > 0 {
			size := 0
			valid, exact := true, true
			for _, v := range values {
				exact = exact && v.exact
				valid = valid && v.known && v.kind == "string"
				if len(v.text) > limits.MaxSourceBytes-size {
					valid = false
					break
				}
				size += len(v.text)
			}
			if valid && !exact {
				value = snapshotValue{kind: "string", known: true}
			} else if valid {
				if err := w.coverage.chargeBytes(size); err != nil {
					return nil, snapshotValue{}, err
				}
				var b strings.Builder
				b.Grow(size)
				for _, v := range values {
					b.WriteString(v.text)
				}
				value = snapshotValue{kind: "string", text: b.String(), known: true, exact: true}
			}
		}
	}
	return &c, value, nil
}
func (w *assignmentSnapshotWork) plan(p parsedSource, depth int) (parsedSource, snapshotFacts, error) {
	if err := w.spend(1 + len(p.stages)); err != nil {
		return p, nil, err
	}
	if depth > 128 {
		return p, nil, splSearchCoverageResource()
	}
	if len(p.stages) > 0 {
		key := &p.stages[0]
		if w.plans[key] {
			return p, nil, splSearchCoverageResource()
		}
		w.plans[key] = true
		defer delete(w.plans, key)
	}
	fields := snapshotFacts{}
	if p.selector.kind == "spl" {
		names := scopeSourceNames(p.selector)
		valid := len(names) != 0
		for _, name := range names {
			if err := w.spend(1, name); err != nil {
				return p, nil, err
			}
			valid = valid && literalIndexName.MatchString(name)
		}
		if valid {
			v := snapshotValue{kind: "string", known: true}
			if len(names) == 1 {
				v.text, v.exact = strings.ToLower(names[0]), true
			}
			fields["index"] = snapshotFact{value: v, typ: scalarType{kind: "string"}}
		}
	}
	stages := make([]queryStage, 0, len(p.stages))
	for _, original := range p.stages {
		stage := original
		inputs := []snapshotFacts{fields}
		if err := w.spend(len(stage.branches)); err != nil {
			return p, nil, err
		}
		if len(stage.branches) > 0 {
			stage.branches = make([]parsedSource, len(original.branches))
			for i, b := range original.branches {
				child, facts, err := w.plan(b, depth+1)
				if err != nil {
					return p, nil, err
				}
				stage.branches[i] = child
				inputs = append(inputs, facts)
			}
		}
		switch stage.kind {
		case "assign", "rename":
			if stage.assignmentPolicy == assignmentSnapshot {
				// The holder occurs in every physical extraction. Reserve the
				// entire expansion before allocating member/command arrays.
				holder := original.assignments[0].field
				if err := w.spend(1, holder); err != nil {
					return p, nil, err
				}
				for i, a := range original.assignments {
					if err := w.spend(3, holder, a.field, strconv.Itoa(i), strconv.Itoa(i)); err != nil {
						return p, nil, err
					}
					if err := w.coverage.chargeBytes(80); err != nil {
						return p, nil, err
					}
				}
			}
			if err := w.spend(2 * len(stage.assignments)); err != nil {
				return p, nil, err
			}
			stage.assignments = make([]fieldAssignment, len(original.assignments))
			outputs := snapshotFacts{}
			seen := map[string]bool{}
			for i, a := range original.assignments {
				if err := w.spend(1, a.field); err != nil {
					return p, nil, err
				}
				if seen[a.field] || a.value == nil {
					return p, nil, fmt.Errorf("Snapshot assignment outputs must be distinct owned fields.")
				}
				seen[a.field] = true
				clone, value, err := w.clone(a.value, fields, 0)
				if err != nil {
					return p, nil, err
				}
				inferScalar(clone, p.selector.kind, func(name string) scalarType {
					if f, ok := fields[name]; ok {
						return f.typ
					}
					return scalarType{nullable: true}
				})
				clone = normalizeScalar(clone)
				if stage.assignmentPolicy == assignmentSnapshot && (!value.known || (value.kind != "number" && value.kind != "string")) {
					return p, nil, fmt.Errorf("%s", assignmentSnapshotProfile)
				}
				stage.assignments[i] = fieldAssignment{a.field, clone}
				outputs[a.field] = snapshotFact{value, clone.valueType}
				if stage.assignmentPolicy != assignmentSnapshot && stage.kind == "assign" {
					fields[a.field] = outputs[a.field]
				}
			}
			if stage.kind == "rename" {
				for _, a := range stage.assignments {
					delete(fields, a.value.text)
				}
			}
			for name, fact := range outputs {
				fields[name] = fact
			}
		case "drop":
			for _, name := range stage.fields {
				delete(fields, name)
			}
		case "project":
			next := snapshotFacts{}
			for _, name := range stage.fields {
				next[name] = fields[name]
			}
			fields = next
		case "aggregate":
			fields = snapshotFacts{}
			for _, a := range stage.aggregates {
				if a.function == "count" {
					fields[a.column] = snapshotFact{typ: scalarType{kind: "number"}}
				}
			}
		case "union", "append":
			merged := snapshotFacts{}
			for _, input := range inputs {
				if err := w.spend(len(input)); err != nil {
					return p, nil, err
				}
				for name := range input {
					merged[name] = snapshotFact{typ: scalarType{nullable: true}}
				}
			}
			for name := range merged {
				fact := inputs[0][name]
				for _, input := range inputs {
					if err := w.spend(1); err != nil {
						return p, nil, err
					}
					other, exists := input[name]
					if !exists || fact.value != other.value {
						if exists && fact.value.known && other.value.known && fact.value.kind == "string" && other.value.kind == "string" {
							fact.value = snapshotValue{kind: "string", known: true}
						} else {
							fact.value = snapshotValue{}
						}
					}
					if !exists || fact.typ.kind != other.typ.kind {
						fact.typ.kind = ""
					}
					fact.typ.nullable = fact.typ.nullable || !exists || other.typ.nullable
				}
				merged[name] = fact
			}
			fields = merged
		case "join": // Every represented join retains the left values. RHS facts
			// remain unknown until their collision/null ownership is separately proved.
		case "filter", "sort", "limit":
		default:
			fields = snapshotFacts{}
		}
		if stage.assignmentPolicy == assignmentSnapshot {
			// A proved authored JSON region may encode an acyclic snapshot too.
			// Restore the existing canonical safe ordering after exact proof.
			normal, err := assignmentStages(stage.assignments, true)
			if err != nil {
				return p, nil, err
			}
			if err := w.spend(len(normal)); err != nil {
				return p, nil, err
			}
			stages = append(stages, normal...)
		} else {
			stages = append(stages, stage)
		}
	}
	p.stages = stages
	return p, fields, nil
}
