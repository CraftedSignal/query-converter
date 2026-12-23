package converter

import "fmt"

// Proved field types constrain an emitted KQL operator even when the original
// SPL expression parses successfully. Unknown external fields keep their schema
// profile; a known incompatible pair requires an explicit coercion contract.
func validateKnownFilterTypes(p parsedSource, target string) error {
	if target != "kql" || p.selector.kind != "spl" {
		return nil
	}
	w := knownFilterTypeProof{remaining: limits.SemanticProofNodes, plans: map[*queryStage]bool{}, scalars: map[*scalarExpr]bool{}, filters: map[*filter]bool{}}
	if err := w.plan(p, 0); err != nil {
		return err
	}
	_, err := queryColumnTypes(p, w.filter, w.aggregate, w.merge)
	return err
}

type knownFilterTypeProof struct {
	remaining int
	plans     map[*queryStage]bool
	scalars   map[*scalarExpr]bool
	filters   map[*filter]bool
}

func (w *knownFilterTypeProof) spend(n int) error {
	if n < 0 || n > w.remaining {
		return &conversionResourceError{"Known filter type proof exceeded its bounded semantic work budget."}
	}
	w.remaining -= n
	return nil
}
func (w *knownFilterTypeProof) plan(p parsedSource, depth int) error {
	if depth > 128 {
		return &conversionResourceError{"Known filter type proof exceeded its plan depth budget."}
	}
	if err := w.spend(1); err != nil {
		return err
	}
	if len(p.stages) > 0 {
		id := &p.stages[0]
		if w.plans[id] {
			return &conversionResourceError{"Known filter type proof encountered recursive plan ownership."}
		}
		w.plans[id] = true
		defer delete(w.plans, id)
	}
	for _, s := range p.stages {
		if err := w.spend(1 + len(s.fields) + len(s.sorting) + len(s.aggregates)); err != nil {
			return err
		}
		for _, a := range s.assignments {
			if err := w.spend(1); err != nil {
				return err
			}
			if err := w.scalar(a.value, 0); err != nil {
				return err
			}
		}
		for _, b := range s.branches {
			if err := w.plan(b, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
func (w *knownFilterTypeProof) scalar(x *scalarExpr, depth int) error {
	if x == nil || depth > 128 || w.scalars[x] {
		return &conversionResourceError{"Known filter type proof has an incomplete, recursive or over-depth scalar."}
	}
	if err := w.spend(1); err != nil {
		return err
	}
	w.scalars[x] = true
	defer delete(w.scalars, x)
	for _, a := range x.args {
		if err := w.scalar(a, depth+1); err != nil {
			return err
		}
	}
	return nil
}
func (w *knownFilterTypeProof) merge(inputs []unionColumnTypes) error {
	names := map[string]bool{}
	for _, input := range inputs {
		if err := w.spend(1 + len(input)); err != nil {
			return err
		}
		for name := range input {
			names[name] = true
		}
	}
	// The merger compares each candidate field with each input. Check before
	// multiplying, so caller-built carriers cannot overflow the shared counter.
	if len(inputs) > 0 && len(names) > w.remaining/len(inputs) {
		return w.spend(w.remaining + 1)
	}
	return w.spend(len(names) * len(inputs))
}
func (w *knownFilterTypeProof) filter(f *filter, fields unionColumnTypes) error {
	return w.filterAt(f, fields, 0)
}
func (w *knownFilterTypeProof) aggregate(stage queryStage, fields unionColumnTypes) error {
	if err := w.spend(1 + len(stage.aggregates)); err != nil {
		return err
	}
	for _, metric := range stage.aggregates {
		switch metric.function {
		case "sum", "avg", "min", "max":
			for _, family := range filterTypeFamilies(fields[metric.field]) {
				if family != "number" {
					return fmt.Errorf("Known %s field %q used by %s requires a verified source/target aggregate coercion profile before emitting KQL.", family, metric.field, metric.function)
				}
			}
		}
	}
	return nil
}
func (w *knownFilterTypeProof) filterAt(f *filter, fields unionColumnTypes, depth int) error {
	if f == nil || depth > 128 || w.filters[f] {
		return &conversionResourceError{"Known filter type proof has an incomplete, recursive or over-depth predicate."}
	}
	if err := w.spend(1); err != nil {
		return err
	}
	w.filters[f] = true
	defer delete(w.filters, f)
	for _, c := range f.children {
		if err := w.filterAt(c, fields, depth+1); err != nil {
			return err
		}
	}
	left := fields[f.field]
	if len(filterTypeFamilies(left)) == 0 {
		return nil
	}
	switch f.op {
	case "eq", "ne", "gt", "ge", "lt", "le", "in":
		if f.kind == "list" {
			for _, o := range f.items {
				if err := w.operand(o, fields, left, f.field, 0); err != nil {
					return err
				}
			}
			return nil
		}
		right := knownUnionColumnType(f.kind)
		if f.kind == "field" {
			right = fields[f.value]
		}
		return checkFilterTypeFamilies(left, right, f.field, "predicate")
	case "regex", "glob":
		return checkFilterTypeFamilies(left, knownUnionColumnType("string"), f.field, "predicate")
	}
	return nil
}
func (w *knownFilterTypeProof) operand(o operand, fields unionColumnTypes, left unionColumnType, field string, depth int) error {
	if depth > 128 {
		return &conversionResourceError{"Known filter type proof exceeded its operand depth budget."}
	}
	if err := w.spend(1); err != nil {
		return err
	}
	right := knownUnionColumnType(o.kind)
	if o.kind == "field" {
		right = fields[o.text]
	}
	if err := checkFilterTypeFamilies(left, right, field, "list"); err != nil {
		return err
	}
	for _, item := range o.items {
		if err := w.operand(item, fields, left, field, depth+1); err != nil {
			return err
		}
	}
	return nil
}
func checkFilterTypeFamilies(left, right unionColumnType, field, operand string) error {
	for _, a := range filterTypeFamilies(left) {
		for _, b := range filterTypeFamilies(right) {
			if a != b {
				return fmt.Errorf("Known %s field %q and %s %s operand require a verified source/target scalar coercion profile before emitting KQL.", a, field, b, operand)
			}
		}
	}
	return nil
}

// An unknown/absent branch prevents a definite type but cannot erase a type
// already witnessed in another branch. KQL still compiles the column with that
// witnessed type. Examine the fixed type vocabulary without scanning arbitrary
// witness-map entries or promoting unknown fields to a fabricated family.
func filterTypeFamilies(fact unionColumnType) []string {
	var result []string
	if numericUnionColumnType(fact.value) || fact.observed["number"] || fact.observed["long"] || fact.observed["real"] {
		result = append(result, "number")
	}
	for _, kind := range []string{"string", "bool"} {
		if fact.value == kind || fact.observed[kind] {
			result = append(result, kind)
		}
	}
	return result
}
