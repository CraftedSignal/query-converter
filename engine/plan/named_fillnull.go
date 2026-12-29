package plan

import "strings"

const WhatNamedFillnull = "fillnull-presence"

// NamedFillnullProof has no ambiguity result: unknown schema or value evidence
// does not prove that the whole source step lacks a target equivalent.
type NamedFillnullProof uint8

const (
	NamedFillnullUnknown NamedFillnullProof = iota
	NamedFillnullIdentity
	NamedFillnullCreated
)

func (proof NamedFillnullProof) Proved() bool {
	return proof == NamedFillnullIdentity || proof == NamedFillnullCreated
}

// namedFillnullCandidate keeps the ordinary String-fillnull command boundary
// until its complete step can be proved. Malformed candidates remain
// applicable here so LowerNamedFillnull can refuse them atomically.
func namedFillnullCandidate(value Expr) bool {
	call, ok := value.(*Call)
	if !ok || call.Native != "fillnull" || call.Lang != SPL || len(call.Args) < 2 {
		return false
	}
	fill, ok := call.Args[1].(*Lit)
	return ok && fill.Kind == String
}

// LowerNamedFillnull owns applicability and the complete named-step proof.
// Ordinary coalesce and wholly numeric/default-0 fallbacks remain outside this
// string-only owner. An applicable but unproved step returns no partial stage.
// All context, stage and source storage is borrowed read-only.
func LowerNamedFillnull(at PresenceContext, step *Extend) (owned *Extend, proof NamedFillnullProof, applicable bool) {
	if step == nil {
		return nil, NamedFillnullUnknown, false
	}
	for _, a := range step.Sets {
		if namedFillnullCandidate(a.Value) {
			applicable = true
		}
	}
	if !applicable {
		return nil, NamedFillnullUnknown, false
	}
	if !validPresence(at) || at.Before == len(at.Pipeline.Stages) || at.Pipeline.Stages[at.Before] != step || len(at.Visible) != 0 || step.Sequential {
		return nil, NamedFillnullUnknown, true
	}
	seen := map[string]bool{}
	created := make([]bool, len(step.Sets))
	rows, closedRows := namedFillnullRows(at)
	proof = NamedFillnullIdentity
	var fallback string
	for i, a := range step.Sets {
		call, ok := a.Value.(*Call)
		if !ok || call.Fn != FnCoalesce || call.Native != "fillnull" || call.Lang != SPL || len(call.Args) != 2 || a.Name == "" || strings.Contains(a.Name, "*") || seen[a.Name] {
			return nil, NamedFillnullUnknown, true
		}
		seen[a.Name] = true
		field, fieldOK := call.Args[0].(*Field)
		fill, fillOK := call.Args[1].(*Lit)
		if !fieldOK || field.Name != a.Name || !fillOK || fill.Kind != String || i > 0 && fill.Text != fallback {
			return nil, NamedFillnullUnknown, true
		}
		fallback = fill.Text
		literal, known := StringLiteralAt(at, field)
		if known && literal != "" {
			continue
		}
		if closedRows && rows.nonEmpty[a.Name] {
			continue
		}
		if closedRows && rows.creationValid && !rows.present[a.Name] && fill.Text != "" {
			created[i] = true
			proof = NamedFillnullCreated
			continue
		}
		return nil, NamedFillnullUnknown, true
	}
	out := MapStage(step, func(e Expr) Expr { return e }).(*Extend)
	for i := range out.Sets {
		call := out.Sets[i].Value.(*Call)
		if created[i] {
			out.Sets[i].Value = call.Args[1]
		} else {
			out.Sets[i].Value = call.Args[0]
		}
	}
	return out, proof, true
}

type namedFillnullRowsEvidence struct {
	present       map[string]bool
	nonEmpty      map[string]bool
	creationValid bool
}

// namedFillnullRows is the whole-step owner's bounded closed-row validator.
// Its existing nonempty-witness evidence retains the old identity boundary;
// creationValid is the narrower nonempty, named-schema profile for creation.
// Neither supplies general ValueFacts or schema evidence to other owners.
func namedFillnullRows(at PresenceContext) (namedFillnullRowsEvidence, bool) {
	if at.Before != 0 || len(at.Visible) != 0 || at.Pipeline.Source == nil {
		return namedFillnullRowsEvidence{}, false
	}
	source := at.Pipeline.Source
	if source.Kind != SourceRows || len(source.Names) == 0 {
		return namedFillnullRowsEvidence{}, false
	}
	evidence := namedFillnullRowsEvidence{present: make(map[string]bool, len(source.Names)), nonEmpty: make(map[string]bool, len(source.Names))}
	nonemptyNames := true
	for _, field := range source.Names {
		if field == "" {
			nonemptyNames = false
		}
		if evidence.present[field] {
			return namedFillnullRowsEvidence{}, false
		}
		evidence.present[field] = true
	}
	for _, row := range source.Rows {
		if len(row) != len(source.Names) {
			return namedFillnullRowsEvidence{}, false
		}
		for i, cell := range row {
			literal, ok := cell.(*Lit)
			if !ok || literal.Kind != String {
				return namedFillnullRowsEvidence{}, false
			}
			if literal.Text != "" {
				evidence.nonEmpty[source.Names[i]] = true
			}
		}
	}
	evidence.creationValid = nonemptyNames && len(source.Rows) > 0
	return evidence, true
}

// NormalizeNamedFillnull uses the same whole-step owner as the writer. Each
// proof sees the original pipeline, never earlier identities in the output
// copy. Every nested pipeline has its own context and owned copied storage.
func NormalizeNamedFillnull(q *Query) *Query {
	if q == nil {
		return nil
	}
	out := Copy(q)
	original, copied := Pipelines(q), Pipelines(out)
	for j, p := range original {
		for i, st := range p.Stages {
			step, ok := st.(*Extend)
			if !ok {
				continue
			}
			lowered, proof, applicable := LowerNamedFillnull(PresenceContext{Pipeline: p, Before: i}, step)
			if applicable && proof.Proved() {
				copied[j].Stages[i] = lowered
			}
		}
	}
	return out
}
