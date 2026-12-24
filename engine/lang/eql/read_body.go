package eql

import (
	"slices"
	"strconv"
	"strings"

	eqlparser "github.com/craftedsignal/eql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// categoryField is the field that "<category> where" tests.
const categoryField = "event.category"

// body reads the event query, sequence, sample or join before the first pipe.
func (r *reader) body(toks []token) {
	if len(toks) == 0 {
		return
	}
	at := span(toks)
	if len(toks) == 1 || !word(toks[1], "where") {
		switch kind := strings.ToLower(toks[0].text); kind {
		case "sequence", "sample", "join":
			// The body starts at the first token.
			r.add(r.sequence(kind, len(toks)))
			return
		}
	}
	cond, ok := r.eventQuery(toks)
	if !ok {
		cond, ok = r.bare(toks)
	}
	if !ok {
		r.add(r.opaque(at, plan.Unreadable, ""))
		return
	}
	r.add(&plan.Filter{Span: at, Cond: plan.Simplify(cond)})
}

// eventQuery reads "<category> where <condition>" and "any where <condition>".
func (r *reader) eventQuery(toks []token) (plan.Expr, bool) {
	if len(toks) < 3 || !word(toks[1], "where") {
		return nil, false
	}
	first := toks[0]
	category := ""
	switch {
	case first.text == "any":
		return r.condition(toks[2:], 0).T, true
	case first.kind == tWord && !strings.HasSuffix(first.text, "~"):
		category = first.text
	case first.kind == tString || first.kind == tBacktick:
		parsed, err := eqlparser.ParseExpression(first.text)
		if err != nil {
			return nil, false
		}
		switch x := parsed.(type) {
		case *eqlparser.Literal:
			category = x.Value
		case *eqlparser.Field:
			category = x.Name()
		}
	default:
		return nil, false
	}
	at := span(toks[:1])
	test := &plan.Cmp{Span: at, Op: plan.Eq, L: plan.F(categoryField), R: &plan.Lit{Span: at, Kind: plan.String, Text: category}}
	cond := r.condition(toks[2:], 0).T
	if lit, ok := cond.(*plan.Lit); ok && lit.Kind == plan.Bool && lit.Text == "true" {
		return test, true
	}
	return &plan.And{Span: span(toks), Items: plan.AndOf(test, cond).(*plan.And).Items}, true
}

// bare reads a stored condition without "category where". Only text that is a
// test as a whole counts; anything else is not a query.
func (r *reader) bare(toks []token) (plan.Expr, bool) {
	node, ok := r.attach(toks)
	if !ok || !isTest(node) {
		return nil, false
	}
	return r.test(node).T, true
}

// sequence reads sequence, sample and join from toks[:end]. A shape it cannot follow stays
// text as a whole.
func (r *reader) sequence(kind string, end int) plan.Stage {
	p := &sequenceParser{reader: r, kind: kind, i: 1, end: end}
	at := span(r.toks[:end])
	stage := &plan.Sequence{Span: at, Ordered: kind == "sequence"}
	p.read(stage)
	if p.failed != "" {
		return r.opaque(at, p.failed, kind)
	}
	return stage
}

type sequenceParser struct {
	*reader
	kind   string
	i, end int
	// failed is why the stage cannot be used.
	failed plan.Reason
	// optional are the keys written with "?".
	optional map[string]bool
}

func (p *sequenceParser) fail(reason plan.Reason) {
	if p.failed == "" {
		p.failed = reason
	}
	p.i = p.end
}

func (p *sequenceParser) is(keyword string) bool {
	return p.i < p.end && word(p.toks[p.i], keyword)
}

func (p *sequenceParser) accept(text string) bool {
	if p.i < p.end && strings.EqualFold(p.toks[p.i].text, text) {
		p.i++
		return true
	}
	p.fail(plan.Unreadable)
	return false
}

func (p *sequenceParser) read(s *plan.Sequence) {
	for p.i < p.end {
		switch {
		case p.is("by") && s.By == nil:
			s.By = p.keys()
		case p.is("with") && s.MaxSpan == nil && p.kind == "sequence":
			s.MaxSpan = p.maxSpan()
		default:
			goto steps
		}
	}
steps:
	for p.i < p.end && (p.toks[p.i].text == "[" || p.toks[p.i].text == "![") {
		s.Steps = append(s.Steps, p.step())
	}
	if p.is("until") && p.kind != "sample" {
		p.i++
		if p.i < p.end && (p.toks[p.i].text == "[" || p.toks[p.i].text == "![") {
			until := p.step()
			s.Until = &until
		} else {
			p.fail(plan.Unreadable)
		}
	}
	if p.i != p.end || len(s.Steps) == 0 {
		p.fail(plan.Unreadable)
	}
	if p.failed != "" {
		return
	}
	// "?key" also joins the events without the key. The plan has no word for
	// that, so it is only read where no such event can match.
	steps := s.Steps
	if s.Until != nil {
		steps = append(steps[:len(steps):len(steps)], *s.Until)
	}
	for _, step := range steps {
		for _, key := range append(s.By[:len(s.By):len(s.By)], step.By...) {
			if p.optional[key] && !requires(step.Cond, key) {
				p.fail(plan.NotMapped)
				return
			}
		}
	}
	shareKeys(s)
}

// requires reports whether only an event with the field can satisfy cond.
func requires(cond plan.Expr, field string) bool {
	return plan.Present([]plan.Stage{&plan.Filter{Cond: cond}}, 1, field)
}

// shareKeys moves a key that every step names in the same place to the
// sequence: "sequence by f" and "by f" on every step are the same query.
func shareKeys(s *plan.Sequence) {
	steps := make([]*plan.SeqStep, 0, len(s.Steps)+1)
	for i := range s.Steps {
		steps = append(steps, &s.Steps[i])
	}
	if s.Until != nil {
		steps = append(steps, s.Until)
	}
	width := len(steps[0].By)
	for _, step := range steps {
		if len(step.By) != width {
			return
		}
	}
	own := make([][]string, len(steps))
	for at := 0; at < width; at++ {
		name, shared := steps[0].By[at], true
		for _, step := range steps {
			shared = shared && step.By[at] == name
		}
		if shared {
			// Joining on one field twice is joining on it once.
			if !slices.Contains(s.By, name) {
				s.By = append(s.By, name)
			}
			continue
		}
		for i, step := range steps {
			own[i] = append(own[i], step.By[at])
		}
	}
	for i, step := range steps {
		step.By = own[i]
	}
}

// keys reads "by a, b". The plan names join keys as plain fields.
func (p *sequenceParser) keys() []string {
	p.i++ // by
	var out []string
	for {
		from := p.i
		for p.i < p.end {
			t := p.toks[p.i]
			// "[0]" is an array index of the key, any other "[" opens a step.
			if t.text == "[" && p.i > from && p.i+2 < p.end && p.toks[p.i+1].kind == tNumber && p.toks[p.i+2].text == "]" {
				p.i += 3
				continue
			}
			if t.text == "," || t.text == "[" || t.text == "![" || word(t, "with") || word(t, "until") {
				break
			}
			p.i++
		}
		if from == p.i {
			p.fail(plan.Unreadable)
			return out
		}
		parsed, err := eqlparser.ParseExpression(p.slice(span(p.toks[from:p.i])))
		field, ok := parsed.(*eqlparser.Field)
		switch {
		case err != nil:
			p.fail(plan.Unreadable)
		case !ok:
			// A computed key.
			p.failed = plan.NotMapped
		default:
			out = append(out, field.Name())
			if field.Optional {
				if p.optional == nil {
					p.optional = map[string]bool{}
				}
				p.optional[field.Name()] = true
			}
		}
		if p.i >= p.end || p.toks[p.i].text != "," {
			return out
		}
		p.i++
	}
}

var modernUnits = set("ms", "s", "m", "h", "d")

// unitMillis are the lengths of the short units a legacy spelling can mean.
var unitMillis = map[int64]string{1000: "s", 60_000: "m", 3_600_000: "h", 86_400_000: "d"}

// canonicalSpan writes a legacy spelling ("2minutes") with the short unit, or
// as the same duration in milliseconds when the number is not a whole one.
func canonicalSpan(number, unit string, millis int64) string {
	one, ok := eqlparser.MaxSpanDuration("1" + unit)
	if short := unitMillis[one]; ok && short != "" && !strings.ContainsAny(number, ".eE") {
		return number + short
	}
	return strconv.FormatInt(millis, 10) + "ms"
}

// maxSpan reads "with maxspan=<number><unit>".
func (p *sequenceParser) maxSpan() *plan.Lit {
	p.i++ // with
	if !p.accept("maxspan") || !p.accept("=") || p.i+1 >= p.end {
		p.fail(plan.Unreadable)
		return nil
	}
	number, unit := p.toks[p.i], p.toks[p.i+1]
	p.i += 2
	millis, ok := eqlparser.MaxSpanDuration(number.text + unit.text)
	if number.kind != tNumber || unit.kind != tWord || !ok {
		p.fail(plan.Unreadable)
		return nil
	}
	text := number.text + unit.text
	if !modernUnits[unit.text] {
		text = canonicalSpan(number.text, unit.text, millis)
	}
	return &plan.Lit{Span: plan.Span{Start: number.start, End: unit.end}, Kind: plan.Duration, Text: text}
}

// step reads "[ ... ]" or "![ ... ]" with its "by" and "with runs=".
func (p *sequenceParser) step() plan.SeqStep {
	from := p.i
	st := plan.SeqStep{Missing: p.toks[from].text == "!["}
	end := p.close[from]
	if end < 0 || end >= p.end || end == from+1 || (st.Missing && p.kind != "sequence") {
		p.fail(plan.Unreadable)
		return st
	}
	inner := p.toks[from+1 : end]
	cond, ok := p.eventQuery(inner)
	if !ok {
		cond = p.opaqueTruth(span(inner), plan.Unreadable, "").T
	}
	st.Cond = plan.Simplify(cond)
	p.i = end + 1
	if p.is("by") {
		st.By = p.keys()
	}
	if p.is("with") {
		p.i++
		if p.kind != "sequence" || !p.accept("runs") || !p.accept("=") || p.i >= p.end {
			p.fail(plan.Unreadable)
			return st
		}
		runs, err := strconv.Atoi(p.toks[p.i].text)
		if err != nil || runs < 1 {
			p.fail(plan.Unreadable)
			return st
		}
		if runs > 1 {
			st.Runs = p.toks[p.i].text
		}
		p.i++
	}
	if p.i > from && p.i <= p.end {
		st.Span = span(p.toks[from:p.i])
	}
	return st
}
