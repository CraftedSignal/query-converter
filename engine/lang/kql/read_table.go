package kql

import (
	"regexp"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// boundTable reports whether the range is just the name of a tabular let. A
// name a step made a column of may be either where a table and a column both
// stand, so it is not taken as the table. A step that may change any column
// says nothing about this name.
func (p *parser) boundTable() bool {
	if p.pos+1 != p.end || p.peek().kind != tIdent {
		return false
	}
	name := p.peek().text
	if typ, ok := p.r.params[name]; ok {
		return tabularType(typ) && !p.r.made[name]
	}
	let := p.r.lets[name]
	return let != nil && let.Table != nil && !p.r.made[name]
}

// literalTable reads "datatable(Name:type)[values]", a table of one column,
// as its values; nothing is consumed otherwise.
func (p *parser) literalTable() ([]plan.Expr, bool) {
	i := p.pos
	if p.peek().text != "datatable" || p.peekAt(1).text != "(" || p.peekAt(3).text != ":" || p.peekAt(5).text != ")" || p.peekAt(6).text != "[" {
		return nil, false
	}
	open := i + 6
	if p.match[open] != p.end-1 {
		return nil, false
	}
	end := p.end - 1
	if end > open+1 && p.toks[end-1].text == "," {
		end--
	}
	var items []plan.Expr
	reason := try(func() { items = values(p.sub(open+1, end).list(), nil) })
	if reason != "" || len(items) == 0 {
		return nil, false
	}
	for _, item := range items {
		if _, ok := item.(*plan.Lit); !ok {
			return nil, false
		}
	}
	p.pos = p.end
	return items, true
}

// listOperators take a list in parentheses on their right.
var listOperators = words("in !in in~ !in~ has_any has_all")

// listOnly reports whether name is used, after its declaration, only as the
// list of a membership test.
func (p *parser) listOnly(name string) bool {
	used := false
	for i := p.pos; i < len(p.toks); i++ {
		if p.toks[i].kind != tIdent || p.toks[i].text != name {
			continue
		}
		if i < 2 || i+1 >= len(p.toks) || p.toks[i-1].text != "(" || p.toks[i+1].text != ")" || !listOperators[p.toks[i-2].text] {
			return false
		}
		used = true
	}
	return used
}

// termTable reads the right side of has_any when it is a table whose first
// column is known; nil otherwise, with nothing consumed.
func (p *parser) termTable() *plan.Pipeline {
	if !p.boundTable() && !p.subquery() {
		return nil
	}
	at := p.pos
	sub := p.nested()
	if !p.firstColumn(sub) {
		p.pos = at
		return nil
	}
	return sub
}

// letTable reads a bare table name whose column the plan cannot tell from the
// name alone: the table has more columns than the one that counts, or does not
// end in a step that names it.
func (p *parser) letTable() (*plan.Pipeline, bool) {
	if !p.boundTable() {
		return nil, false
	}
	name := p.peek().text
	var named, known bool
	if typ, ok := p.r.params[name]; ok {
		_, named, known = schemaColumns(typ)
	} else if let := p.r.lets[name]; let != nil && let.Table != nil {
		_, named, known = p.r.columns(let.Table, 0)
	}
	if !known || named {
		return nil, false
	}
	sub := p.nested()
	p.firstColumn(sub)
	return sub, true
}

// firstColumn makes sub return its first column only, by name; false when
// that column is not known.
func (p *parser) firstColumn(sub *plan.Pipeline) bool {
	name, named, known := p.r.columns(sub, 0)
	if !known || named {
		return known
	}
	if n := len(sub.Stages); n > 0 {
		switch x := sub.Stages[n-1].(type) {
		case *plan.Project:
			if x.Mode == plan.Keep {
				x.Cols = x.Cols[:1]
				return true
			}
		case *plan.Aggregate:
			if len(x.Keys) > 0 {
				x.Keys, x.Aggs = x.Keys[:1], nil
				return true
			}
		}
	}
	sub.Stages = append(sub.Stages, &plan.Project{Span: sub.Span, Mode: plan.Keep, Cols: []plan.Col{{Name: name}}})
	return true
}

// maxTableDepth bounds the chain of lets that columns follows.
const maxTableDepth = 32

// declared matches the first column of the schema of a literal table.
var declared = regexp.MustCompile(`^(?:externaldata|datatable)\s*\(\s*(?:\[\s*['"]([^'"\]]+)['"]\s*\]|([\p{L}_][\p{L}\p{N}_]*))\s*:`)

// columns returns the first column of a pipeline and whether the pipeline
// already returns that column alone and by name, as far as its steps or the
// declared schema of its source tell.
func (r *reader) columns(p *plan.Pipeline, depth int) (first string, named, known bool) {
	// more: a later step adds columns after the first one.
	more := false
	for i := len(p.Stages) - 1; i >= 0; i-- {
		switch x := p.Stages[i].(type) {
		case *plan.Filter, *plan.Sort, *plan.Limit, *plan.Top, *plan.Expand, *plan.Unsorted:
		case *plan.Extend, *plan.Extract:
			more = true
		case *plan.Project:
			if x.Mode != plan.Keep || x.Cols[0].Glob {
				return "", false, false
			}
			return x.Cols[0].Name, len(x.Cols) == 1 && !more, true
		case *plan.Aggregate:
			switch {
			case x.Scope != plan.PerGroup:
				return "", false, false
			case len(x.Keys) > 0:
				return x.Keys[0].Name, len(x.Keys) == 1 && len(x.Aggs) == 0 && !more, true
			case len(x.Aggs) > 0:
				return x.Aggs[0].Name, len(x.Aggs) == 1 && !more, true
			}
			return "", false, false
		case *plan.Union:
			// The first column of a union is the first column of its inputs.
			prefix := &plan.Pipeline{Span: p.Span, Source: p.Source, Stages: p.Stages[:i]}
			first, named, known := r.columns(prefix, depth+1)
			if !known {
				return "", false, false
			}
			for _, branch := range x.Branches {
				name, alone, known := r.columns(branch, depth+1)
				if !known || name != first {
					return "", false, false
				}
				named = named && alone
			}
			return first, named && !more, true
		default:
			return "", false, false
		}
	}
	s := p.Source
	if s == nil {
		return "", false, false
	}
	if s.Kind == plan.SourceLet && depth < maxTableDepth && len(s.Args) == 0 && len(s.Names) == 1 {
		if let := r.lets[s.Names[0]]; let != nil && let.Table != nil {
			name, named, known := r.columns(let.Table, depth+1)
			return name, named && !more, known
		}
	}
	if s.Kind == plan.SourceRows && len(s.Names) > 0 {
		return s.Names[0], len(s.Names) == 1 && !more, true
	}
	if s.Kind == plan.SourceNamed && len(s.Names) == 1 {
		if typ, ok := r.params[s.Names[0]]; ok && tabularType(typ) {
			if first, alone, ok := schemaColumns(typ); ok {
				return first, alone && !more, true
			}
		}
	}
	if s.Kind == plan.SourceUnion {
		// The first column of a union is the first column of its inputs: "If a
		// tabular expression has multiple columns, the first column is used"
		// (learn.microsoft.com/kusto/query/in-operator).
		first, named := "", true
		for _, branch := range s.Sub {
			name, alone, known := r.columns(branch, depth+1)
			if !known || first != "" && name != first {
				return "", false, false
			}
			first, named = name, named && alone
		}
		if first == "" {
			return "", false, false
		}
		return first, named && !more, true
	}
	if s.Kind == plan.SourceOpaque && s.Origin != nil {
		if m := declared.FindStringSubmatch(s.Origin.Text); m != nil {
			return m[1] + m[2], false, true
		}
	}
	return "", false, false
}

// tabularType reports whether a parameter type is a table schema "(k:string)".
func tabularType(typ string) bool {
	return len(typ) > 0 && typ[0] == '('
}

// schemaColumns reads the first column of a tabular parameter type and whether
// that column is the only one.
func schemaColumns(typ string) (first string, alone bool, ok bool) {
	toks := lexChunk(typ, 0).toks
	if len(toks) < 3 || toks[0].text != "(" || toks[len(toks)-1].text != ")" {
		return "", false, false
	}
	depth, count := 0, 0
	for i := 1; i < len(toks)-1; i++ {
		t := toks[i]
		switch t.text {
		case "(", "{":
			depth++
		case ")", "}":
			depth--
		}
		if depth != 0 {
			continue
		}
		switch {
		case t.kind == tIdent && i+1 < len(toks)-1 && toks[i+1].text == ":":
			count++
			if first == "" {
				first = t.text
			}
		case t.text == "[" && i+3 < len(toks)-1 && toks[i+1].kind == tString && toks[i+2].text == "]" && toks[i+3].text == ":":
			count++
			if first == "" {
				first = toks[i+1].text
			}
		}
	}
	if count == 0 {
		return "", false, false
	}
	return first, count == 1, true
}
