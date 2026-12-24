package kql

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// sequence reads the steps that start parts as the sequence that was written
// as them, and returns how many it took. It returns nil where they are
// anything else.
func (p *parser) sequence(parts [][2]int, before []plan.Stage) (plan.Stage, int) {
	if len(parts) < 3 {
		return nil, 0
	}
	switch p.toks[parts[0][0]].text {
	case "where", "partition", "sort", "extend":
	default:
		return nil, 0
	}
	notes := len(p.r.q.Notes)
	var out *plan.Sequence
	n := 0
	if try(func() { out, n = p.readSequence(parts, before) }) != "" {
		p.r.q.Notes = p.r.q.Notes[:notes]
		return nil, 0
	}
	return out, n
}

// words reads the tokens of text, which are apart by spaces.
func (p *parser) words(text string) {
	for _, word := range strings.Fields(text) {
		if p.done() || p.next().text != word {
			p.fail()
		}
	}
}

func (p *parser) end1() {
	if !p.done() {
		p.fail()
	}
}

func (p *parser) readSequence(parts [][2]int, before []plan.Stage) (*plan.Sequence, int) {
	at := 0
	seg := func() *parser {
		if at >= len(parts) {
			p.fail()
		}
		at++
		return p.sub(parts[at-1][0], parts[at-1][1])
	}
	out := &plan.Sequence{Ordered: true}

	s := seg()
	// own holds the key fields of each step, where the steps have their own.
	var own [][]string
	perStep := false
	if s.is("extend") && s.peekAt(1).text == seqKey && s.peekAt(3).text == "set_union" || s.is("extend") && s.peekAt(1).text == seqKey && s.peekAt(3).text == "pack_array" {
		perStep = true
		s = seg() // mv-expand
		if s.word() != "mv-expand" {
			s.fail()
		}
		s.words(seqKey + " to typeof ( string )")
		s.end1()
		s = seg()
		s.words("where isnotempty ( " + seqKey + " )")
		s.end1()
		s = seg()
	} else if s.accept("where") {
		for {
			s.words("isnotempty (")
			out.By = append(out.By, s.name())
			s.words(")")
			if !s.accept("and") {
				break
			}
		}
		s.end1()
		s = seg()
	}
	key := ""
	if len(out.By) == 1 {
		key = out.By[0]
	}
	if perStep {
		key = seqKey
	} else if len(out.By) > 1 {
		key = seqKey
		s.words("extend " + seqKey + " = tostring ( pack_array (")
		for i, name := range out.By {
			if i > 0 {
				s.words(",")
			}
			if s.name() != name {
				s.fail()
			}
		}
		s.words(") )")
		s.end1()
		s = seg()
	}

	var sorted, scan *parser
	if key == "" {
		sorted, scan = s, seg()
	} else {
		s.words("partition hint . strategy = native by")
		if s.name() != key {
			s.fail()
		}
		inner := s.group()
		s.end1()
		halves := inner.split(inner.pos, inner.end, "|")
		if len(halves) != 2 {
			s.fail()
		}
		sorted, scan = inner.sub(halves[0][0], halves[0][1]), inner.sub(halves[1][0], halves[1][1])
	}
	sorted.words("sort by")
	when := sorted.name()
	if when == plan.TimeName {
		when = ""
	}
	sorted.words("asc")
	sorted.end1()
	if when != "" && !slices.Contains(eventTimeNames, when) {
		sorted.fail()
	}

	scan.words("scan with_match_id = " + seqID + " declare ( " + seqStep + " : long ) with")
	body := scan.group()
	scan.end1()
	for _, part := range body.split(body.pos, body.end, ";") {
		rule := body.sub(part[0], part[1])
		if rule.done() {
			continue
		}
		count := 1
		for _, step := range out.Steps {
			count += runsOf(step)
		}
		rule.words("step")
		name := rule.name()
		base, again := strings.CutSuffix(name, seqRun)
		if base != seqPrefix+strconv.Itoa(count) || again && len(out.Steps) == 0 {
			rule.fail()
		}
		rule.words(":")
		arrow := rule.find(rule.pos, rule.end, "=>")
		tail := rule.sub(arrow, rule.end)
		tail.words("=> " + seqStep + " = " + strconv.Itoa(count))
		tail.end1()
		end := arrow
		if perStep {
			// "and seq_key == <the key of the step>"
			at := -1
			for i := rule.pos; i+1 < arrow; i++ {
				if rule.toks[i].text == seqKey && rule.toks[i+1].text == "==" {
					at = i
				}
			}
			if at <= rule.pos || rule.toks[at-1].text != "and" {
				rule.fail()
			}
			value := rule.sub(at+2, arrow)
			fields := value.keyFields()
			if !again {
				own = append(own, fields)
			}
			end = at - 1
		}
		if count > 1 {
			// "and T - s1.T <= span" bounds the step.
			before := end
			from := before - 8
			var span *plan.Lit
			if from > rule.pos && rule.toks[from].text == "and" && rule.toks[from+2].text == "-" && rule.toks[from+3].text == seqPrefix+"1" {
				test := rule.sub(from+1, before)
				test.pos = from + 6
				test.words("<=")
				lit, ok := test.expr().value().(*plan.Lit)
				test.end1()
				if ok && lit.Kind == plan.Duration {
					span, end = lit, from
				}
			}
			if count > 2 && (span == nil) != (out.MaxSpan == nil) || span != nil && out.MaxSpan != nil && span.Text != out.MaxSpan.Text {
				rule.fail()
			}
			out.MaxSpan = span
		}
		cond := rule.sub(rule.pos, end)
		test := withoutTrue(cond.conjuncts())
		cond.end1()
		if test == nil {
			rule.fail()
		}
		if !again {
			out.Steps = append(out.Steps, plan.SeqStep{Span: p.span(part[0], part[1]), Cond: test})
			continue
		}
		last := &out.Steps[len(out.Steps)-1]
		if plan.DumpExpr(last.Cond) != plan.DumpExpr(test) {
			rule.fail()
		}
		last.Runs = strconv.Itoa(runsOf(*last) + 1)
	}
	total := 0
	for _, step := range out.Steps {
		total += runsOf(step)
	}
	if total < 2 {
		scan.fail()
	}

	if perStep {
		// The fields that start every key, one of each step left over, are
		// shared.
		shared := 0
		for len(own) > 0 {
			same := true
			for _, fields := range own {
				same = same && shared+1 < len(fields) && fields[shared] == own[0][shared]
			}
			if !same {
				break
			}
			shared++
		}
		out.By = append(out.By, own[0][:shared]...)
		for i := range out.Steps {
			out.Steps[i].By = own[i][shared:]
		}
	}

	s = seg()
	s.words("summarize " + seqStep + " = max ( " + seqStep + " ) , " + seqEvents + " = make_list ( pack_all ( ) ) by")
	if key != "" {
		if s.name() != key {
			s.fail()
		}
		s.words(",")
	}
	s.words(seqID)
	s.end1()
	s = seg()
	s.words("where " + seqStep + " == " + strconv.Itoa(total))
	s.end1()
	out.Span = p.span(parts[0][0], parts[at-1][1])
	if !p.isWritten(out, before, parts[:at]) {
		p.fail()
	}
	return out, at
}

// keyFields reads the fields of the key of a step (keyValue).
func (p *parser) keyFields() []string {
	var out []string
	if p.accept("tostring") {
		inner := p.group()
		out = []string{inner.name()}
		inner.end1()
		p.end1()
		return out
	}
	p.words("iff")
	inner := p.group()
	from := inner.pos
	for from < inner.end && inner.toks[from].text != "pack_array" {
		from++
	}
	if from >= inner.end {
		p.fail()
	}
	inner.pos = from + 1
	names := inner.group()
	for !names.done() {
		out = append(out, names.name())
		names.accept(",")
	}
	if len(out) < 2 {
		p.fail()
	}
	return out
}

func runsOf(step plan.SeqStep) int {
	if n, err := strconv.Atoi(step.Runs); err == nil {
		return n
	}
	return 1
}
