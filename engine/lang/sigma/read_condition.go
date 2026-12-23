package sigma

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type conditionState int

const (
	conditionRead conditionState = iota
	conditionUnfinished
	conditionUnreadable
)

const (
	whatNOf = "n-of"
	// whatUndefined: the condition names a selection the rule does not have.
	whatUndefined = "undefined-selection"
	// maxDepth bounds the nesting of a condition.
	maxDepth = 200
)

// conditions reads the condition, or a list of them as any of them. rest is
// the aggregation after "|".
func (d *detector) conditions(texts []string) (truth plan.Truth, rest string, state conditionState) {
	var items []plan.Truth
	for _, text := range texts {
		head, tail, piped := strings.Cut(text, "|")
		p := &conditionParser{d: d, words: words(head)}
		t := p.or(0)
		if p.state == conditionRead && p.at < len(p.words) {
			p.state = conditionUnreadable
		}
		if p.state == conditionRead && piped {
			switch {
			case strings.TrimSpace(tail) == "":
				p.state = conditionUnfinished
			case len(texts) > 1:
				p.state = conditionUnreadable
			default:
				rest = strings.TrimSpace(tail)
			}
		}
		if p.state != conditionRead {
			return truth, "", p.state
		}
		items = append(items, t)
	}
	return plan.TOr(items...), rest, conditionRead
}

// words splits a condition into parentheses and words.
func words(text string) []string {
	var out []string
	start := -1
	for i, r := range text {
		if unicode.IsSpace(r) || r == '(' || r == ')' {
			if start >= 0 {
				out, start = append(out, text[start:i]), -1
			}
			if r == '(' || r == ')' {
				out = append(out, string(r))
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, text[start:])
	}
	return out
}

type conditionParser struct {
	d     *detector
	words []string
	at    int
	state conditionState
}

func (p *conditionParser) is(word string) bool {
	return p.at < len(p.words) && strings.EqualFold(p.words[p.at], word)
}

func (p *conditionParser) or(depth int) plan.Truth {
	items := []plan.Truth{p.and(depth)}
	for p.state == conditionRead && p.is("or") {
		p.at++
		items = append(items, p.and(depth))
	}
	return plan.TOr(items...)
}

func (p *conditionParser) and(depth int) plan.Truth {
	items := []plan.Truth{p.not(depth)}
	for p.state == conditionRead && p.is("and") {
		p.at++
		items = append(items, p.not(depth))
	}
	return plan.TAnd(items...)
}

func (p *conditionParser) not(depth int) plan.Truth {
	if depth > maxDepth {
		p.state = conditionUnreadable
		return plan.Truth{}
	}
	if p.is("not") {
		p.at++
		return plan.TNot(p.not(depth + 1))
	}
	return p.atom(depth)
}

func (p *conditionParser) atom(depth int) plan.Truth {
	var none plan.Truth
	if p.at >= len(p.words) {
		p.state = conditionUnfinished
		return none
	}
	word := p.words[p.at]
	p.at++
	switch {
	case word == "(":
		t := p.or(depth + 1)
		if p.state == conditionRead {
			switch {
			case p.at >= len(p.words):
				p.state = conditionUnfinished
			case p.words[p.at] != ")":
				p.state = conditionUnreadable
			}
			p.at++
		}
		return t
	case word == ")" || strings.EqualFold(word, "and") || strings.EqualFold(word, "or"):
		p.state = conditionUnreadable
		return none
	case p.is("of"):
		return p.quantified(word)
	}
	if s := p.d.byName[word]; s != nil {
		return p.d.selected(s)
	}
	return p.keep(word, plan.Unreadable, undefined(word))
}

// undefined names what is wrong with a word of a condition that is not the
// name of a selection.
func undefined(word string) string {
	if selectionName.MatchString(word) {
		return whatUndefined
	}
	return keyCondition
}

var selectionName = regexp.MustCompile(`^[\pL\pN_.\-]+$`)

// quantified reads "<count> of <pattern>"; the count is the word before "of".
func (p *conditionParser) quantified(count string) plan.Truth {
	p.at++
	if p.at >= len(p.words) {
		p.state = conditionUnfinished
		return plan.Truth{}
	}
	pattern := p.words[p.at]
	p.at++
	text := count + " of " + pattern
	all := strings.EqualFold(count, "all")
	if n, err := strconv.Atoi(count); !all && !strings.EqualFold(count, "any") {
		if err != nil || n < 1 {
			p.state = conditionUnreadable
			return plan.Truth{}
		}
		if n > 1 {
			return p.atLeast(n, pattern, text)
		}
	}
	var items []plan.Truth
	for _, s := range p.d.matching(pattern) {
		items = append(items, p.d.selected(s))
	}
	switch {
	case len(items) == 0:
		return p.keep(text, plan.Unreadable, keyCondition)
	case all:
		return plan.TAnd(items...)
	}
	return plan.TOr(items...)
}

// maxCombinations bounds the expansion of "N of".
const maxCombinations = 20

// atLeast reads "N of" as any of the ways to have N of the named selections.
func (p *conditionParser) atLeast(n int, pattern, text string) plan.Truth {
	matching := p.d.matching(pattern)
	if combinations(len(matching), n) == 0 || combinations(len(matching), n) > maxCombinations {
		// The named selections count as used: they are in the text.
		for _, s := range matching {
			s.used = true
		}
		return p.keep(text, plan.NotMapped, whatNOf)
	}
	items := make([]plan.Truth, len(matching))
	for i, s := range matching {
		items[i] = p.d.selected(s)
	}
	var ways []plan.Truth
	var choose func(from int, chosen []plan.Truth)
	choose = func(from int, chosen []plan.Truth) {
		if len(chosen) == n {
			ways = append(ways, plan.TAnd(chosen...))
			return
		}
		for i := from; i <= len(items)-(n-len(chosen)); i++ {
			choose(i+1, append(chosen[:len(chosen):len(chosen)], items[i]))
		}
	}
	choose(0, nil)
	return plan.TOr(ways...)
}

// combinations is n over k, capped just above the limit.
func combinations(n, k int) int {
	if k < 0 || k > n {
		return 0
	}
	out := 1
	for i := 1; i <= min(k, n-k); i++ {
		out = out * (n - i + 1) / i
		if out > maxCombinations {
			return maxCombinations + 1
		}
	}
	return out
}

// keep holds a part of the condition as text.
func (p *conditionParser) keep(text string, reason plan.Reason, what string) plan.Truth {
	return plan.Known(&plan.OpaqueExpr{Lang: plan.Sigma, Text: text, Reason: reason, What: what})
}

// matching lists the selections a pattern names, in the order of the rule.
// "them" is all of them. Names that start with "_" need a pattern that does.
func (d *detector) matching(pattern string) []*selection {
	if pattern == "them" {
		pattern = "*"
	}
	var out []*selection
	for _, s := range d.selections {
		if strings.HasPrefix(s.name, "_") && !strings.HasPrefix(pattern, "_") {
			continue
		}
		if matches(pattern, s.name) {
			out = append(out, s)
		}
	}
	return out
}

// matches reports whether name matches a pattern in which "*" is any text.
func matches(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	name = name[len(parts[0]):]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(name, part)
		if i < 0 {
			return false
		}
		name = name[i+len(part):]
	}
	return strings.HasSuffix(name, parts[len(parts)-1])
}
