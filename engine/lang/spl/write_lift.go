package spl

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// lifting writes an extend whose values hold calls that only a command of its
// own computes: the commands first, then the values over their fields.
func (p *printer) lifting(x *plan.Extend) (string, bool, *emit.Cannot) {
	if x.Sequential && len(x.Sets) > 1 || conflicts(x.Sets) {
		return "", false, nil
	}
	for _, set := range x.Sets {
		if _, ok := matchesOf(set.Value); ok && slices.ContainsFunc(x.Sets, func(other plan.Assign) bool {
			return slices.Contains(plan.Reads(other.Value), set.Name)
		}) {
			return "", false, nil
		}
	}
	one := *x
	one.Sets = append([]plan.Assign(nil), x.Sets...)
	var before, drop []string
	var values []plan.Expr
	for i, set := range one.Sets {
		m, ok := matchesOf(set.Value)
		if !ok {
			values = append(values, set.Value)
			continue
		}
		// allMatches writes the matches of a field under the name itself.
		values = append(values, &plan.Lit{Kind: plan.Null})
		if !groupName.MatchString(set.Name) {
			return "", false, nil
		}
		if _, field := fieldName(m.source); field && !m.named {
			continue
		}
		steps, names, no := p.matching(m, set.Name)
		if no != nil {
			return "", true, no
		}
		before, drop = append(before, steps...), append(drop, names...)
		one.Sets[i].Value = nil
	}
	values, steps, names, no := p.lifted(values)
	if no != nil {
		return "", true, no
	}
	if len(before) == 0 && len(steps) == 0 {
		return "", false, nil
	}
	before, drop = append(before, steps...), append(drop, names...)
	var sets []plan.Assign
	for i, set := range one.Sets {
		if set.Value == nil {
			continue
		}
		if _, ok := matchesOf(set.Value); !ok {
			set.Value = values[i]
		}
		sets = append(sets, set)
	}
	if len(sets) > 0 {
		one.Sets = sets
		text, no := p.extend(&one)
		if no != nil {
			return "", true, no
		}
		before = append(before, text)
	}
	if len(drop) > 0 {
		before = append(before, "fields - "+strings.Join(once(drop), " "))
	}
	return strings.Join(before, p.br()), true, nil
}

// lifted replaces the calls in values that only a command computes by fields,
// with the commands and the names of what they add.
func (p *printer) lifted(values []plan.Expr) (out []plan.Expr, steps, names []string, no *emit.Cannot) {
	is := func(e plan.Expr) bool {
		_, back := previous(e)
		_, all := matchesOf(e)
		return back || all
	}
	found := false
	for _, v := range values {
		found = found || has(v, is)
	}
	if !found {
		return values, nil, nil, nil
	}
	fields := map[string]string{}
	// name gives a call its field, once per call that is written the same.
	name := func(e plan.Expr, wish string) (string, bool) {
		dump := plan.DumpExpr(e)
		if known := fields[dump]; known != "" {
			return known, true
		}
		free := p.unused(wish)
		for n := 2; slices.Contains(names, free); n++ {
			free = p.unused(wish + "_" + itoa(n))
		}
		fields[dump] = free
		return free, false
	}
	for _, v := range values {
		out = append(out, plan.Map(v, func(e plan.Expr) plan.Expr {
			if of, ok := previous(e); ok {
				field, known := name(e, "prev_"+strings.TrimLeft(spelledName(of), "_"))
				if !known {
					names = append(names, field)
					steps = append(steps, "streamstats current=f window=1 last("+column(of)+") AS "+column(field))
				}
				return &plan.Field{Span: e.Pos(), Name: field}
			}
			if m, ok := matchesOf(e); ok {
				field, known := name(e, "matches")
				if !known {
					before, more, cannot := p.matching(m, field)
					if cannot != nil {
						no = cannot
						return e
					}
					names = append(append(names, field), more...)
					steps = append(steps, before...)
				}
				return &plan.Field{Span: e.Pos(), Name: field}
			}
			return e
		}))
	}
	return out, steps, names, no
}

// previous reads prev(field) and prev(field, 1). Another offset or a default
// has no single streamstats.
func previous(e plan.Expr) (string, bool) {
	c, ok := e.(*plan.Call)
	if !ok || !kqlNamed(c, "prev", 1) && !kqlNamed(c, "prev", 2) {
		return "", false
	}
	if len(c.Args) == 2 {
		if n, ok := intValue(c.Args[1]); !ok || n != 1 {
			return "", false
		}
	}
	return fieldName(c.Args[0])
}

// allFound is an extract_all that gives one list: the expression without group
// names, the group it takes and the text it reads.
type allFound struct {
	pattern string
	group   int
	source  plan.Expr
	named   bool
}

func matchesOf(e plan.Expr) (allFound, bool) {
	c, ok := e.(*plan.Call)
	if !ok || !kqlNamed(c, "extract_all", 2) && !kqlNamed(c, "extract_all", 3) {
		return allFound{}, false
	}
	pattern, lit := stringLit(c.Args[0])
	if !lit {
		return allFound{}, false
	}
	out := allFound{pattern: pattern, group: 1, source: c.Args[len(c.Args)-1]}
	groups := captureGroups(pattern)
	if len(c.Args) == 2 {
		out.named = namedGroup.MatchString(pattern)
		out.pattern = namedGroup.ReplaceAllString(pattern, "(")
		return out, groups == 1
	}
	list, ok := c.Args[1].(*plan.Call)
	if !ok || list.Fn != plan.FnArray || len(list.Args) != 1 {
		return allFound{}, false
	}
	if name, ok := stringLit(list.Args[0]); ok {
		out.group = 0
		for _, at := range namedGroup.FindAllStringSubmatchIndex(pattern, -1) {
			if pattern[at[2]:at[3]] == name {
				out.group = captureGroups(pattern[:at[0]]) + 1
			}
		}
	} else if out.group, ok = intValue(list.Args[0]); !ok {
		return allFound{}, false
	}
	out.named = namedGroup.MatchString(pattern)
	out.pattern = namedGroup.ReplaceAllString(pattern, "(")
	return out, out.group >= 1 && out.group <= groups
}

// matching writes the matches into a field, over a field that holds the text
// where it is computed.
func (p *printer) matching(m allFound, name string) (steps, names []string, no *emit.Cannot) {
	source := m.source
	if c, ok := source.(*plan.Call); ok && c.Fn == plan.FnToString && len(c.Args) == 1 {
		if _, field := fieldName(c.Args[0]); field {
			source = c.Args[0]
		}
	}
	from, field := fieldName(source)
	if !field {
		text, no := p.value(source)
		if no != nil {
			return nil, nil, no
		}
		from = p.unused("match_text")
		steps, names = append(steps, "eval "+from+"="+text.text), append(names, from)
	}
	pattern, ok := nameGroup(m.pattern, name, m.group)
	if !ok {
		return nil, nil, emit.No(plan.NotMapped, "fn:extract_all")
	}
	return append(steps, "rex field="+column(from)+" max_match=0 "+quote(pattern)), names, nil
}

// xmlMember writes a member of parsed XML with spath, which reads the text the
// source parses.
func (p *printer) xmlMember(x *plan.Index) (piece, bool, *emit.Cannot) {
	from, path, item, no := p.xmlPath(x)
	switch {
	case no != nil:
		return piece{}, true, no
	case from == nil:
		return piece{}, false, nil
	}
	v, no := p.value(from)
	switch {
	case path != "":
		p.xmlNote(x.Span)
		return atomic("spath(" + v.text + ", " + quote(path) + ")"), true, no
	case item >= 0:
		return atomic("mvindex(" + v.text + ", " + itoa(item) + ")"), true, no
	}
	return v, true, no
}

func (p *printer) xmlNote(span plan.Span) {
	p.note(span, "function-nuance", "spath gives the text of an XML element, not its parts and attributes.")
}

// xmlPath splits a member of parsed XML into the value it is read from and the
// path of spath: an element that several share a name with has a position from
// one there, and the text of an element is the element itself. A part that was
// read as text before has no path, only its items, where item is not negative.
// from is nil for a member of anything else.
func (p *printer) xmlPath(x *plan.Index) (from plan.Expr, path string, item int, no *emit.Cannot) {
	from, item = x, -1
	var keys []plan.Expr
	for {
		at, ok := from.(*plan.Index)
		if !ok {
			break
		}
		keys = append(keys, at.Key)
		from = at.X
	}
	of := p.kinds.of(from)
	if of != xmlKind && of != xmlPartKind {
		return nil, "", item, nil
	}
	if c, ok := from.(*plan.Call); ok && kqlNamed(c, "parse_xml", 1) {
		from = c.Args[0]
	}
	if key, ok := stringLit(keys[0]); ok && key == "#text" {
		keys = keys[1:]
	}
	if of == xmlPartKind {
		if len(keys) == 0 {
			return from, "", item, nil
		}
		if n, ok := intValue(keys[0]); ok && n >= 0 && len(keys) == 1 {
			return from, "", n, nil
		}
		return from, "", item, emit.No(plan.NotMapped, "fn:parse_xml")
	}
	for i, k := range keys {
		key, named := stringLit(k)
		n, placed := intValue(k)
		switch {
		case named && strings.HasPrefix(key, "@") && plainKey(key[1:]) && i == 0:
			path = "{" + key + "}"
		case named && plainKey(key) && !strings.HasPrefix(key, "#"):
			path = "." + key + path
		case placed && n >= 0:
			path = "{" + itoa(n+1) + "}" + path
		default:
			return from, "", item, emit.No(plan.NotMapped, "fn:parse_xml")
		}
	}
	if !strings.HasPrefix(path, ".") {
		return from, "", item, emit.No(plan.NotMapped, "fn:parse_xml")
	}
	return from, path[1:], item, nil
}
