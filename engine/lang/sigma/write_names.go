package sigma

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// originalName is a search identifier of the rule the plan was read from.
type originalName struct {
	name string
	span plan.Span
}

var usableName = regexp.MustCompile(`^[\pL\pN_.\-]+$`)

// originalNames lists the selections of the first rule of a text.
func originalNames(text string) []originalName {
	nodes, ok := decode(text)
	if !ok {
		return nil
	}
	s := newSource(text, nodes)
	var out []originalName
	for _, d := range s.documents(nodes) {
		detection := d.find(keyDetection)
		if detection == nil {
			continue
		}
		m := resolve(detection.value)
		for _, e := range s.entries(m, detection.span) {
			switch strings.ToLower(e.name) {
			case keyCondition, keyTimeframe, "and", "or", "not", "of", "them", "all", "any":
				continue
			}
			if usableName.MatchString(e.name) {
				out = append(out, originalName{e.name, e.span})
			}
		}
		break
	}
	return out
}

// originalFor returns the name of the selection all tests of sel came from.
func originalFor(sel *node, originals []originalName) string {
	for _, o := range originals {
		found, all := false, true
		for _, e := range sel.entries {
			for _, span := range e.spans {
				if !span.Empty() {
					found = true
					all = all && span.Start >= o.span.Start && span.End <= o.span.End
				}
			}
		}
		if found && all {
			return o.name
		}
	}
	return ""
}

// The base names of selections.
const (
	nameSelection = "selection"
	nameFilter    = "filter"
	nameKeywords  = "keywords"
)

// nameSelections names the selections of a condition and returns each once,
// in order of appearance. Equal selections share a name. A selection that
// only stands under "not" is a filter.
func nameSelections(tree *node, originals []originalName, reserved map[string]bool) []*node {
	var leaves []*node
	positive := map[string]bool{}
	body := func(n *node) string {
		var b strings.Builder
		writeSelection(&b, &node{entries: n.entries}, "")
		return b.String()
	}
	var walk func(n *node, negated bool)
	walk = func(n *node, negated bool) {
		if n.op == "" {
			leaves = append(leaves, n)
			if !negated {
				positive[body(n)] = true
			}
			return
		}
		for _, kid := range n.kids {
			walk(kid, negated || n.op == opNot)
		}
	}
	walk(tree, false)

	var distinct []*node
	var bodies []string
	first := map[string]*node{}
	for _, leaf := range leaves {
		text := body(leaf)
		if first[text] == nil {
			first[text] = leaf
			distinct = append(distinct, leaf)
			bodies = append(bodies, text)
		}
	}
	base := func(i int) string {
		switch {
		case !positive[bodies[i]]:
			return nameFilter
		case distinct[i].entries[0].keyword():
			return nameKeywords
		}
		return nameSelection
	}
	count := map[string]int{}
	for i := range distinct {
		count[base(i)]++
	}
	used := map[string]bool{}
	for name := range reserved {
		used[name] = true
	}
	for _, sel := range distinct {
		if name := originalFor(sel, originals); name != "" && !used[name] {
			sel.name, used[name] = name, true
		}
	}
	for i, sel := range distinct {
		if sel.name != "" {
			continue
		}
		b := base(i)
		name := b
		// "keywords" is followed by "keywords_1"; the others start at _1.
		for n := 1; used[name] || name == b && count[b] > 1 && b != nameKeywords; n++ {
			name = fmt.Sprintf("%s_%d", b, n)
		}
		sel.name, used[name] = name, true
	}
	for _, leaf := range leaves {
		leaf.name = first[body(leaf)].name
	}
	return distinct
}
