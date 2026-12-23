package kql

import "github.com/craftedsignal/query-converter/engine/plan"

// boundTable reports whether the range is just the name of a tabular let.
func (p *parser) boundTable() bool {
	if p.pos+1 != p.end || p.peek().kind != tIdent {
		return false
	}
	let := p.r.lets[p.peek().text]
	return let != nil && let.Table != nil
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

// letTable reads a bare table name that has more columns than the one that
// counts.
func (p *parser) letTable() (*plan.Pipeline, bool) {
	if !p.boundTable() {
		return nil, false
	}
	_, single, known := p.r.columns(p.r.lets[p.peek().text].Table, 0)
	if !known || single {
		return nil, false
	}
	sub := p.nested()
	p.firstColumn(sub)
	return sub, true
}

// firstColumn makes sub return its first column only; false when that column
// is not known.
func (p *parser) firstColumn(sub *plan.Pipeline) bool {
	name, single, known := p.r.columns(sub, 0)
	if !known || single {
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

// columns returns the first column of a pipeline and whether it is the only
// one, as far as a project or summarize step tells.
func (r *reader) columns(p *plan.Pipeline, depth int) (first string, single, known bool) {
	for i := len(p.Stages) - 1; i >= 0; i-- {
		switch x := p.Stages[i].(type) {
		case *plan.Filter, *plan.Sort, *plan.Limit, *plan.Top:
		case *plan.Project:
			if x.Mode != plan.Keep || x.Cols[0].Glob {
				return "", false, false
			}
			return x.Cols[0].Name, len(x.Cols) == 1, true
		case *plan.Aggregate:
			if x.Scope != plan.PerGroup {
				return "", false, false
			}
			if len(x.Keys) > 0 {
				return x.Keys[0].Name, len(x.Keys) == 1 && len(x.Aggs) == 0, true
			}
			if len(x.Aggs) == 0 {
				return "", false, false
			}
			return x.Aggs[0].Name, len(x.Aggs) == 1, true
		default:
			return "", false, false
		}
	}
	if s := p.Source; s != nil && s.Kind == plan.SourceLet && depth < maxTableDepth && len(s.Args) == 0 && len(s.Names) == 1 {
		if let := r.lets[s.Names[0]]; let != nil && let.Table != nil {
			return r.columns(let.Table, depth+1)
		}
	}
	return "", false, false
}
