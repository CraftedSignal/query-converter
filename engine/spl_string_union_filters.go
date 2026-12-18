package converter

import "fmt"

// KQL string cells cannot retain SPL's missing/null distinction after UNION.
// Move an adjacent row filter to the completed inputs, specializing only proved
// absent/non-null fields. Unencodable cells must be hidden or every input that
// could return them must be proved empty; empty-string substitution is not a
// proof of source presence.
func lowerSPLStringUnionFilters(p parsedSource, target string) parsedSource {
	if target != "kql" || p.selector.kind != "spl" || !p.complete || p.resource || p.invalid != "" || p.unsupported != "" {
		return p
	}
	w := splStringUnionWork{remaining: limits.SemanticProofNodes, text: MaxSourceBytes, active: map[*queryStage]bool{}, filters: map[*filter]bool{}, scalars: map[*scalarExpr]bool{}}
	result, _, err := w.plan(p, 0)
	if err != nil {
		if resource, ok := err.(*conversionResourceError); ok {
			panic(resource)
		}
		// A proved scalar-type contradiction has an existing, more precise
		// diagnostic. Let normal validation report it, rather than masking it
		// with a new schema-profile limitation.
		if known := validateKnownFilterTypes(p, target); known != nil {
			if resource, ok := known.(*conversionResourceError); ok {
				panic(resource)
			}
			return p
		}
		p.unsupported = err.Error()
		return p
	}
	return result
}

type splStringUnionState struct {
	// This is an exact SPL schema inventory: UNION never synthesizes KQL's
	// type/collision suffix names. The global KQL validator stays separate.
	scope         kqlScopeInventory
	kinds         map[string]string
	stringWitness map[string]bool // possible string family, including unknown unions
	present       map[string]bool // proved non-null in every source row
}

func newSPLStringUnionState() splStringUnionState {
	return splStringUnionState{scope: newKQLScopeInventory(), kinds: map[string]string{}, stringWitness: map[string]bool{}, present: map[string]bool{}}
}

type splStringUnionWork struct {
	remaining, text int
	active          map[*queryStage]bool
	filters         map[*filter]bool
	scalars         map[*scalarExpr]bool
}

func (w *splStringUnionWork) spend(nodes, bytes int) {
	if nodes < 0 || nodes > w.remaining || bytes < 0 || bytes > w.text {
		panic(&conversionResourceError{"SPL string-UNION proof exceeded its bounded node/text budget."})
	}
	w.remaining -= nodes
	w.text -= bytes
}

func (w *splStringUnionWork) absent(s splStringUnionState, name string) bool {
	w.spend(1, len(name))
	return s.scope.absent[name] || s.scope.closed && !s.scope.names[name]
}

func (w *splStringUnionWork) scalar(x *scalarExpr, s splStringUnionState, depth int) (string, bool) {
	if !scalarOwnedArity(x) {
		panic(&conversionResourceError{"SPL string-UNION proof encountered incomplete scalar ownership."})
	}
	w.spend(1+len(x.args), len(x.text))
	if depth > 128 || w.scalars[x] {
		panic(&conversionResourceError{"SPL string-UNION proof encountered recursive scalar ownership."})
	}
	w.scalars[x] = true
	defer delete(w.scalars, x)
	for _, arg := range x.args {
		w.scalar(arg, s, depth+1)
	}
	if x.kind == "field" {
		return s.kinds[x.text], s.present[x.text]
	}
	if x.kind == "string" || x.kind == "number" || x.kind == "bool" {
		return x.kind, true
	}
	return x.valueType.kind, !x.valueType.nullable && x.valueType.kind != ""
}

func (w *splStringUnionWork) advance(s splStringUnionState, stage queryStage) splStringUnionState {
	switch stage.kind {
	case "assign":
		if stage.assignmentPolicy == assignmentSnapshot {
			w.spend(4*len(stage.assignments), 0)
			kinds, present, witnesses, absent := make([]string, len(stage.assignments)), make([]bool, len(stage.assignments)), make([]bool, len(stage.assignments)), make([]bool, len(stage.assignments))
			for i, a := range stage.assignments {
				kinds[i], present[i] = w.scalar(a.value, s, 0)
				witnesses[i] = kinds[i] == "string"
				if a.value != nil && a.value.kind == "field" {
					witnesses[i] = s.stringWitness[a.value.text]
					absent[i] = w.absent(s, a.value.text)
				}
			}
			for i, a := range stage.assignments {
				if absent[i] {
					s.scope.remove(a.field)
					delete(s.kinds, a.field)
					delete(s.present, a.field)
					delete(s.stringWitness, a.field)
				} else {
					s.scope.write(a.field)
					s.kinds[a.field], s.present[a.field], s.stringWitness[a.field] = kinds[i], present[i], witnesses[i]
				}
			}
			break
		}
		for _, a := range stage.assignments {
			w.spend(1, len(a.field))
			kind, present := w.scalar(a.value, s, 0)
			witness := kind == "string"
			if a.value != nil && a.value.kind == "field" {
				witness = s.stringWitness[a.value.text]
			}
			if a.value != nil && a.value.kind == "field" && w.absent(s, a.value.text) {
				s.scope.remove(a.field)
				delete(s.kinds, a.field)
				delete(s.present, a.field)
				delete(s.stringWitness, a.field)
			} else {
				s.scope.write(a.field)
				s.kinds[a.field], s.present[a.field] = kind, present
				s.stringWitness[a.field] = witness
			}
		}
	case "rename":
		w.spend(len(stage.assignments), 0)
		kinds, present, witnesses := make([]string, len(stage.assignments)), make([]bool, len(stage.assignments)), make([]bool, len(stage.assignments))
		for i, a := range stage.assignments {
			kinds[i], present[i] = w.scalar(a.value, s, 0)
			if a.value != nil && a.value.kind == "field" {
				witnesses[i] = s.stringWitness[a.value.text]
			}
		}
		for _, a := range stage.assignments {
			if a.value != nil {
				s.scope.remove(a.value.text)
				delete(s.kinds, a.value.text)
				delete(s.present, a.value.text)
				delete(s.stringWitness, a.value.text)
			}
		}
		for i, a := range stage.assignments {
			s.scope.write(a.field)
			s.kinds[a.field], s.present[a.field] = kinds[i], present[i]
			s.stringWitness[a.field] = witnesses[i]
		}
	case "drop":
		for _, name := range stage.fields {
			w.spend(1, len(name))
			s.scope.remove(name)
			delete(s.kinds, name)
			delete(s.present, name)
			delete(s.stringWitness, name)
		}
	case "project", "aggregate":
		next := newSPLStringUnionState()
		next.scope.closed = true
		for _, name := range stage.fields {
			w.spend(1, len(name))
			if !w.absent(s, name) {
				next.scope.write(name)
			}
			next.kinds[name], next.present[name] = s.kinds[name], s.present[name]
			next.stringWitness[name] = s.stringWitness[name]
		}
		for _, a := range stage.aggregates {
			w.spend(1, len(a.field)+len(a.column))
			next.scope.write(a.column)
			kind := "number"
			if a.function == "min" || a.function == "max" {
				kind = s.kinds[a.field]
			}
			next.kinds[a.column] = kind
			if a.function == "min" || a.function == "max" {
				next.stringWitness[a.column] = s.stringWitness[a.field]
			}
			next.present[a.column] = a.function == "count" || len(stage.fields) > 0 && s.present[a.field]
		}
		s = next
	case "join":
		s = newSPLStringUnionState()
	}
	return s
}

func (w *splStringUnionWork) merge(inputs []splStringUnionState) (splStringUnionState, map[string]bool) {
	result := newSPLStringUnionState()
	columns, missingCandidates := map[string]bool{}, map[string]bool{}
	result.scope.closed = true
	for _, input := range inputs {
		w.spend(1+len(input.scope.names)+len(input.scope.absent), 0)
		result.scope.closed = result.scope.closed && input.scope.closed
		for name := range input.scope.names {
			result.scope.names[name] = true
		}
		for name := range input.kinds {
			w.spend(1, len(name))
			columns[name] = true
		}
		for name := range input.scope.absent {
			missingCandidates[name] = true
		}
		for name, witness := range input.stringWitness {
			w.spend(1, len(name))
			if witness {
				columns[name] = true
			}
		}
	}
	for name := range missingCandidates {
		absent := true
		for _, input := range inputs {
			absent = w.absent(input, name) && absent
		}
		if absent {
			result.scope.absent[name] = true
		}
	}
	hazards := map[string]bool{}
	for name := range columns {
		kind, present, stringWitness, missingWitness := inputs[0].kinds[name], true, false, false
		for _, input := range inputs {
			w.spend(1, 0)
			stringWitness = stringWitness || input.stringWitness[name] || input.kinds[name] == "string"
			missingWitness = missingWitness || w.absent(input, name)
			if kind != input.kinds[name] {
				kind = ""
			}
			present = present && input.present[name]
		}
		result.kinds[name], result.present[name] = kind, present
		result.stringWitness[name] = stringWitness
		if stringWitness && missingWitness {
			hazards[name] = true
		}
	}
	return result, hazards
}

func splStringUnionProfile() error {
	return fmt.Errorf("A missing SPL value and an empty KQL string cell require an explicit string/null schema profile; adjacent branch-local filters must eliminate every affected missing input, or a closed projection must remove the affected field.")
}

func (w *splStringUnionWork) plan(p parsedSource, depth int) (parsedSource, splStringUnionState, error) {
	s := newSPLStringUnionState()
	w.spend(1+len(p.stages), len(p.selector.name))
	if depth > 128 || !p.complete || p.resource || p.invalid != "" || p.unsupported != "" {
		return p, s, splStringUnionProfile()
	}
	if len(p.stages) != 0 {
		id := &p.stages[0]
		if w.active[id] {
			panic(&conversionResourceError{"SPL string-UNION proof encountered recursive plan ownership."})
		}
		w.active[id] = true
		defer delete(w.active, id)
	}
	stages := make([]queryStage, 0, len(p.stages))
	for i := 0; i < len(p.stages); i++ {
		stage := p.stages[i]
		if stage.kind != "union" && stage.kind != "append" {
			if stage.kind == "filter" {
				if err := w.proveFilter(stage.expression, 0); err != nil {
					return p, s, err
				}
			}
			s = w.advance(s, stage)
			stages = append(stages, stage)
			continue
		}
		w.spend(len(stage.branches), 0)
		branches := make([]parsedSource, len(stage.branches))
		inputs := []splStringUnionState{s}
		for j, branch := range stage.branches {
			var state splStringUnionState
			var err error
			branches[j], state, err = w.plan(branch, depth+1)
			if err != nil {
				return p, s, err
			}
			inputs = append(inputs, state)
		}
		stage.branches = branches
		var hazards map[string]bool
		s, hazards = w.merge(inputs)
		if len(hazards) == 0 {
			stages = append(stages, stage)
			continue
		}
		if w.hazardsUnobservedAfter(p.stages[i+1:], hazards) {
			stages = append(stages, stage)
			continue
		}
		end := i + 1
		for end < len(p.stages) && p.stages[end].kind == "filter" {
			w.spend(1, 0)
			end++
		}
		filters := p.stages[i+1 : end]
		if end < len(p.stages) && p.stages[end].kind == "aggregate" && p.stages[end].groupNullPolicy == "drop" && len(p.stages[end].fields) > 0 {
			// SPL grouping itself rejects rows with missing keys. Normalization
			// may already have absorbed an explicit isnotnull WHERE into this
			// policy. Recover that semantic input filter before KQL fills string
			// cells at UNION; never move the aggregation into the branches.
			fields := p.stages[end].fields
			w.spend(len(filters)+1+len(fields), 0)
			guards := make([]*filter, 0, len(fields))
			for _, field := range fields {
				w.spend(2, len(field))
				guards = append(guards, group("not", &filter{op: "isnull", field: field}))
			}
			expression := guards[0]
			if len(guards) > 1 {
				w.spend(1, 0)
				expression = group("and", guards...)
			}
			withGuard := make([]queryStage, len(filters)+1)
			copy(withGuard, filters)
			withGuard[len(filters)] = queryStage{kind: "filter", expression: expression}
			filters = withGuard
		}
		// Prove every original leaf before specializing any input, including
		// later predicates whose rows an earlier filter would eliminate.
		for _, filterStage := range filters {
			if err := w.proveFilter(filterStage.expression, 0); err != nil {
				return p, s, err
			}
		}
		w.spend(len(inputs), 0)
		empty := make([]bool, len(inputs))
		for _, input := range inputs {
			for name := range hazards {
				if !w.absent(input, name) && (!input.present[name] || input.kinds[name] != "string") {
					return p, s, splStringUnionProfile()
				}
			}
		}
		for _, filterStage := range filters {
			for k, input := range inputs {
				copy := filterStage
				copy.expression = w.specialize(filterStage.expression, input, false, 0)
				if copy.expression != nil && copy.expression.op == "constant" {
					if copy.expression.value == "true" {
						continue
					}
					// An empty rowset is a typed stage, independent of any
					// removed column and of native bare-Boolean extraction.
					copy = queryStage{kind: "limit", count: "0"}
					empty[k] = true
				}
				w.spend(1, 0)
				if k == 0 {
					stages = append(stages, copy)
				} else {
					branch := &stage.branches[k-1]
					w.spend(len(branch.stages), 0)
					branch.stages = append(append([]queryStage{}, branch.stages...), copy)
				}
			}
		}
		// A string may remain observable if every input missing that field is
		// now empty. Keep the full schema inventory: even zero-row branches can
		// affect KQL UNION column types, checked by the separate type validator.
		w.spend(len(hazards), 0)
		unresolved := make(map[string]bool, len(hazards))
		for name := range hazards {
			resolved := len(filters) != 0
			for k, input := range inputs {
				w.spend(1, 0)
				if !empty[k] && w.absent(input, name) {
					resolved = false
				}
			}
			if !resolved {
				unresolved[name] = true
			}
		}
		if len(unresolved) != 0 {
			if end >= len(p.stages) || p.stages[end].kind != "project" {
				return p, s, splStringUnionProfile()
			}
			for _, field := range p.stages[end].fields {
				w.spend(1, len(field))
				if unresolved[field] {
					return p, s, splStringUnionProfile()
				}
			}
		}
		for name := range hazards {
			if !unresolved[name] {
				w.spend(1, len(name))
				s.kinds[name], s.present[name] = "string", true
			}
		}
		// The target adapter distinguishes bounded nonstreaming inputs from
		// streaming unions. A new empty-input limit is bounded by zero, so use
		// that same existing typed classification without changing the row bag.
		stage.kind = chooseUnionKind(parsedSource{stages: stages}, stage.branches)
		stages = append(stages, stage)
		i = end - 1
	}
	p.stages = stages
	return p, s, nil
}

// Every original predicate atom must have a target contract before any Boolean
// specialization can remove it. In particular, an opaque scalar has no field
// identity, so an empty placeholder must never be treated as an absent column.
func (w *splStringUnionWork) proveFilter(f *filter, depth int) error {
	if !filterOwnedArity(f) {
		panic(&conversionResourceError{"SPL string-UNION proof encountered incomplete predicate ownership."})
	}
	w.spend(1+len(f.children)+len(f.items)+len(f.pattern), len(f.field)+len(f.value))
	if depth > 128 || w.filters[f] {
		panic(&conversionResourceError{"SPL string-UNION proof encountered recursive filter ownership."})
	}
	w.filters[f] = true
	defer delete(w.filters, f)
	for _, item := range f.items {
		w.spend(0, len(item.text))
	}
	for _, token := range f.pattern {
		w.spend(0, len(token.text))
	}
	if len(f.children) != 0 {
		for _, child := range f.children {
			if err := w.proveFilter(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return validateFilter(f, "kql")
}

// Preserve the original plan when every changed cell is killed before any
// operation can observe it. SPL writes are sequential, and even an unknown
// overwrite removes the old value (a null RHS erases the destination).
func (w *splStringUnionWork) hazardsUnobservedAfter(stages []queryStage, hazards map[string]bool) bool {
	w.spend(len(hazards), 0)
	live := map[string]bool{}
	for name := range hazards {
		live[name] = true
	}
	for _, stage := range stages {
		w.spend(1, 0)
		if len(live) == 0 {
			return true
		}
		switch stage.kind {
		case "assign":
			if stage.assignmentPolicy == assignmentSnapshot {
				for _, a := range stage.assignments {
					w.spend(1, len(a.field))
					if w.scalarReadsLive(a.value, live, 0) {
						return false
					}
				}
				for _, a := range stage.assignments {
					delete(live, a.field)
				}
				break
			}
			for _, a := range stage.assignments {
				w.spend(1, len(a.field))
				if w.scalarReadsLive(a.value, live, 0) {
					return false
				}
				delete(live, a.field)
			}
		case "rename":
			for _, a := range stage.assignments {
				if w.scalarReadsLive(a.value, live, 0) {
					return false
				}
			}
			for _, a := range stage.assignments {
				delete(live, a.field)
			}
		case "drop":
			for _, field := range stage.fields {
				w.spend(1, len(field))
				delete(live, field)
			}
		case "project", "aggregate":
			for _, field := range stage.fields {
				w.spend(1, len(field))
				if live[field] {
					return false
				}
			}
			for _, metric := range stage.aggregates {
				w.spend(1, len(metric.field))
				if live[metric.field] {
					return false
				}
			}
			return true
		case "filter":
			if w.filterReadsLive(stage.expression, live, 0) {
				return false
			}
		case "sort":
			for _, key := range stage.sorting {
				w.spend(1, len(key.field))
				if live[key.field] {
					return false
				}
			}
		case "limit":
		default:
			return false
		}
	}
	return len(live) == 0
}

func (w *splStringUnionWork) scalarReadsLive(x *scalarExpr, live map[string]bool, depth int) bool {
	if !scalarOwnedArity(x) {
		panic(&conversionResourceError{"SPL string-UNION proof encountered incomplete scalar ownership."})
	}
	w.spend(1+len(x.args), len(x.text))
	if depth > 128 || w.scalars[x] {
		panic(&conversionResourceError{"SPL string-UNION proof encountered recursive scalar ownership."})
	}
	w.scalars[x] = true
	defer delete(w.scalars, x)
	if x.kind == "field" && live[x.text] {
		return true
	}
	for _, child := range x.args {
		if w.scalarReadsLive(child, live, depth+1) {
			return true
		}
	}
	return false
}

func (w *splStringUnionWork) filterReadsLive(f *filter, live map[string]bool, depth int) bool {
	if !filterOwnedArity(f) {
		panic(&conversionResourceError{"SPL string-UNION proof encountered incomplete predicate ownership."})
	}
	w.spend(1+len(f.children)+len(f.items), len(f.field)+len(f.value))
	if depth > 128 || w.filters[f] {
		panic(&conversionResourceError{"SPL string-UNION proof encountered recursive filter ownership."})
	}
	w.filters[f] = true
	defer delete(w.filters, f)
	if live[f.field] || f.kind == "field" && live[f.value] {
		return true
	}
	for _, item := range f.items {
		w.spend(1, len(item.text))
		if item.kind == "field" && live[item.text] {
			return true
		}
	}
	for _, child := range f.children {
		if w.filterReadsLive(child, live, depth+1) {
			return true
		}
	}
	return false
}

// Return the source TRUE (or FALSE under negative polarity) acceptance formula.
// UNKNOWN is never converted into TRUE by a NOT around an absent comparison.
func (w *splStringUnionWork) specialize(f *filter, s splStringUnionState, negative bool, depth int) *filter {
	if !filterOwnedArity(f) {
		panic(&conversionResourceError{"SPL string-UNION proof encountered incomplete predicate ownership."})
	}
	w.spend(1+len(f.children)+len(f.items), len(f.field)+len(f.value))
	if depth > 128 || w.filters[f] {
		panic(&conversionResourceError{"SPL string-UNION proof encountered recursive filter ownership."})
	}
	w.filters[f] = true
	defer delete(w.filters, f)
	if f.op == "not" {
		return w.specialize(f.children[0], s, !negative, depth+1)
	}
	if f.op == "and" || f.op == "or" {
		op := f.op
		if negative {
			if op == "and" {
				op = "or"
			} else {
				op = "and"
			}
		}
		w.spend(len(f.children), 0)
		children := make([]*filter, 0, len(f.children))
		for _, child := range f.children {
			part := w.specialize(child, s, negative, depth+1)
			if part.op == "constant" {
				if op == "and" && part.value == "false" || op == "or" && part.value == "true" {
					return part
				}
				continue
			}
			children = append(children, part)
		}
		if len(children) == 0 {
			return splStringBoolean(op == "and")
		}
		if len(children) == 1 {
			return children[0]
		}
		return group(op, children...)
	}
	if f.op == "constant" {
		return splStringBoolean((f.value == "true") != negative)
	}
	fields, mask := nullFields(f), 0
	for i, name := range fields {
		if w.absent(s, name) {
			mask |= 1 << i
		}
	}
	if mask != 0 {
		return splStringBoolean(acceptsNull(f, "", mask, negative))
	}
	if f.op == "isnull" && s.present[f.field] {
		return splStringBoolean(negative)
	}
	copy := *f
	if negative {
		w.spend(1, 0)
		return group("not", &copy)
	}
	return &copy
}

func splStringBoolean(value bool) *filter {
	text := "false"
	if value {
		text = "true"
	}
	return &filter{op: "constant", kind: "bool", value: text}
}

func filterOwnedArity(f *filter) bool {
	if f == nil {
		return false
	}
	switch f.op {
	case "and", "or":
		return len(f.children) > 0
	case "not":
		return len(f.children) == 1
	}
	return len(f.children) == 0
}
