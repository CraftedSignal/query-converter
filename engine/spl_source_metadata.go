package converter

import "strings"

// Intrinsic SPL metadata belongs to the source dataset, rather than to the
// mapped target table. Materialize only source values that a represented stage
// reads. In particular, an overwrite/drop is not a request for the old value.
func lowerSPLSourceMetadata(p parsedSource) parsedSource {
	if !p.complete || p.resource || p.invalid != "" || p.unsupported != "" || p.selector.kind != "spl" {
		return p
	}
	w := splMetadataWork{remaining: limits.SemanticProofNodes, text: MaxSourceBytes, active: map[*queryStage]bool{}, scalarActive: map[*scalarExpr]bool{}, filterActive: map[*filter]bool{}}
	proof := w.needs(p, 0, 0)
	if proof.sourceRead == 0 {
		return p
	}
	if proof.join {
		p.unsupported = "Intrinsic SPL metadata across a join requires an explicit source/output metadata mapping profile."
		return p
	}
	return w.lower(p, proof, 0)
}

type splMetadataMask uint8

const (
	splIndexMetadata splMetadataMask = 1 << iota
	splSourcetypeMetadata
)

func splMetadataField(name string) splMetadataMask {
	switch name {
	case "index":
		return splIndexMetadata
	case "sourcetype":
		return splSourcetypeMetadata
	}
	return 0
}

type splMetadataProof struct {
	input, read, sourceRead splMetadataMask
	join                    bool
	branches                [][]splMetadataProof
}

type splMetadataWork struct {
	remaining, text int
	active          map[*queryStage]bool
	scalarActive    map[*scalarExpr]bool
	filterActive    map[*filter]bool
}

func (w *splMetadataWork) spend(nodes, bytes int) {
	if nodes < 0 || nodes > w.remaining || bytes < 0 || bytes > w.text {
		panic(&conversionResourceError{"SPL source metadata proof exceeded its bounded node/text budget."})
	}
	w.remaining -= nodes
	w.text -= bytes
}

func (w *splMetadataWork) scalarReads(x *scalarExpr, depth int) splMetadataMask {
	if !scalarOwnedArity(x) {
		panic(&conversionResourceError{"SPL source metadata proof encountered incomplete scalar ownership."})
	}
	w.spend(1+len(x.args), len(x.text))
	if depth > 128 || w.scalarActive[x] {
		panic(&conversionResourceError{"SPL source metadata proof encountered recursive scalar ownership."})
	}
	w.scalarActive[x] = true
	defer delete(w.scalarActive, x)
	read := splMetadataMask(0)
	if x.kind == "field" {
		read = splMetadataField(x.text)
	}
	for _, arg := range x.args {
		read |= w.scalarReads(arg, depth+1)
	}
	return read
}

func (w *splMetadataWork) filterReads(f *filter, depth int) splMetadataMask {
	if !filterOwnedArity(f) {
		panic(&conversionResourceError{"SPL source metadata proof encountered incomplete predicate ownership."})
	}
	w.spend(1+len(f.children)+len(f.items), len(f.field)+len(f.value))
	if depth > 128 || w.filterActive[f] {
		panic(&conversionResourceError{"SPL source metadata proof encountered recursive predicate ownership."})
	}
	w.filterActive[f] = true
	defer delete(w.filterActive, f)
	read := splMetadataField(f.field)
	if f.kind == "field" {
		read |= splMetadataField(f.value)
	}
	for _, item := range f.items {
		w.spend(1, len(item.text))
		if item.kind == "field" {
			read |= splMetadataField(item.text)
		}
	}
	for _, child := range f.children {
		read |= w.filterReads(child, depth+1)
	}
	return read
}

// Work backwards only for the two intrinsic names. This sends a downstream
// read into every independent UNION input, while writes and closed schemas
// prevent it reaching a source whose original value is no longer available.
func (w *splMetadataWork) needs(p parsedSource, demand splMetadataMask, depth int) splMetadataProof {
	w.spend(1, len(p.selector.name))
	if depth > 128 {
		panic(&conversionResourceError{"SPL source metadata proof exceeded its plan depth budget."})
	}
	if len(p.stages) != 0 {
		identity := &p.stages[0]
		if w.active[identity] {
			panic(&conversionResourceError{"SPL source metadata proof encountered recursive plan ownership."})
		}
		w.active[identity] = true
		defer delete(w.active, identity)
	}
	w.spend(len(p.stages), 0)
	proof := splMetadataProof{branches: make([][]splMetadataProof, len(p.stages))}
	for i := len(p.stages) - 1; i >= 0; i-- {
		stage := p.stages[i]
		read := splMetadataMask(0)
		switch stage.kind {
		case "assign":
			if stage.assignmentPolicy == assignmentSnapshot {
				for _, a := range stage.assignments {
					w.spend(1, len(a.field))
					demand &^= splMetadataField(a.field)
				}
				for _, a := range stage.assignments {
					read |= w.scalarReads(a.value, 0)
				}
				demand |= read
				break
			}
			for j := len(stage.assignments) - 1; j >= 0; j-- {
				a := stage.assignments[j]
				w.spend(1, len(a.field))
				demand &^= splMetadataField(a.field)
				rhs := w.scalarReads(a.value, 0)
				read |= rhs
				demand |= rhs
			}
		case "rename":
			for _, a := range stage.assignments {
				w.spend(1, len(a.field))
				demand &^= splMetadataField(a.field)
				if a.value != nil {
					demand &^= splMetadataField(a.value.text)
				}
				read |= w.scalarReads(a.value, 0)
			}
			demand |= read
		case "drop":
			for _, field := range stage.fields {
				w.spend(1, len(field))
				demand &^= splMetadataField(field)
			}
		case "project", "aggregate":
			demand = 0
			for _, field := range stage.fields {
				w.spend(1, len(field))
				read |= splMetadataField(field)
			}
			for _, aggregate := range stage.aggregates {
				w.spend(1, len(aggregate.field)+len(aggregate.column))
				read |= splMetadataField(aggregate.field)
			}
			demand |= read
		case "filter":
			read = w.filterReads(stage.expression, 0)
			demand |= read
		case "sort":
			for _, key := range stage.sorting {
				w.spend(1, len(key.field))
				read |= splMetadataField(key.field)
			}
			demand |= read
		case "union", "append", "join":
			proof.join = proof.join || stage.kind == "join"
			w.spend(len(stage.branches), 0)
			proof.branches[i] = make([]splMetadataProof, len(stage.branches))
			for j, branch := range stage.branches {
				child := w.needs(branch, demand, depth+1)
				proof.branches[i][j] = child
				proof.read |= child.read
				proof.sourceRead |= child.sourceRead
				proof.join = proof.join || child.join
			}
		}
		proof.read |= read
	}
	proof.input = demand
	proof.sourceRead |= demand
	return proof
}

type splMetadataTypes struct {
	fields map[string]scalarType
	closed bool
}

func (w *splMetadataWork) lower(p parsedSource, proof splMetadataProof, depth int) parsedSource {
	w.spend(1, 0)
	if !p.complete || p.resource || p.invalid != "" || p.unsupported != "" || p.selector.kind != "spl" {
		p.unsupported = "Intrinsic SPL metadata requires complete, source-owned input pipelines."
		return p
	}
	if proof.input&splSourcetypeMetadata != 0 {
		p.unsupported = "Intrinsic SPL sourcetype requires an explicit source metadata mapping profile; the index name does not prove its value."
		return p
	}
	if proof.input&splIndexMetadata != 0 && len(p.selector.names) > 1 {
		// Initial SEARCH selection is a set of physical sources; ordinary UNION
		// stages below remain bags. Split only this selector, before common work.
		w.spend(len(p.selector.names), 0)
		names := distinctSPLSourceNames(p.selector.names)
		for _, name := range names {
			w.spend(0, len(name))
			if !literalIndexName.MatchString(name) {
				p.unsupported = "Intrinsic SPL index requires an explicit literal physical index mapping profile."
				return p
			}
		}
		p.selector.names, p.selector.name, p.selector.mapped = nil, names[0], nil
		branches := make([]parsedSource, len(names)-1)
		for i, name := range names[1:] {
			w.spend(2, len(name))
			branches[i] = parsedSource{complete: true, selector: selector{kind: "spl", name: name}, stages: []queryStage{splIndexValueStage(name)}}
		}
		if len(branches) != 0 {
			p.stages = append([]queryStage{{kind: "union", branches: branches}}, p.stages...)
			proof.branches = append([][]splMetadataProof{nil}, proof.branches...)
		}
	}
	w.spend(len(p.stages), 0)
	stages := make([]queryStage, 0, len(p.stages)+1)
	types := splMetadataTypes{fields: map[string]scalarType{}}
	if proof.input&splIndexMetadata != 0 {
		if !literalIndexName.MatchString(p.selector.name) {
			p.unsupported = "Intrinsic SPL index requires an explicit literal physical index mapping profile; implicit search context does not identify it."
			return p
		}
		w.spend(2, len(p.selector.name))
		stages = append(stages, splIndexValueStage(p.selector.name))
		types.fields["index"] = scalarType{kind: "string"}
	}
	for i, original := range p.stages {
		stage := original
		inputs := []splMetadataTypes{types}
		if len(stage.branches) != 0 {
			w.spend(len(stage.branches), 0)
			stage.branches = make([]parsedSource, len(original.branches))
			for j, branch := range original.branches {
				if i < len(proof.branches) && j < len(proof.branches[i]) {
					stage.branches[j] = w.lower(branch, proof.branches[i][j], depth+1)
				} else {
					// These are the new selector-only branches above; their one
					// explicit literal assignment is already fully typed.
					stage.branches[j] = branch
				}
				if stage.branches[j].unsupported != "" {
					p.unsupported = stage.branches[j].unsupported
				}
				inputs = append(inputs, w.outputTypes(stage.branches[j]))
			}
		}
		switch stage.kind {
		case "assign", "rename":
			stage.assignments = make([]fieldAssignment, len(original.assignments))
			for j, a := range original.assignments {
				w.spend(1, len(a.field))
				value := reinferSPLSourceScalar(a.value, types.fields, types.closed, w.spend)
				if value == nil {
					p.unsupported = "Intrinsic SPL metadata requires a complete typed assignment expression."
					return p
				}
				stage.assignments[j] = fieldAssignment{field: a.field, value: value}
				if stage.kind == "assign" && stage.assignmentPolicy != assignmentSnapshot {
					types.fields[a.field] = value.valueType
				}
			}
			if stage.kind == "assign" && stage.assignmentPolicy == assignmentSnapshot {
				for _, a := range stage.assignments {
					types.fields[a.field] = a.value.valueType
				}
			}
			if stage.kind == "rename" {
				for _, a := range stage.assignments {
					if a.value != nil {
						types.fields[a.value.text] = scalarType{nullable: true}
					}
				}
				for _, a := range stage.assignments {
					types.fields[a.field] = a.value.valueType
				}
			}
		case "drop":
			for _, field := range stage.fields {
				types.fields[field] = scalarType{nullable: true}
			}
		case "project", "aggregate":
			next := splMetadataTypes{fields: map[string]scalarType{}, closed: true}
			for _, field := range stage.fields {
				if fact, ok := types.fields[field]; ok {
					next.fields[field] = fact
				}
			}
			for _, a := range stage.aggregates {
				next.fields[a.column] = splMetadataAggregateType(a, types, len(stage.fields) > 0)
			}
			types = next
		case "union", "append":
			types = w.mergeTypes(inputs)
		}
		stages = append(stages, stage)
	}
	p.stages = stages
	return p
}

func splIndexValueStage(name string) queryStage {
	return queryStage{kind: "assign", assignments: []fieldAssignment{{field: "index", value: &scalarExpr{kind: "string", text: strings.ToLower(name), valueType: scalarType{kind: "string"}, language: "spl"}}}}
}

// Type inventories are detached. Only unanimous non-null facts can prove a
// later string computation safe; an absent/unknown branch must clear that fact.
func (w *splMetadataWork) mergeTypes(inputs []splMetadataTypes) splMetadataTypes {
	result := splMetadataTypes{fields: map[string]scalarType{}, closed: true}
	for _, input := range inputs {
		result.closed = result.closed && input.closed
		for name := range input.fields {
			w.spend(1, len(name))
			result.fields[name] = scalarType{nullable: true}
		}
	}
	for name := range result.fields {
		fact := inputs[0].fields[name]
		for _, input := range inputs {
			w.spend(1, 0)
			other, exists := input.fields[name]
			if !exists || fact.kind != other.kind {
				fact.kind = ""
			}
			fact.nullable = fact.nullable || !exists || other.nullable
		}
		result.fields[name] = fact
	}
	return result
}

func (w *splMetadataWork) outputTypes(p parsedSource) splMetadataTypes {
	// This read-only summary walks already re-inferred stages. Source metadata
	// is an ordinary literal binding by this point, rather than an input guess.
	types := splMetadataTypes{fields: map[string]scalarType{}}
	for _, stage := range p.stages {
		w.spend(1, 0)
		switch stage.kind {
		case "assign":
			for _, a := range stage.assignments {
				w.spend(1, len(a.field))
				types.fields[a.field] = a.value.valueType
			}
		case "rename":
			for _, a := range stage.assignments {
				w.spend(1, len(a.field))
				types.fields[a.value.text] = scalarType{nullable: true}
			}
			for _, a := range stage.assignments {
				types.fields[a.field] = a.value.valueType
			}
		case "drop":
			for _, field := range stage.fields {
				w.spend(1, len(field))
				types.fields[field] = scalarType{nullable: true}
			}
		case "project", "aggregate":
			next := splMetadataTypes{fields: map[string]scalarType{}, closed: true}
			for _, field := range stage.fields {
				w.spend(1, len(field))
				next.fields[field] = types.fields[field]
			}
			for _, a := range stage.aggregates {
				w.spend(1, len(a.column))
				next.fields[a.column] = splMetadataAggregateType(a, types, len(stage.fields) > 0)
			}
			types = next
		case "union", "append":
			inputs := []splMetadataTypes{types}
			for _, branch := range stage.branches {
				inputs = append(inputs, w.outputTypes(branch))
			}
			types = w.mergeTypes(inputs)
		}
	}
	return types
}

func splMetadataAggregateType(a aggregateTerm, input splMetadataTypes, grouped bool) scalarType {
	if a.function == "count" {
		return scalarType{kind: "number"}
	}
	if a.function == "min" || a.function == "max" {
		fact, ok := input.fields[a.field]
		if !ok {
			return scalarType{nullable: true}
		}
		fact.nullable = fact.nullable || !grouped
		return fact
	}
	return scalarType{kind: "number", nullable: true}
}
