package kql

// Where Kusto keeps the order of rows: "The output row set of the following
// operators is marked as nonserialized" and "All other operators preserve the
// serialization property" (learn.microsoft.com/kusto/query/serialize-operator).
// Where that page and the one on window functions disagree (mv-expand) the
// cautious reading holds, and no page states an order between the inputs of a
// union. The reader states the end of an order behind those operators; the
// writer keeps one through join, mv-expand and union by numbering the rows
// before and setting them in that order behind.

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// unordered are the operators behind whose stages the order ends. A lookup
// that reads as a join keeps it, and so does mv-apply.
var unordered = words("count distinct evaluate facet join make-series mv-expand mvexpand reduce sample sample-distinct summarize top-nested union")

// The columns of the block that keeps an order: _ord<n> numbers the rows,
// _item<n> the values of one list, _side<n> the inputs of a union.
const (
	lookOrd  = "_ord"
	lookItem = "_item"
	lookSide = "_side"
)

// anyRows reports whether a dedup was read from take_any: it keeps any row of
// each key, whatever order the rows have.
func anyRows(st plan.Stage) bool {
	d, ok := st.(*plan.Dedup)
	return ok && d.N == ""
}

// noteEnd remembers that the order ends behind the stages of the operator of
// that name. A grouping ends it by itself, and a step kept as text is not in
// the query.
func (p *parser) noteEnd(name string, stages []plan.Stage) {
	if !unordered[name] || len(stages) == 0 {
		return
	}
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Opaque:
			return
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				return
			}
		}
	}
	p.r.ends[stages[len(stages)-1]] = true
}

// endsOrder is the reader's rule for the steps it has read.
func (p *parser) endsOrder(st plan.Stage) bool { return p.r.ends[st] || anyRows(st) }

// ended puts the ends of the order into the stages of a pipeline: behind the
// operators noted, and on both sides of a dedup read from take_any.
func (p *parser) ended(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	for _, st := range stages {
		if anyRows(st) {
			out = append(out, &plan.Unsorted{Span: st.Pos()})
		}
		out = append(out, st)
		if p.endsOrder(st) {
			out = append(out, &plan.Unsorted{Span: st.Pos()})
		}
	}
	return out
}

// keepsOrder reports whether a join of that kind gives the rows of the left
// side, which have an order to keep.
func keepsOrder(kind plan.JoinKind) bool {
	switch kind {
	case plan.JoinInner, plan.JoinInnerUnique, plan.JoinLeftOuter, plan.JoinLeftSemi, plan.JoinLeftAnti:
		return true
	}
	return false
}

// pipelineOf gives the stages of the pipeline that holds st.
func (c *speller) pipelineOf(st plan.Stage) []plan.Stage {
	if slices.Contains(c.extra, st) {
		return c.extra
	}
	var out []plan.Stage
	c.walkStages(func(stages []plan.Stage, _ int, have plan.Stage) {
		if have == st {
			out = stages
		}
	})
	if out == nil {
		return c.w.Query().Root.Stages
	}
	return out
}

// blocks reports whether a step ends the order of the rows in the text
// written: take_any in KQL's own query, and an operator the order is not kept
// through.
func (c *speller) blocks(st plan.Stage) bool {
	switch st.(type) {
	case *plan.Dedup:
		return c.own && anyRows(st)
	case *plan.Join, *plan.Union, *plan.Expand:
		return !c.restores(st)
	}
	return false
}

// restores reports whether st is written in a block that keeps the order the
// rows have: an order is stated before it and something behind reads it. A
// union of another language keeps the inputs apart also where no order is
// stated and a step behind takes rows by their place: the search's rows come
// first. In a query of KQL itself only the block that was read is written
// again.
func (c *speller) restores(st plan.Stage) bool {
	if x, ok := st.(*plan.Join); ok && !keepsOrder(x.Kind) {
		return false
	}
	if c.own {
		at := st.Pos()
		text := c.w.Query().Text
		if at.End > len(text) || !strings.HasPrefix(text[at.Start:], "extend "+lookOrd) && !strings.HasPrefix(text[at.Start:], "extend "+lookSide) {
			return false
		}
	}
	if c.takesLookName() {
		return false
	}
	stages := c.pipelineOf(st)
	o := lastSort(stages, st, c.blocks, c.refused)
	reader := orderReader(stages[slices.Index(stages, st)+1:])
	if _, union := st.(*plan.Union); union && o.keys == nil && !o.blocked {
		return c.own || reader == aStep
	}
	if o.keys == nil || o.blocked || c.refused[stages[o.at]] {
		return false
	}
	// A block that was read is written again, whatever is left behind it.
	return c.own || reader != noReader
}

// What reads the order the rows have at some place.
type readsOrder int

const (
	noReader readsOrder = iota // another order is set, or none matters, first
	aStep                      // a step takes rows by their place
	theList                    // the list of the rows shows it
)

// orderReader says what behind reads the order. A step that takes rows by
// their place reads it, whatever sorts or groups behind that step.
func orderReader(stages []plan.Stage) readsOrder {
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Limit, *plan.Dedup:
			return aStep
		case *plan.Sort, *plan.Top, *plan.Sequence:
			return noReader
		case *plan.Aggregate:
			switch {
			case x.Scope == plan.Running || slices.ContainsFunc(x.Aggs, readsPlace):
				return aStep
			case x.Scope == plan.PerGroup:
				return noReader
			}
		}
	}
	return theList
}

// readsPlace reports whether the value of the aggregation depends on the order
// of the rows.
func readsPlace(a plan.Agg) bool {
	return a.Fn == "" || a.Fn == plan.AggFirst || a.Fn == plan.AggLast || a.Fn == plan.AggList
}

// ordNumber counts the operators that can stand in such a block up to and
// including x.
func (c *speller) ordNumber(x plan.Stage) string {
	n, found := 0, 0
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		switch st.(type) {
		case *plan.Join, *plan.Union, *plan.Expand:
			if !c.refused[st] {
				n++
				if st == x {
					found = n
				}
			}
		}
	})
	return strconv.Itoa(found)
}

// keptOrder puts the block around the text of a join or of mv-expand: inside
// are the sort keys that stand behind the number of the row.
func (c *speller) keptOrder(x plan.Stage, lines []string, inside ...string) []string {
	row := lookOrd + c.ordNumber(x)
	keys := []string{row + " asc"}
	for _, name := range inside {
		keys = append(keys, name+" asc")
	}
	out := append([]string{"extend " + row + " = row_number()"}, lines...)
	return append(out, "sort by "+strings.Join(keys, ", "), "project-away "+strings.Join(append([]string{row}, inside...), ", "))
}

// keptUnion writes a union whose rows stand in the order of its inputs, the
// search first and the appended ones behind it, each side in its own order.
func (c *speller) keptUnion(x *plan.Union, parts []string) []string {
	number := c.ordNumber(x)
	side, row := lookSide+number, lookOrd+number
	first := "extend " + side + " = 0"
	o := lastSort(c.pipelineOf(x), x, c.blocks, c.refused)
	numbers := o.keys != nil
	if numbers {
		first += ", " + row + " = row_number()"
	}
	for i, b := range x.Branches {
		set := side + " = " + strconv.Itoa(i+1)
		if statesOrder(b) {
			set += ", " + row + " = row_number()"
			numbers = true
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(parts[i], "("), ")")
		parts[i] = "(" + inner + " | extend " + set + ")"
	}
	if !c.own {
		c.w.Note(x.Span, "assumed-definition", "The rows of the first input are listed first and those of the others behind them, each side in its own order: KQL's union states no order between its inputs.")
	}
	keys, gone := side+" asc", side
	if numbers {
		keys, gone = keys+", "+row+" asc", gone+", "+row
	}
	head := "union"
	if x.SourceColumn != "" {
		head += " withsource=" + c.column(x.SourceColumn, x.Span)
	}
	if x.AllTables {
		head += " *"
	} else {
		head += " " + strings.Join(parts, ", ")
	}
	return []string{first, head, "sort by " + keys, "project-away " + gone}
}

// statesOrder reports whether the rows of p leave it in an order it states.
func statesOrder(p *plan.Pipeline) bool {
	for i := len(p.Stages) - 1; i >= 0; i-- {
		switch x := p.Stages[i].(type) {
		case *plan.Sort, *plan.Top:
			return true
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				return false
			}
		case *plan.Join, *plan.Union, *plan.Expand:
			return false
		}
	}
	return false
}

// readKeptOrder reads such a block, at the start of parts, after the stages
// before: it returns the step inside and the number of parts, or 0. The text
// around the step is that of the writer, token for token.
func (p *parser) readKeptOrder(parts [][2]int, before []plan.Stage) (plan.Stage, int) {
	const size = 4
	first := p.toks[parts[0][0]:parts[0][1]]
	if len(parts) < size || len(first) < 2 || first[0].text != "extend" {
		return nil, 0
	}
	number, union := strings.CutPrefix(first[1].text, lookSide)
	if !union {
		var ok bool
		if number, ok = strings.CutPrefix(first[1].text, lookOrd); !ok {
			return nil, 0
		}
	}
	row, side, item := lookOrd+number, lookSide+number, lookItem+number
	span := p.span(parts[0][0], parts[size-1][1])
	var out plan.Stage
	notes := len(p.r.q.Notes)
	reason := try(func() {
		start := []string{"extend " + row + " = row_number()"}
		keys, gone := []string{row + " asc"}, []string{row}
		inner := p.sub(parts[1][0], parts[1][1])
		word := p.sub(parts[1][0], parts[1][1]).word()
		switch {
		case union && word == "union":
			// An input that states no order has no numbers of its own.
			start = []string{"extend " + side + " = 0, " + row + " = row_number()", "extend " + side + " = 0"}
			keys, gone = []string{side + " asc, " + row + " asc", side + " asc"}, []string{side + ", " + row, side}
		case !union && word == "mv-expand":
			keys, gone = []string{row + " asc, " + item + " asc"}, []string{row + ", " + item}
		case union || word != "join":
			p.fail()
		}
		is := func(i int, step string, rest []string) bool {
			return slices.ContainsFunc(rest, func(want string) bool {
				return p.sameTokens(p.toks[parts[i][0]:parts[i][1]], []string{step + want})
			})
		}
		if !is(0, "", start) || !is(2, "sort by ", keys) || !is(3, "project-away ", gone) {
			p.fail()
		}
		if word == "mv-expand" {
			head := p.toks[parts[1][0]:parts[1][1]]
			want := lexChunk("mv-expand with_itemindex="+item, 0).toks
			if len(head) <= len(want) {
				p.fail()
			}
			for i, t := range want {
				if t.text != head[i].text {
					p.fail()
				}
			}
			column := p.sub(parts[1][0]+len(want), parts[1][1])
			name := column.name()
			if !column.done() {
				p.fail()
			}
			out = &plan.Expand{Span: span, Field: name}
		} else {
			stages := inner.step()
			if len(stages) != 1 {
				p.fail()
			}
			delete(p.r.ends, stages[0])
			switch x := stages[0].(type) {
			case *plan.Join:
				x.Span, out = span, x
			case *plan.Union:
				for _, b := range x.Branches {
					// The last extend of each input gives its number.
					n := len(b.Stages)
					if n == 0 {
						p.fail()
					}
					last := b.Stages[n-1].Pos()
					if !strings.HasPrefix(p.r.q.Text[last.Start:], "extend "+side) {
						p.fail()
					}
					for n > 0 && b.Stages[n-1].Pos() == last {
						n--
					}
					b.Stages = b.Stages[:n]
				}
				x.Span, out = span, x
			default:
				p.fail()
			}
		}
		if !union && lastSort(append(slices.Clone(before), out), out, p.endsOrder, nil).keys == nil {
			p.fail()
		}
	})
	if reason != "" {
		p.r.q.Notes = p.r.q.Notes[:notes]
		return nil, 0
	}
	return out, size
}

// bothSides reports whether a join of that kind returns the columns of both
// sides, "including the matching keys" (learn.microsoft.com/kusto/query/
// join-operator).
func bothSides(kind plan.JoinKind) bool {
	switch kind {
	case plan.JoinInner, plan.JoinInnerUnique, plan.JoinLeftOuter, plan.JoinRightOuter, plan.JoinFullOuter:
		return true
	}
	return false
}

// keyCopy is the name under which Kusto keeps the key of the right side.
func keyCopy(key string) string { return key + "1" }

// copyKeys states the key of the right side as a column of its own where the
// query reads it: the last step of the right side. from and to bound the on
// clause, which does not count as a reader.
func (p *parser) copyKeys(x *plan.Join, from, to int) {
	if !bothSides(x.Kind) {
		return
	}
	var sets []plan.Assign
	var named map[string]bool
	for _, key := range x.Keys {
		name := keyCopy(key.Left)
		// A key of the join is a column of both sides, never a copy.
		if key.Left != key.Right || slices.ContainsFunc(x.Keys, func(k plan.JoinKey) bool { return k.Left == name || k.Right == name }) {
			continue
		}
		if named == nil {
			named = p.namesOutside(p.span(from, to))
		}
		if named[name] {
			sets = append(sets, plan.Assign{Name: name, Value: &plan.Field{Span: x.Span, Name: key.Left}})
		}
	}
	for _, set := range sets {
		copied := &plan.Extend{Span: x.Span, Sets: []plan.Assign{set}}
		p.r.copies[copied] = true
		x.Right.Stages = append(x.Right.Stages, copied)
	}
}

// namesOutside gives the names the query writes outside the text at on: the
// identifiers, and the names in brackets (["k1"]). A string is not a name, nor
// is one in a member access (a["k1"]) or in a dynamic literal.
func (p *parser) namesOutside(on plan.Span) map[string]bool {
	names := map[string]bool{}
	toks := lexChunk(p.r.q.Text, 0).toks
	depth := 0 // brackets open inside dynamic(
	for i, t := range toks {
		switch {
		case depth == 0 && t.text == "dynamic" && i+1 < len(toks) && toks[i+1].text == "(":
			depth = -1
		case depth != 0 && t.text == "(":
			depth = max(depth, 0) + 1
		case depth > 0 && t.text == ")":
			depth--
		}
		if t.start >= on.Start && t.start < on.End {
			continue
		}
		bracketed := t.kind == tString && depth == 0 && i > 0 && i+1 < len(toks) && toks[i-1].text == "[" && toks[i+1].text == "]" &&
			(i < 2 || toks[i-2].end != toks[i-1].start || toks[i-2].kind != tIdent && toks[i-2].text != ")" && toks[i-2].text != "]")
		if t.kind == tIdent || bracketed {
			names[t.text] = true
		}
	}
	return names
}

// clashingCopies takes back a copy of a key where a column of its name is
// made already, on either side, before the join: a left column keeps its name,
// and which name Kusto gives the other side's key then is not documented. It
// runs on a whole pipeline, when the steps before each join are read.
func (p *parser) clashingCopies(pipeline *plan.Pipeline) {
	made := map[string]bool{}
	p.r.sourceColumns(pipeline.Source, made, 0)
	for _, st := range pipeline.Stages {
		if x, ok := st.(*plan.Join); ok && x.Right != nil {
			right := map[string]bool{}
			var stated, kept []plan.Stage
			for _, step := range x.Right.Stages {
				if p.r.copies[step] {
					stated = append(stated, step)
					continue
				}
				kept = append(kept, step)
			}
			p.r.sourceColumns(x.Right.Source, right, 0)
			for _, step := range kept {
				p.r.leftColumns(step, right, 0, nil)
			}
			for _, step := range stated {
				name := step.(*plan.Extend).Sets[0].Name
				if !made[name] && !right[name] {
					kept = append(kept, step)
					continue
				}
				delete(p.r.copies, step)
				p.r.q.Notes = append(p.r.q.Notes, plan.Notef(x.Span, "assumed-definition", "Kusto gives the other side's key of this join a name of its own; which name it takes where a column %s exists already is not documented, so %s is read as the column that was there before the join, not as the copy of the key.", name, name))
			}
			x.Right.Stages = kept
		}
		p.r.leftColumns(st, made, 0, nil)
	}
}

// leftColumns is stepColumns for a step on the way to the left side of a
// join: a column it reads is there. skip leaves out names that are not
// columns of this query, such as the parameters of a function body.
func (r *reader) leftColumns(st plan.Stage, made map[string]bool, depth int, skip map[string]bool) {
	reads := plan.StageReads(st)
	for _, e := range plan.StageExprs(st) {
		reads = append(reads, plan.Reads(e)...)
	}
	for _, name := range reads {
		if !skip[name] {
			made[name] = true
		}
	}
	r.stepColumns(st, made, depth)
}

// assignedNames gives the names that text kept as it is gives to columns:
// "range name from …", "name = value" and "name: type".
func assignedNames(text string) []string {
	var names []string
	toks := lexChunk(text, 0).toks
	// Inside the brackets of a plugin or a function "=" gives a parameter its
	// value, not a column its name.
	call := len(toks) > 0 && (toks[0].text == "evaluate" || toks[0].text == "invoke")
	depth := 0
	for i := 1; i < len(toks); i++ {
		switch {
		case toks[i].text == "(":
			depth++
		case toks[i].text == ")":
			depth--
		case toks[i-1].text == "range":
			names = append(names, toks[i].text)
		case toks[i].text == ":" || toks[i].text == "=" && (!call || depth == 0):
			if toks[i].text == "=" && toks[i-1].text == ")" {
				names = append(names, tupleNames(toks, i-1)...)
			} else {
				names = append(names, toks[i-1].text)
			}
		}
	}
	return names
}

// tupleNames gives the names in "(A, d)" before an "=", including nested
// tuples.
func tupleNames(toks []token, close int) []string {
	depth, open := 0, -1
	for j := close; j >= 0; j-- {
		switch toks[j].text {
		case ")":
			depth++
		case "(":
			depth--
			if depth == 0 {
				open = j
			}
		}
		if open >= 0 {
			break
		}
	}
	if open < 0 {
		return nil
	}
	return tuplePartNames(toks[open+1 : close])
}

// tuplePartNames gives the names of the comma-separated parts of a tuple.
func tuplePartNames(toks []token) []string {
	var out []string
	d, start := 0, 0
	for j := 0; j <= len(toks); j++ {
		if j < len(toks) {
			switch toks[j].text {
			case "(", "{":
				d++
			case ")", "}":
				d--
			}
		}
		if j == len(toks) || d == 0 && toks[j].text == "," {
			out = append(out, tupleName(toks[start:j])...)
			start = j + 1
		}
	}
	return out
}

// tupleName gives the names of one part of a tuple: "A", "['A']" or a nested
// tuple "(A, d)".
func tupleName(part []token) []string {
	if len(part) == 0 {
		return nil
	}
	if part[0].text == "(" && part[len(part)-1].text == ")" {
		return tuplePartNames(part[1 : len(part)-1])
	}
	if part[0].kind == tIdent {
		return []string{part[0].text}
	}
	if len(part) >= 3 && part[0].text == "[" && part[1].kind == tString && part[2].text == "]" {
		return []string{part[1].text}
	}
	return nil
}

// globMatch reports whether name matches a pattern with "*" wildcards.
func globMatch(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	name = name[len(parts[0]):]
	last := parts[len(parts)-1]
	if !strings.HasSuffix(name, last) {
		return false
	}
	name = name[:len(name)-len(last)]
	for _, part := range parts[1 : len(parts)-1] {
		idx := strings.Index(name, part)
		if idx < 0 {
			return false
		}
		name = name[idx+len(part):]
	}
	return true
}

// sourceColumns adds the columns the source of a pipeline is known to have:
// those of rows written in the query, of the table a let binds, or of the
// inputs of a union.
func (r *reader) sourceColumns(source *plan.Source, made map[string]bool, depth int) {
	if source == nil || depth >= maxTableDepth {
		return
	}
	if source.Kind == plan.SourceRows {
		for _, name := range source.Names {
			made[name] = true
		}
		return
	}
	if source.Kind == plan.SourceOpaque && source.Origin != nil {
		for _, name := range assignedNames(source.Origin.Text) {
			made[name] = true
		}
		return
	}
	for _, input := range source.Sub {
		r.addColumns(input, made, depth+1, nil)
	}
	for _, name := range source.Names {
		if let := r.lets[name]; let != nil && let.Table != nil {
			r.addColumns(let.Table, made, depth+1, paramNames(let))
		}
	}
}

// paramNames gives the names of the parameters of a function binding.
func paramNames(let *plan.Let) map[string]bool {
	if len(let.Params) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, param := range let.Params {
		out[param.Name] = true
	}
	return out
}

// addColumns adds the columns another pipeline is known to make to those
// there are. skip leaves out names that are not columns of this query, such as
// the parameters of a function body.
func (r *reader) addColumns(pipeline *plan.Pipeline, made map[string]bool, depth int, skip map[string]bool) {
	own := map[string]bool{}
	r.sourceColumns(pipeline.Source, own, depth)
	for _, st := range pipeline.Stages {
		r.leftColumns(st, own, depth, skip)
	}
	maps.Copy(made, own)
}

// stepColumns changes made, the columns known to be there before st, into
// those known to be there behind it.
func (r *reader) stepColumns(st plan.Stage, made map[string]bool, depth int) {
	add := func(names ...string) {
		for _, name := range names {
			made[name] = true
		}
	}
	switch x := st.(type) {
	case *plan.Extend:
		for _, set := range x.Sets {
			add(set.Name)
		}
	case *plan.Project:
		switch x.Mode {
		case plan.Keep:
			kept := map[string]bool{}
			for _, col := range x.Cols {
				if col.Glob {
					for name := range made {
						if globMatch(col.Name, name) {
							kept[name] = true
						}
					}
				} else {
					kept[col.Name] = true
				}
			}
			clear(made)
			maps.Copy(made, kept)
		case plan.Drop:
			for _, col := range x.Cols {
				if col.Glob {
					for name := range made {
						if globMatch(col.Name, name) {
							delete(made, name)
						}
					}
				} else {
					delete(made, col.Name)
				}
			}
		default:
			for _, col := range x.Cols {
				if col.Glob {
					continue
				}
				if from, renamed := col.From.(*plan.Field); x.Mode == plan.Rename && renamed {
					delete(made, from.Name)
				}
				add(col.Name)
			}
		}
	case *plan.Aggregate:
		if x.Scope == plan.PerGroup {
			clear(made)
		}
		for _, key := range x.Keys {
			add(key.Name)
		}
		for _, agg := range x.Aggs {
			add(agg.Name)
			add(agg.Names...)
		}
	case *plan.Extract:
		add(x.Names...)
	case *plan.Expand:
		add(x.Field)
	case *plan.Lookup:
		for _, col := range x.Out {
			add(col.Name)
		}
		if x.Out == nil && x.Right != nil {
			r.addColumns(x.Right, made, depth, nil)
		}
	case *plan.Opaque:
		add(assignedNames(x.Text)...)
	case *plan.Join:
		// The right side's key is a column of the result, under its own name
		// where no left column has it.
		if bothSides(x.Kind) {
			for _, key := range x.Keys {
				add(key.Right)
			}
		}
		switch x.Kind {
		case plan.JoinLeftAnti, plan.JoinLeftSemi:
			return
		case plan.JoinRightAnti, plan.JoinRightSemi:
			clear(made)
		}
		if x.Right != nil {
			r.addColumns(x.Right, made, depth, nil)
		}
	case *plan.Union:
		for _, branch := range x.Branches {
			r.addColumns(branch, made, depth, nil)
		}
	}
}

// withoutKeyCopy is the right side of x without the copies of the keys, which
// Kusto makes itself.
func withoutKeyCopy(x *plan.Join) *plan.Pipeline {
	if !bothSides(x.Kind) || x.Right == nil {
		return x.Right
	}
	stages := x.Right.Stages
	for n := len(stages); n > 0; n-- {
		set, ok := stages[n-1].(*plan.Extend)
		if !ok || len(set.Sets) != 1 {
			break
		}
		from, ok := set.Sets[0].Value.(*plan.Field)
		if !ok || set.Sets[0].Name != keyCopy(from.Name) || !slices.ContainsFunc(x.Keys, func(k plan.JoinKey) bool { return k.Left == from.Name && k.Right == from.Name }) {
			break
		}
		stages = stages[:n-1]
	}
	out := *x.Right
	out.Stages = stages
	return &out
}
