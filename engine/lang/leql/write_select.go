package leql

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// LEQL has no step that copies, renames or drops a column, but select() names
// the keys a result shows and may rename them: "you can change the order and
// rename the keys" (Rapid7, components page), and where() beside it tests the
// keys of the event, not the new names. So a chain of such steps is one list
// of aliases over the event's own keys, after the tests of those keys.

// keys is what the column steps of a query have made of the event's keys.
type keys struct {
	q *plan.Query
	// from is the key of the event that each made column holds.
	from map[string]string
	gone map[string]bool
	// list is the columns of the result, nil while every key is one.
	list []string
}

// source is the key of the event that the column name holds here.
func (k *keys) source(name string) (string, bool) {
	if k.gone[name] || k.list != nil && !slices.Contains(k.list, name) {
		return "", false
	}
	if from, ok := k.from[name]; ok {
		return from, true
	}
	// A member of a made column is not a key of that name.
	for made := range k.from {
		if plan.Under(name, made) {
			return "", false
		}
	}
	return name, true
}

// onKeys rewrites a test to the keys of the event, if it can.
func (k *keys) onKeys(e plan.Expr) (plan.Expr, bool) {
	ok := true
	plan.Walk(e, func(n plan.Expr) {
		switch n.(type) {
		case *plan.AnyField:
			ok = ok && k.list == nil && len(k.gone) == 0 && len(k.from) == 0
		case *plan.EventTime:
			ok = ok && k.timed()
		}
	})
	out := plan.Map(e, func(n plan.Expr) plan.Expr {
		f, is := n.(*plan.Field)
		if !is {
			return n
		}
		from, has := k.source(f.Name)
		if !has {
			ok = false
			return n
		}
		renamed := *f
		renamed.Name = from
		return &renamed
	})
	return out, ok
}

func (k *keys) isTime(name string) bool { return name == plan.TimeName || name == k.q.TimeField }

// timed reports whether the time of the event is still a column.
func (k *keys) timed() bool {
	holds := func(name string) bool { _, ok := k.source(name); return ok }
	if k.list == nil {
		return holds(plan.TimeName) && (k.q.TimeField == "" || holds(k.q.TimeField))
	}
	return slices.ContainsFunc(k.list, k.isTime)
}

// step applies one column step. It reports false for a column that is not a
// copy of a key, and for a column that the step cannot read.
func (k *keys) step(st plan.Stage) bool {
	type set struct{ name, from string }
	var sets []set
	// Every value of a step is read before any of them is set.
	read := func(name string, value plan.Expr) bool {
		key := name
		if value != nil {
			field, ok := fieldName(value)
			if !ok {
				return false
			}
			key = field
		}
		from, ok := k.source(key)
		sets = append(sets, set{name, from})
		return ok && !k.isTime(name)
	}
	assign := func() {
		for _, s := range sets {
			delete(k.gone, s.name)
			delete(k.from, s.name)
			if s.from != s.name {
				k.from[s.name] = s.from
			}
		}
	}
	remove := func(name string) {
		delete(k.from, name)
		k.gone[name] = true
		if i := slices.Index(k.list, name); i >= 0 {
			k.list = slices.Delete(k.list, i, i+1)
		}
	}
	switch x := st.(type) {
	case *plan.Extend:
		for _, s := range x.Sets {
			if s.Value == nil || !read(s.Name, s.Value) {
				return false
			}
		}
		assign()
		for _, s := range sets {
			if k.list != nil && !slices.Contains(k.list, s.name) {
				k.list = append(k.list, s.name)
			}
		}
		return true
	case *plan.Project:
		if slices.ContainsFunc(x.Cols, func(c plan.Col) bool { return c.Glob }) {
			return false
		}
		switch x.Mode {
		case plan.Keep:
			var list []string
			for _, c := range x.Cols {
				// A list may name the time of the event: it is not set here.
				if c.From == nil && k.isTime(c.Name) {
					if _, ok := k.source(c.Name); !ok {
						return false
					}
				} else if !read(c.Name, c.From) {
					return false
				}
				if slices.Contains(list, c.Name) {
					return false
				}
				list = append(list, c.Name)
			}
			assign()
			k.list = list
			return true
		case plan.Drop:
			for _, c := range x.Cols {
				remove(c.Name)
			}
			return true
		case plan.Rename:
			var old []string
			for _, c := range x.Cols {
				name, ok := fieldName(c.From)
				if !ok || !read(c.Name, c.From) {
					return false
				}
				old = append(old, name)
			}
			at := make([]int, len(old))
			for i, name := range old {
				at[i] = slices.Index(k.list, name)
			}
			for _, name := range old {
				delete(k.from, name)
				k.gone[name] = true
			}
			assign()
			for i, s := range sets {
				if at[i] >= 0 {
					k.list[at[i]] = s.name
				}
			}
			return true
		}
	}
	return false
}

// selected rewrites a query whose column steps only copy, rename, drop and
// list keys into the other steps over the event's own keys, followed by one
// list of the columns of the result. It returns nil for any other query.
func selected(q *plan.Query) *plan.Query {
	if q.Lang == plan.LEQL || q.Root == nil {
		return nil
	}
	k := &keys{q: q, from: map[string]string{}, gone: map[string]bool{}}
	var stages []plan.Stage
	var span plan.Span
	for _, st := range q.Root.Stages {
		switch x := st.(type) {
		case *plan.Extend, *plan.Project:
			if !k.step(st) {
				return nil
			}
			span = st.Pos()
		case *plan.Filter:
			cond, ok := k.onKeys(x.Cond)
			if !ok {
				return nil
			}
			f := *x
			f.Cond = cond
			stages = append(stages, &f)
		case *plan.Sort, *plan.Top:
			// An order of the entries is one by their time.
			if !k.timed() {
				return nil
			}
			stages = append(stages, st)
		case *plan.Limit:
			stages = append(stages, st)
		case *plan.Opaque:
			if x.Reason.Lossy() {
				return nil
			}
			stages = append(stages, st)
		default:
			return nil
		}
	}
	// Without a list, every key of the event is a column beside the new ones,
	// which select() cannot say.
	if len(k.list) == 0 {
		return nil
	}
	list := &plan.Project{Span: span, Mode: plan.Keep}
	for _, name := range k.list {
		col := plan.Col{Span: span, Name: name}
		if from, ok := k.source(name); ok && from != name {
			col.From = &plan.Field{Span: span, Name: from}
		}
		list.Cols = append(list.Cols, col)
	}
	out, root := *q, *q.Root
	root.Stages = append(stages, list)
	out.Root = &root
	return &out
}

// asGood reports whether the result of the rewritten query loses no part that
// the result of the query itself keeps, and no test.
func asGood(rewritten, plain plan.Result, q *plan.Query) bool {
	for _, c := range rewritten.Carried {
		if !c.Reason.Lossy() {
			continue
		}
		if !slices.ContainsFunc(plain.Carried, func(p plan.Carried) bool { return p.Span == c.Span && p.Text == c.Text }) ||
			slices.ContainsFunc(q.Root.Stages, func(st plan.Stage) bool {
				_, filter := st.(*plan.Filter)
				return filter && c.Holds(st.Pos())
			}) {
			return false
		}
	}
	return rewritten.Text != ""
}
