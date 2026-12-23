package converter

// A classic SPL EVAL pure-field copy of a proved absent input erases its
// destination, including an old destination value. Keep this source-only:
// KQL rejects missing column reads, and an unknown SPL column is not absent.
// https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.3/search-commands/eval
func lowerSPLMissingCopies(p parsedSource) parsedSource {
	if !p.complete || p.unsupported != "" || p.invalid != "" || p.selector.kind != "spl" {
		return p
	}
	work := splMissingCopyWork{remaining: limits.SemanticProofNodes, active: map[*queryStage]bool{}}
	lowered, _ := work.plan(p, 0)
	return lowered
}

type splMissingCopyWork struct {
	remaining int
	active    map[*queryStage]bool
}

func (w *splMissingCopyWork) spend(n int) {
	if n < 0 || n > w.remaining {
		panic(&conversionResourceError{"SPL missing-copy proof exceeded its bounded work budget."})
	}
	w.remaining -= n
}
func (w *splMissingCopyWork) missing(fields kqlScopeInventory, name string) bool {
	w.spend(1)
	if fields.closed && !fields.names[name] && !fields.absent[name] {
		w.spend(len(fields.suffixBases))
	}
	return fields.missing(name)
}
func (w *splMissingCopyWork) union(inputs []kqlScopeInventory) kqlScopeInventory {
	// SPL has no synthesized type-suffix columns. Merge actual source names and
	// explicit absence directly, rather than asking the KQL schema synthesizer
	// (which can discard an a_string absence before its flags are cleared).
	result := newKQLScopeInventory()
	result.closed = true
	candidates := map[string]bool{}
	for _, input := range inputs {
		w.spend(1 + len(input.names) + len(input.absent))
		result.closed = result.closed && input.closed
		for name := range input.names {
			result.names[name] = true
		}
		for name := range input.absent {
			candidates[name] = true
		}
	}
	for name := range candidates {
		absent := true
		for _, input := range inputs {
			w.spend(1)
			absent = absent && (input.absent[name] || input.closed && !input.names[name])
		}
		if absent {
			result.absent[name] = true
		}
	}
	return result
}
func (w *splMissingCopyWork) plan(p parsedSource, depth int) (parsedSource, kqlScopeInventory) {
	w.spend(1)
	if depth > 128 {
		panic(&conversionResourceError{"SPL absent-field proof exceeded its plan depth budget."})
	}
	fields := newKQLScopeInventory()
	if !p.complete || p.unsupported != "" || p.invalid != "" {
		return p, fields
	}
	if len(p.stages) > 0 {
		identity := &p.stages[0]
		if w.active[identity] {
			panic(&conversionResourceError{"SPL missing-copy proof encountered recursive plan ownership."})
		}
		w.active[identity] = true
		defer delete(w.active, identity)
	}
	w.spend(len(p.stages))
	stages := make([]queryStage, 0, len(p.stages))
	for _, original := range p.stages {
		w.spend(1)
		stage := original
		inputs := []kqlScopeInventory{fields}
		if len(stage.branches) > 0 {
			w.spend(len(stage.branches))
			stage.branches = make([]parsedSource, len(original.branches))
			for i, branch := range original.branches {
				var inventory kqlScopeInventory
				stage.branches[i], inventory = w.plan(branch, depth+1)
				if stage.branches[i].unsupported != "" {
					p.unsupported = stage.branches[i].unsupported
					return p, fields
				}
				inputs = append(inputs, inventory)
			}
		}
		switch stage.kind {
		case "assign":
			if stage.assignmentPolicy == assignmentSnapshot {
				for _, a := range stage.assignments {
					w.spend(1)
					if a.value != nil && a.value.kind == "field" && w.missing(fields, a.value.text) {
						p.unsupported = "A nullable/missing snapshot output needs an explicit target value profile."
						return p, fields
					}
				}
				for _, a := range stage.assignments {
					fields.write(a.field)
				}
				stages = append(stages, stage)
				continue
			}
			if len(stage.assignments) == 0 {
				stages = append(stages, stage)
				continue
			}
			for _, assignment := range stage.assignments {
				w.spend(1)
				if assignment.value != nil && assignment.value.kind == "field" && w.missing(fields, assignment.value.text) {
					stages = append(stages, queryStage{kind: "drop", fields: []string{assignment.field}, fieldAccesses: stage.fieldAccesses})
					fields.remove(assignment.field)
				} else {
					copy := stage
					copy.assignments = []fieldAssignment{assignment}
					stages = append(stages, copy)
					fields.write(assignment.field)
				}
			}
			continue
		case "drop":
			for _, name := range stage.fields {
				w.spend(1)
				fields.remove(name)
			}
		case "project", "aggregate":
			fields = newKQLScopeInventory()
			fields.closed = true
			for _, name := range stage.fields {
				w.spend(1)
				fields.write(name)
			}
			for _, aggregate := range stage.aggregates {
				w.spend(1)
				fields.write(aggregate.column)
			}
		case "rename":
			if stage.renamePolicy != "" {
				if stage.renamePolicy != renameSPLExact || len(stage.renameUnbound) != len(stage.assignments) {
					p.unsupported = "SPL RENAME has incomplete original pair ownership."
					return p, fields
				}
				w.spend(3 * len(stage.assignments))
				missing := make([]bool, len(stage.assignments))
				destinationMissing := make([]bool, len(stage.assignments))
				for i, a := range stage.assignments {
					if a.value == nil || a.value.kind != "field" || len(a.value.args) != 0 {
						p.unsupported = "SPL RENAME requires exact field copies."
						return p, fields
					}
					if a.field == a.value.text {
						continue
					}
					missing[i] = w.missing(fields, a.value.text)
					destinationMissing[i] = w.missing(fields, a.field)
					if stage.renameUnbound[i] && !stage.renameWholeSource && !missing[i] {
						p.unsupported = "An unbound SPL RENAME pair requires proved absence in its complete original input schema."
						return p, fields
					}

				}
				// Every RHS was checked against the same input snapshot. Admitted
				// pairs are disjoint, so these ordered deletions cannot erase another RHS.
				for i, a := range stage.assignments {
					if a.field == a.value.text {
						continue
					}
					if missing[i] {
						stages = append(stages, queryStage{kind: "drop", fields: []string{a.field}, fieldAccesses: stage.fieldAccesses})
						fields.remove(a.field)
						continue
					}
					if !destinationMissing[i] {
						stages = append(stages, queryStage{kind: "drop", fields: []string{a.field}, fieldAccesses: stage.fieldAccesses})
					}
					stages = append(stages, queryStage{kind: "rename", assignments: []fieldAssignment{a}, fieldAccesses: stage.fieldAccesses})
					fields.remove(a.value.text)
					fields.write(a.field)
				}
				continue
			}
			for _, assignment := range stage.assignments {
				w.spend(1)
				if assignment.value == nil || assignment.value.kind != "field" {
					fields = newKQLScopeInventory()
					break
				}
				fields.remove(assignment.value.text)
			}
			for _, assignment := range stage.assignments {
				w.spend(1)
				fields.write(assignment.field)
			}
		case "union", "append":
			fields = w.union(inputs)
		case "join":
			if len(inputs) == 2 {
				w.spend(len(inputs[0].names) + len(inputs[1].names) + len(stage.fields))
				fields = joinKQLScopeInventories(inputs[0], inputs[1], stage)
			} else {
				fields = newKQLScopeInventory()
			}
		case "filter", "sort", "limit":
		default:
			fields = newKQLScopeInventory()
		}
		stages = append(stages, stage)
	}
	p.stages = stages
	return p, fields
}
