package plan

import "strings"

const WhatNamedFillnull = "fillnull-presence"

// NamedFillnullProof has no ambiguity result: unknown schema or value evidence
// does not prove that the whole source step lacks a target equivalent.
type NamedFillnullProof uint8

const (
	NamedFillnullUnknown NamedFillnullProof = iota
	NamedFillnullIdentity
)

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
		if !(known && literal != "") && !namedFillnullRows(at, a.Name) {
			return nil, NamedFillnullUnknown, true
		}
	}
	out := MapStage(step, func(e Expr) Expr { return e }).(*Extend)
	for i := range out.Sets {
		out.Sets[i].Value = out.Sets[i].Value.(*Call).Args[0]
	}
	return out, NamedFillnullIdentity, true
}

// namedFillnullRows proves only an immediately adjacent closed string event
// set, with a nonempty schema witness for the named column. It supplies no
// general ValueFacts or schema evidence to other owners.
func namedFillnullRows(at PresenceContext, name string) bool {
	if at.Before != 0 || len(at.Visible) != 0 || at.Pipeline.Source == nil {
		return false
	}
	source := at.Pipeline.Source
	if source.Kind != SourceRows {
		return false
	}
	column := -1
	seen := map[string]bool{}
	for i, field := range source.Names {
		if seen[field] {
			return false
		}
		seen[field] = true
		if field == name {
			column = i
		}
	}
	if column < 0 {
		return false
	}
	witness := false
	for _, row := range source.Rows {
		if len(row) != len(source.Names) {
			return false
		}
		for i, cell := range row {
			literal, ok := cell.(*Lit)
			if !ok || literal.Kind != String {
				return false
			}
			if i == column && literal.Text != "" {
				witness = true
			}
		}
	}
	return witness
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
			if applicable && proof == NamedFillnullIdentity {
				copied[j].Stages[i] = lowered
			}
		}
	}
	return out
}
