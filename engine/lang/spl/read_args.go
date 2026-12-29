package spl

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// option is a name=value argument.
type option struct {
	name, value string
	quoted      bool
}

// options takes the name=value arguments whose name is in known (every one
// when known is nil) out of the argument list.
func options(toks []token, known ...string) (map[string]option, []token) {
	out := map[string]option{}
	var rest []token
	for i := 0; i < len(toks); i++ {
		if toks[i].kind == tWord && i+2 < len(toks) && toks[i+1].op("=") && (toks[i+2].kind == tWord || toks[i+2].kind == tString) {
			name := strings.ToLower(toks[i].text)
			take := len(known) == 0
			for _, k := range known {
				take = take || k == name
			}
			if take {
				v := toks[i+2]
				out[name] = option{name: name, value: v.name(), quoted: v.kind == tString}
				i += 2
				continue
			}
		}
		rest = append(rest, toks[i])
	}
	return out, rest
}

func isName(t token) bool { return t.kind == tWord || t.kind == tString }

// names reads a list of field names separated by commas or white space.
func names(toks []token) ([]token, error) {
	var out []token
	for _, t := range toks {
		switch {
		case t.op(","):
		case t.kind == tWord && strings.HasPrefix(t.text, "'"):
			return nil, errSyntax
		case isName(t):
			out = append(out, t)
		default:
			return nil, errSyntax
		}
	}
	if len(out) == 0 {
		return nil, errSyntax
	}
	return out, nil
}

func span(t token) plan.Span { return plan.Span{Start: t.start, End: t.end} }

func field(t token) *plan.Field { return &plan.Field{Span: span(t), Name: t.name()} }

func cols(toks []token) []plan.Col {
	out := make([]plan.Col, len(toks))
	for i, t := range toks {
		out[i] = plan.Col{Span: span(t), Name: t.name(), Glob: strings.Contains(t.name(), "*")}
	}
	return out
}

func truthy(v string) bool {
	switch strings.ToLower(v) {
	case "t", "true", "1", "yes":
		return true
	}
	return false
}

// namedOnce drops a key named again: it is one field.
func namedOnce(list []token) []token {
	named := map[string]bool{}
	return slices.DeleteFunc(list, func(t token) bool {
		twice := named[t.name()]
		named[t.name()] = true
		return twice
	})
}
