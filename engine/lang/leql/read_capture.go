package leql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

const whatCapture = "named-capture"

// captures returns the names of the named groups of a pattern, in group order,
// and the pattern with its unnamed groups made non-capturing, so that group
// order and name order agree.
func captures(pattern string) (names []string, rewritten string) {
	var b strings.Builder
	class := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			b.WriteString(pattern[i : i+2])
			i++
			continue
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '(':
			rest := pattern[i+1:]
			if !strings.HasPrefix(rest, "?") {
				b.WriteString("(?:")
				continue
			}
			for _, open := range []string{"?P<", "?<"} {
				if name, ok := strings.CutPrefix(rest, open); ok {
					if end := strings.IndexByte(name, '>'); end > 0 && name[0] != '=' && name[0] != '!' {
						names = append(names, name[:end])
					}
					break
				}
			}
		}
		b.WriteByte(c)
	}
	return names, b.String()
}

// regexTests lists the tests of e that can capture: the ones not negated.
func regexTests(e plan.Expr, out []*plan.Match) []*plan.Match {
	switch x := e.(type) {
	case *plan.And:
		for _, item := range x.Items {
			out = regexTests(item, out)
		}
	case *plan.Or:
		for _, item := range x.Items {
			out = regexTests(item, out)
		}
	case *plan.Match:
		if x.Kind == plan.Regex {
			out = append(out, x)
		}
	}
	return out
}

// filterStages turns the filters into steps. A named group that another part
// of the query reads is a key LEQL creates, so it becomes an Extract in front
// of the filter, with the filter's span.
func (r *reader) filterStages(filters []filterStep) []plan.Stage {
	var out []plan.Stage
	made := map[string]bool{}
	for _, f := range filters {
		if f.opaque != nil {
			out = append(out, f.opaque)
			continue
		}
		var extracts []plan.Stage
		twice := false
		for _, m := range regexTests(f.cond, nil) {
			pattern := m.Pattern.(*plan.Lit).Text
			names, rewritten := captures(pattern)
			used := false
			for _, name := range names {
				used = used || r.refs[name]
			}
			if !used {
				continue
			}
			for _, name := range names {
				// Which of two patterns sets the key is not settled.
				twice = twice || made[name]
				made[name] = true
			}
			if m.CI {
				rewritten = "(?i)" + rewritten
			}
			extracts = append(extracts, &plan.Extract{Span: f.span, From: m.X, Regex: rewritten, Names: names})
		}
		if twice {
			out = append(out, r.opaque(f.span, plan.NotMapped, whatCapture))
			continue
		}
		out = append(out, extracts...)
		out = append(out, &plan.Filter{Span: f.span, Cond: f.cond})
	}
	return out
}
