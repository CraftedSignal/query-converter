package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

func (c *command) lookup() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "local", "update", "event_time_field")
	if len(opts) != 0 {
		return nil, errNotMapped
	}
	var list []token
	for _, t := range toks {
		if !t.op(",") {
			if !isName(t) {
				return nil, errSyntax
			}
			list = append(list, t)
		}
	}
	if len(list) < 2 {
		return nil, errSyntax
	}
	out := &plan.Lookup{Span: c.span, Table: list[0].name()}
	output := false
	for i := 1; i < len(list); i++ {
		t := list[i]
		if t.word("outputnew") {
			return nil, errNotMapped
		}
		if t.word("output") {
			if output {
				return nil, errSyntax
			}
			output = true
			continue
		}
		var other token
		renamed := i+2 < len(list) && list[i+1].word("as")
		if renamed {
			other, i = list[i+2], i+2
		}
		if output {
			col := plan.Col{Span: span(t), Name: t.name()}
			if renamed {
				col.Name, col.From, col.Span.End = other.name(), field(t), other.end
			}
			out.Out = append(out.Out, col)
			continue
		}
		key := plan.JoinKey{Left: t.name(), Right: t.name()}
		if renamed {
			key.Left = other.name()
		}
		out.Keys = append(out.Keys, key)
	}
	if len(out.Keys) == 0 || output && out.Out == nil {
		return nil, errSyntax
	}
	return []plan.Stage{out}, nil
}

// subsearchToken is the only argument of a command that takes one subsearch.
func subsearchToken(toks []token) (token, bool) {
	if len(toks) == 1 && toks[0].kind == tSub {
		return toks[0], true
	}
	return token{}, false
}

func (c *command) join() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "type", "max", "usetime", "earlier", "overwrite", "left", "right")
	out := &plan.Join{Span: c.span, Kind: plan.JoinInner, FirstMatch: true}
	for name, o := range opts {
		switch name {
		case "type":
			switch strings.ToLower(o.value) {
			case "inner":
			case "left", "outer":
				out.Kind = plan.JoinLeftOuter
			default:
				return nil, errNotMapped
			}
		case "max":
			switch o.value {
			case "0":
				out.FirstMatch = false
			case "1":
			default:
				return nil, errNotMapped
			}
		case "overwrite":
			if !truthy(o.value) {
				return nil, errNotMapped
			}
		case "usetime":
			if truthy(o.value) {
				return nil, errNotMapped
			}
		default:
			return nil, errNotMapped
		}
	}
	if len(toks) == 0 || toks[len(toks)-1].kind != tSub {
		return nil, errNotMapped
	}
	rest := toks[:len(toks)-1]
	if len(rest) > 0 && rest[0].word("where") {
		// "where <left-alias>.<field>=<right-alias>.<field>" joins fields of
		// different names (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/join).
		var pairs [][]token
		var cur []token
		for _, t := range rest[1:] {
			if t.op(",") {
				pairs = append(pairs, cur)
				cur = nil
				continue
			}
			cur = append(cur, t)
		}
		if len(cur) > 0 {
			pairs = append(pairs, cur)
		}
		if len(pairs) == 0 {
			return nil, errNotMapped
		}
		for _, p := range pairs {
			if len(p) != 3 || !p[1].op("=") || !isName(p[0]) || !isName(p[2]) {
				return nil, errNotMapped
			}
			left, right := p[0].name(), p[2].name()
			if at := strings.LastIndex(left, "."); at >= 0 {
				left = left[at+1:]
			}
			if at := strings.LastIndex(right, "."); at >= 0 {
				right = right[at+1:]
			}
			out.Keys = append(out.Keys, plan.JoinKey{Left: left, Right: right})
		}
	} else {
		list, err := names(rest)
		if err != nil {
			return nil, errNotMapped
		}
		for _, t := range list {
			if t.word("where") || strings.Contains(t.name(), "*") {
				return nil, errNotMapped
			}
			out.Keys = append(out.Keys, plan.JoinKey{Left: t.name(), Right: t.name()})
		}
	}
	right, ok := c.r.sub(toks[len(toks)-1])
	if !ok {
		return nil, errSyntax
	}
	out.Right = right
	// The writer copies the right key under the left key's name to join on one
	// name; read the copy back as the key of the other side.
	if n := len(out.Right.Stages); n > 0 {
		if ext, ok := out.Right.Stages[n-1].(*plan.Extend); ok && len(ext.Sets) == 1 && !ext.Sequential {
			if f, ok := ext.Sets[0].Value.(*plan.Field); ok {
				for i := range out.Keys {
					if out.Keys[i].Left == ext.Sets[0].Name && out.Keys[i].Right == ext.Sets[0].Name && f.Name != out.Keys[i].Left {
						out.Keys[i].Right = f.Name
						copied := *out.Right
						copied.Stages = append([]plan.Stage(nil), out.Right.Stages[:n-1]...)
						out.Right = &copied
						break
					}
				}
			}
		}
	}
	if out.FirstMatch && !c.r.anyRowAlike(out) {
		c.firstMatch(right)
	}
	return []plan.Stage{out}, nil
}

func (c *command) append() ([]plan.Stage, error) {
	t, ok := subsearchToken(c.toks)
	if !ok {
		return nil, errNotMapped
	}
	sub, ok := c.r.sub(t)
	if !ok {
		return nil, errSyntax
	}
	return []plan.Stage{c.appending(sub)}, nil
}

// appending is the union that puts the rows of sub behind those there are.
func (c *command) appending(sub *plan.Pipeline) *plan.Union {
	u := &plan.Union{Span: c.span, Branches: []*plan.Pipeline{sub}}
	c.r.appended[u] = true
	return u
}

// branches reads arguments that are all subsearches.
func (c *command) branches() ([]*plan.Pipeline, error) {
	var out []*plan.Pipeline
	for _, t := range c.toks {
		if t.op(",") {
			continue
		}
		if t.kind != tSub {
			return nil, errNotMapped
		}
		sub, ok := c.r.sub(t)
		if !ok {
			return nil, errSyntax
		}
		out = append(out, sub)
	}
	if out == nil {
		return nil, errSyntax
	}
	return out, nil
}

func (c *command) union() ([]plan.Stage, error) {
	subs, err := c.branches()
	if err != nil {
		return nil, err
	}
	return []plan.Stage{&plan.Union{Span: c.span, Branches: subs}}, nil
}

// appendLookup reads inputlookup after other commands, where only append=t
// keeps the rows so far.
func (c *command) appendLookup() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "append")
	if !truthy(opts["append"].value) || len(toks) != 1 || !isName(toks[0]) {
		return nil, errNotMapped
	}
	sub := &plan.Pipeline{Span: c.span, Source: c.namedSource(toks[0].name(), c.text())}
	return []plan.Stage{c.appending(sub)}, nil
}
