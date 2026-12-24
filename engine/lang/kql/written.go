package kql

// The sequence scan and the lookback are forms that only our writer makes.
// A reader that took their parts apart would have to check every argument of
// them, so it reads them only as a whole: it writes the step it read again
// and takes it only where the text at hand is, token by token, what the
// writer writes. Anything else is plain KQL.

import (
	"regexp"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// numbered are the names of the lookback block; the number in them counts the
// blocks of the whole query, which a pipeline read alone does not know.
var numbered = regexp.MustCompile(`^(` + lookSeq + `|` + lookLook + `|` + lookStream + `|` + lookRow + `|_dedup|` + lookOrd + `|` + lookItem + `|` + lookSide + `)[0-9]+`)

// isWritten reports whether parts is the text the writer writes for stage
// after the stages before.
func (p *parser) isWritten(stage plan.Stage, before []plan.Stage, parts [][2]int) bool {
	have := p.toks[parts[0][0]:parts[len(parts)-1][1]]
	// The writer writes a plan of KQL and one of another language apart.
	if p.sameTokens(have, p.spell(plan.KQL, "", before, stage)) {
		return true
	}
	return slices.ContainsFunc(eventTimeNames, func(name string) bool {
		return p.sameTokens(have, p.spell("", name, before, stage))
	})
}

// spell writes stage, a step of a plan of lang, with the writer.
func (p *parser) spell(lang, timeField string, before []plan.Stage, stage plan.Stage) []string {
	var lines []string
	q := &plan.Query{Lang: lang, Text: p.src, TimeField: timeField,
		Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: append(slices.Clone(before), stage)}}
	emit.WritePipe(emit.Dialect{
		Lang:        plan.KQL,
		Placeholder: placeholderName,
		Source: func(*plan.Source, *plan.Filter, *emit.Writer) (string, bool, *emit.Cannot) {
			return "source", false, nil
		},
		Step: func(group []plan.Stage, w *emit.Writer) (string, *emit.Cannot) {
			if group[0].Pos() == stage.Pos() {
				c := newSpeller(w)
				if out, no := c.stage(group[0]); no == nil && c.no == nil {
					lines = out
				}
			}
			return "step", nil
		},
	}, q)
	return lines
}

// sameTokens reports whether the lines, as steps of a pipeline, have the
// tokens of have. The numbers in the block's names may be any, one for all.
func (p *parser) sameTokens(have []token, lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	want := lexChunk(strings.Join(lines, lineBreak), 0).toks
	if len(want) != len(have) {
		return false
	}
	number := ""
	for i, t := range have {
		w := want[i]
		if t.kind != w.kind {
			return false
		}
		a, b := t.text, w.text
		if t.kind == tIdent && numbered.MatchString(a) && numbered.MatchString(b) {
			name := numbered.FindString(a)
			n := name[len(strings.TrimRight(name, "0123456789")):]
			if number == "" {
				number = n
			}
			if n != number {
				return false
			}
			a, b = numbered.ReplaceAllString(a, "$1"), numbered.ReplaceAllString(b, "$1")
		}
		if a != b {
			return false
		}
	}
	return true
}
