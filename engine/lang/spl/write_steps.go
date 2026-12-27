package spl

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

func (p *printer) prefixKinds() kinds {
	if p.stages != nil {
		return kindsAfter(p.from, p.came[:p.at])
	}
	return p.kinds
}

// enter also prepares the leading filter that can be written with a source.
func (p *printer) enter(st plan.Stage) plan.Stage {
	p.kinds = p.prefixKinds()
	return p.typed(st)
}

func (p *printer) stage(st plan.Stage) (string, *emit.Cannot) {
	return p.stageWithKinds(st, p.prefixKinds())
}

// stageWithKinds uses a nested prefix's column facts without changing the
// containing pipeline, which still owns order, lookups and helper names.
func (p *printer) stageWithKinds(st plan.Stage, k kinds) (string, *emit.Cannot) {
	outer := p.kinds
	p.kinds = k
	defer func() { p.kinds = outer }()
	if prefix, address, ok := located(st); ok {
		return p.iplocation(prefix, address)
	}
	written := st
	st = p.typed(st)
	if writable, behind := p.afterSequence(); behind && !writable {
		return "", emit.No(plan.NotMapped, "after-sequence")
	}
	st, steps, globs, no := p.lookedUp(st)
	if no != nil {
		return "", no
	}
	text, no := p.plain(st)
	if len(steps) > 0 && no == nil {
		lines := append(steps, text)
		// The columns of the lookup are not part of the query: they go once
		// the step has read them, unless a later step leaves them out itself.
		if !p.consumed(written) {
			lines = append(lines, "fields - "+strings.Join(globs, " "))
		}
		text = strings.Join(lines, p.br())
	}
	return text, no
}

// accum is a running total that the query itself writes with accum. No other
// step is written so here: it stays in the words of the query, since accum
// totals only "each event where field is a number".
func (p *printer) accum(a *plan.Aggregate) (string, bool) {
	text := p.w.Query().Text
	if p.foreign() || a.Scope != plan.Running || a.Span.Empty() || a.Span.End > len(text) {
		return "", false
	}
	own := text[a.Span.Start:a.Span.End]
	words := strings.Fields(own)
	return own, len(words) > 1 && strings.EqualFold(words[0], "accum") && !strings.Contains(own, "`")
}

// plain writes a step that needs no command before it.
func (p *printer) plain(st plan.Stage) (string, *emit.Cannot) {
	switch x := st.(type) {
	case *plan.Filter:
		return p.filter(prepared(x.Cond))
	case *plan.Extend:
		return p.extend(x)
	case *plan.Project:
		return p.project(x)
	case *plan.Aggregate:
		if own, ok := p.accum(x); ok {
			return own, nil
		}
		return p.aggregation(x)
	case *plan.Pivot:
		return p.pivot(x)
	case *plan.Totals:
		return p.totals(x)
	case *plan.Transaction:
		return p.transactionStage(x)
	case *plan.BagUnpack:
		return p.bagUnpack(x)
	case *plan.MakeSeries:
		return p.makeSeries(x)
	case *plan.MvApply:
		return p.mvApply(x)
	case *plan.TopNested:
		return p.topNested(x)
	case *plan.MapSearch:
		return p.mapStage(x)
	case *plan.AnomalyDetection:
		return p.anomalyDetection(x)
	case *plan.Transpose:
		return p.transpose(x)
	case *plan.FillNull:
		return p.fillNull(x)
	case *plan.Tstats:
		return p.tstatsStage(x)
	case *plan.TopValues:
		return p.topValues(x)
	case *plan.Makemv:
		return p.makemv(x)
	case *plan.Bucket:
		return p.bucket(x)
	case *plan.Untable:
		return p.untable(x)
	case *plan.Cluster:
		return p.cluster(x)
	case *plan.Trendline:
		return p.trendline(x)
	case *plan.Mstats:
		return p.mstats(x)
	case *plan.Foreach:
		return p.foreach(x)
	case *plan.Gentimes:
		return p.gentimes(x)
	case *plan.Predict:
		return p.predict(x)
	case *plan.Kmeans:
		return p.kmeans(x)
	case *plan.Xyseries:
		return p.xyseries(x)
	case *plan.OutputLookup:
		return p.outputLookup(x)
	case *plan.OutputCSV:
		return p.outputCSV(x)
	case *plan.Format:
		return p.format(x)
	case *plan.Sort:
		// The reverse of the order there is, with the rows without the key
		// first, where sort does not put them.
		if o := p.orderHere(); o.state == sorted && o.lost < 0 && o.expanded == 0 && sameKeys(x.Keys, reversed(o.keys)) && slices.ContainsFunc(x.Keys, p.unplaced) {
			return "reverse", nil
		}
		return p.ordered(x.Span, x.Keys, "0")
	case *plan.Top:
		if strings.Trim(x.N, "0") == "" {
			return "head " + x.N, nil
		}
		// Behind an expansion head and tail take the first and last items, not
		// the first by a column.
		if o := p.orderHere(); o.lost < 0 && o.expanded == 0 {
			// The first events by time are head and tail of the search's order.
			if key, ok := timeKey(x.Keys, o.time); ok && o.state == inSearchOrder {
				if key.Desc {
					return "head " + x.N, nil
				}
				return "tail " + x.N, nil
			}
			// The first rows of the reverse order are the tail of the order.
			if o.state == sorted && sameKeys(x.Keys, reversed(o.keys)) {
				return "tail " + x.N, nil
			}
		}
		return p.ordered(x.Span, x.Keys, x.N)
	case *plan.Limit:
		if end, ok := p.sequenceEnd(); ok {
			return p.sequenceLimit(x, end)
		}
		if x.Tail {
			// tail gives the rows "in reverse order, starting at the end of
			// the result set"; where they have an order it is set again. SPL's
			// own tail behind an expansion stands as it is.
			if o := p.orderHere(); o.state == sorted && o.lost < 0 && (p.foreign() || o.expanded == 0) {
				again, no := p.ordered(x.Span, append([]plan.SortKey(nil), o.keys...), "0")
				if no != nil {
					return "", no
				}
				return "tail " + x.N + "\n| " + again, nil
			}
			return "tail " + x.N, nil
		}
		return "head " + x.N, nil
	case *plan.Dedup:
		return p.dedup(x)
	case *plan.Join:
		return p.join(x)
	case *plan.Union:
		return p.union(x)
	case *plan.Lookup:
		return p.lookup(x)
	case *plan.Extract:
		return p.extract(x)
	case *plan.Expand:
		if len(x.Fields) > 0 {
			if p.foreign() {
				p.note(x.Span, "result-shape", fmt.Sprintf("SPL's mvexpand expands one field; the parallel mv-expand of %s is written as the expansion of %s only.", strings.Join(x.Fields, ", "), x.Fields[0]))
			}
			return "mvexpand " + column(x.Fields[0]), nil
		}
		return "mvexpand " + column(x.Field), nil
	case *plan.Sequence:
		return p.sequence(x)
	case *plan.Opaque:
		if x.Lang == plan.SPL {
			return x.Text, nil
		}
		return "", emit.No(x.Reason, x.What)
	}
	return "", emit.No(plan.NotMapped, "step")
}

func (p *printer) sortKeys(span plan.Span, keys []plan.SortKey) (string, *emit.Cannot) {
	out := make([]string, len(keys))
	for i, k := range keys {
		name := ""
		switch x := k.Value.(type) {
		case *plan.Field:
			name = column(x.Name)
			if p.unplaced(k) {
				p.note(span, plan.NoteRowOrder, "SPL puts rows without the sort field last.")
			}
		case *plan.EventTime:
			name = timeField
		case *plan.Call:
			f, ok := fieldArgument(x)
			if !ok || x.Fn != "" || x.Lang != plan.SPL {
				return "", emit.No(plan.NotMapped, "sort-expression")
			}
			name = x.Native + "(" + column(f) + ")"
		default:
			return "", emit.No(plan.NotMapped, "sort-expression")
		}
		if k.Desc {
			name = "-" + name
		}
		out[i] = name
	}
	return strings.Join(out, ", "), nil
}

// unplaced reports whether a sort key asks for the rows without the value to
// come first: SPL sorts them last, so a key before it says whether the value
// is there.
func (p *printer) unplaced(k plan.SortKey) bool {
	f, ok := k.Value.(*plan.Field)
	// A field filled on the way has no rows without it, which a reading of
	// the text cannot know: the place is said all the same.
	return ok && k.Nulls == plan.NullsFirst && (p.stages == nil || p.at >= len(p.came) || !plan.Present(p.came, p.at, f.Name) || filledBefore(p.came[:p.at], f.Name))
}

// placed puts before each such key the key of its place.
func (p *printer) placed(span plan.Span, keys []plan.SortKey) []plan.SortKey {
	var out []plan.SortKey
	for _, k := range keys {
		if p.unplaced(k) {
			there := []plan.Expr{&plan.IsNull{Span: span, X: k.Value},
				&plan.Lit{Span: span, Kind: plan.Int, Text: "0"}, &plan.Lit{Span: span, Kind: plan.Int, Text: "1"}}
			if k.Desc {
				there[1], there[2] = there[2], there[1]
			}
			out = append(out, plan.SortKey{Value: &plan.Call{Span: span, Fn: plan.FnIf, Args: there}, Desc: k.Desc, Nulls: plan.NullsLast})
			k.Nulls = plan.NullsLast
		}
		out = append(out, k)
	}
	return out
}

// ordered writes sort, computing first the keys that are not fields.
func (p *printer) ordered(span plan.Span, keys []plan.SortKey, count string) (string, *emit.Cannot) {
	var before, names []string
	keys = p.placed(span, keys)
	for i, key := range keys {
		operand, wrapper := sortOperand(key.Value)
		kind := p.kinds.of(operand)
		// Foreign truth values are encoded as the nonnumeric strings true
		// and false, whose automatic order is also lexical.
		if wrapper == "" && (kind == textKind || p.foreign() && kind == truthKind) {
			wrapper = "str"
		}
		switch operand.(type) {
		case *plan.Field, *plan.EventTime:
		default:
			name := p.unused("sort_key")
			if i > 0 {
				name = p.unused("sort_key_" + strconv.Itoa(i+1))
			}
			step, no := p.extend(&plan.Extend{Span: span, Sets: []plan.Assign{{Span: span, Name: name, Value: operand}}})
			if no != nil {
				return "", no
			}
			before, names = append(before, step), append(names, column(name))
			operand = &plan.Field{Span: span, Name: name}
		}
		key.Value = operand
		if wrapper != "" {
			key.Value = sortCall(wrapper, operand)
		}
		keys[i] = key
	}
	text, no := p.sortKeys(span, keys)
	if no != nil {
		return "", no
	}
	lines := append(before, "sort "+count+" "+text)
	if names != nil {
		lines = append(lines, "fields - "+strings.Join(names, " "))
	}
	return strings.Join(lines, p.br()), nil
}

func fieldArgument(c *plan.Call) (string, bool) {
	if len(c.Args) != 1 {
		return "", false
	}
	switch x := c.Args[0].(type) {
	case *plan.Field:
		return x.Name, true
	case *plan.EventTime:
		return plan.TimeName, true
	}
	return "", false
}

// fieldName names the field a value reads, when it only reads one.
func fieldName(e plan.Expr) (string, bool) {
	switch x := e.(type) {
	case *plan.Field:
		return x.Name, true
	case *plan.EventTime:
		return plan.TimeName, true
	}
	return "", false
}

// fillValue reports an extend that only fills missing fields with one value.
func fillValue(x *plan.Extend) (*plan.Lit, []string, bool) {
	var value *plan.Lit
	var names []string
	for _, set := range x.Sets {
		c, ok := set.Value.(*plan.Call)
		if !ok || c.Fn != plan.FnCoalesce || c.Native != nativeFillnull && c.Native != nativeTstatsFillnull || len(c.Args) != 2 {
			return nil, nil, false
		}
		f, ok := fieldName(c.Args[0])
		lit, isLit := c.Args[1].(*plan.Lit)
		if !ok || f != set.Name || !isLit || lit.Kind != plan.String && !number(lit) ||
			value != nil && (value.Kind != lit.Kind || value.Text != lit.Text) {
			return nil, nil, false
		}
		value, names = lit, append(names, column(f))
	}
	return value, names, value != nil && !x.Sequential
}

// convertFunctions are the conversions that only convert says.
var convertFunctions = map[string]bool{"num": true, "auto": true, "memk": true, "rmunit": true, "rmcomma": true, "dur2sec": true, "mstime": true, "none": true}

// converted writes an extend read from convert as convert again.
func converted(x *plan.Extend) (string, bool) {
	format, parts, written := "", []string{}, map[string]bool{}
	sequential := false
	for _, set := range x.Sets {
		c, ok := set.Value.(*plan.Call)
		if !ok || c.Lang != plan.SPL || len(c.Args) == 0 {
			return "", false
		}
		native := strings.ToLower(c.Native)
		switch {
		case c.Fn == plan.FnFormatTime && native == "ctime" || c.Fn == plan.FnParseTime && native == "mktime":
			l, ok := c.Args[len(c.Args)-1].(*plan.Lit)
			if !ok || len(c.Args) != 2 || format != "" && format != l.Text {
				return "", false
			}
			format = l.Text
		case c.Fn == "" && len(c.Args) == 1 && convertFunctions[native]:
		default:
			return "", false
		}
		subject, ok := fieldName(c.Args[0])
		if !ok {
			return "", false
		}
		text := c.Native + "(" + column(subject) + ")"
		if set.Name != subject {
			text += " AS " + column(set.Name)
		}
		sequential = sequential || written[subject]
		written[set.Name] = true
		parts = append(parts, text)
	}
	if len(parts) == 0 || sequential != x.Sequential {
		return "", false
	}
	head := "convert "
	if format != "" && format != convertTime {
		head += "timeformat=" + quote(format) + " "
	}
	return head + strings.Join(parts, ", "), true
}

// inputs gives assignments that read copies of the fields earlier ones set,
// so that eval sees what one step over the input would, with the steps that
// make the copies and their names.
func (p *printer) inputs(sets []plan.Assign) (out []plan.Assign, steps, names []string) {
	written, kept := map[string]bool{}, map[string]string{}
	for _, set := range sets {
		set.Value = plan.Map(set.Value, func(e plan.Expr) plan.Expr {
			name, ok := fieldName(e)
			if !ok || !written[name] {
				return e
			}
			if kept[name] == "" {
				kept[name] = p.unused("source_" + strings.TrimLeft(spelledName(name), "_"))
				steps = append(steps, "eval "+reference(kept[name])+"="+reference(name))
				names = append(names, column(kept[name]))
			}
			return &plan.Field{Span: e.Pos(), Name: kept[name]}
		})
		out = append(out, set)
		written[set.Name] = true
	}
	return out, steps, names
}

// conflicts reports whether a later assignment reads a field an earlier one
// sets, so that eval would give another result than one step over the input.
func conflicts(sets []plan.Assign) bool {
	return plan.AssignmentsConflict(sets)
}

// captured writes field=extract(source, regex, group) as rex.
func captured(set plan.Assign) (string, bool) {
	c, ok := set.Value.(*plan.Call)
	if !ok || c.Fn != plan.FnExtract || len(c.Args) != 3 || !groupName.MatchString(set.Name) {
		return "", false
	}
	source := c.Args[0]
	// rex reads the text of a field as it is.
	if text, ok := source.(*plan.Call); ok && text.Fn == plan.FnToString && len(text.Args) == 1 {
		source = text.Args[0]
	}
	from, field := fieldName(source)
	expression, a := c.Args[1].(*plan.Lit)
	group, b := intValue(c.Args[2])
	if !field || from == set.Name || !a || !b || expression.Kind != plan.String || namedGroup.MatchString(expression.Text) {
		return "", false
	}
	named := "(?<" + set.Name + ">" + expression.Text + ")"
	if group > 0 {
		if named, ok = nameGroup(expression.Text, set.Name, group); !ok {
			return "", false
		}
	}
	return "rex field=" + column(from) + " " + quote(named), true
}

// extracting writes an extend with extractions one assignment at a time.
func (p *printer) extracting(x *plan.Extend) (string, bool, *emit.Cannot) {
	found := false
	for _, set := range x.Sets {
		c, ok := set.Value.(*plan.Call)
		found = found || ok && c.Fn == plan.FnExtract
	}
	if !found || !x.Sequential && conflicts(x.Sets) {
		return "", false, nil
	}
	var lines []string
	for _, set := range x.Sets {
		text, ok := captured(set)
		if ok {
			if p.foreign() && !p.fresh(set.Name) {
				p.note(set.Span, "missing-values", "Without a match rex leaves "+set.Name+" as it was; the source empties it.")
			}
		} else {
			v, no := p.value(set.Value)
			if no != nil {
				return "", true, no
			}
			text = "eval " + reference(set.Name) + "=" + v.text
		}
		lines = append(lines, text)
	}
	return strings.Join(lines, p.br()), true, nil
}

// fresh reports whether no earlier stage names the field.
func (p *printer) fresh(name string) bool {
	if p.stages == nil {
		return false
	}
	for _, st := range p.stages[:p.at] {
		names, _ := plan.Defines(st)
		for _, n := range names {
			if n == name {
				return false
			}
		}
	}
	return true
}

func (p *printer) extend(x *plan.Extend) (string, *emit.Cannot) {
	if text, ok, no := p.lifting(x); ok {
		return text, no
	}
	if text, ok, no := p.allMatches(x); ok {
		return text, no
	}
	if text, ok, no := p.extracting(x); ok {
		return text, no
	}
	if len(x.Sets) == 0 {
		return "", emit.No(plan.NotMapped, "extend")
	}
	if value, names, ok := fillValue(x); ok {
		text := value.Text
		if value.Kind == plan.String {
			text = quote(text)
		}
		return "fillnull value=" + text + " " + strings.Join(names, " "), nil
	}
	if text, ok := converted(x); ok {
		return text, nil
	}
	if !x.Sequential && len(x.Sets) == 1 {
		set := x.Sets[0]
		if c, ok := set.Value.(*plan.Call); ok && c.Fn == plan.FnBin && len(c.Args) == 2 {
			from, field := fieldName(c.Args[0])
			size, sized := spanOf(c.Args[1])
			if field && sized {
				text := "bin span=" + size + " " + column(from)
				if set.Name != from {
					text += " AS " + column(set.Name)
				}
				return text, nil
			}
		}
		if input, path, ok := jsonPath(set.Value); ok && !extracted(set.Value) {
			if from, field := fieldName(input); field && !(p.foreign() && p.kinds.of(input) == xmlKind) {
				text := "spath input=" + column(from) + " path=" + word(path)
				if set.Name != path {
					text += " output=" + column(set.Name)
				}
				return text, nil
			}
		}
	}
	if !x.Sequential && len(x.Sets) == 1 {
		if at, ok := x.Sets[0].Value.(*plan.Index); ok {
			if from, path, _, no := p.xmlPath(at); no == nil && path != "" {
				if name, field := fieldName(from); field {
					p.xmlNote(at.Span)
					return "spath input=" + column(name) + " path=" + word(path) + " output=" + column(x.Sets[0].Name), nil
				}
			}
		}
	}
	sets := x.Sets
	var before, after []string
	if !x.Sequential && conflicts(sets) {
		var kept []string
		sets, before, kept = p.inputs(sets)
		after = []string{"fields - " + strings.Join(kept, " ")}
	}
	parts := make([]string, len(sets))
	for i, set := range sets {
		v, no := p.value(set.Value)
		if no != nil {
			return "", no
		}
		parts[i] = reference(set.Name) + "=" + v.text
	}
	lines := append(append(before, "eval "+strings.Join(parts, ", ")), after...)
	return strings.Join(lines, p.br()), nil
}

func (p *printer) project(x *plan.Project) (string, *emit.Cannot) {
	if len(x.Cols) == 0 {
		return "", emit.No(plan.NotMapped, "project")
	}
	var names []string
	for _, c := range x.Cols {
		// A column list reads an asterisk as a wildcard, also in quotes.
		if !c.Glob && x.Mode != plan.Rename && c.Name != "*" && strings.Contains(c.Name, "*") {
			p.note(x.Span, "function-nuance", "SPL reads * in a column list as a wildcard: every column the name "+c.Name+" matches is meant, not only the column of that name.")
		}
		names = append(names, column(c.Name))
	}
	switch x.Mode {
	case plan.Drop:
		return "fields - " + strings.Join(names, " "), nil
	case plan.Reorder:
		if slices.Contains(names, "*") {
			// The others are named already.
			return "table " + strings.Join(names, " "), nil
		}
		return "table " + strings.Join(names, " ") + " *", nil
	case plan.Keep:
		var computed []plan.Assign
		for _, c := range x.Cols {
			if c.From != nil && !sameField(c.From, c.Name) {
				computed = append(computed, plan.Assign{Span: c.Span, Name: c.Name, Value: c.From})
			}
		}
		text := "table " + strings.Join(names, " ")
		if computed == nil {
			return text, nil
		}
		var before []string
		if conflicts(computed) {
			computed, before, _ = p.inputs(computed)
		}
		// table drops the copies made for the assignments.
		eval, no := p.extend(&plan.Extend{Span: x.Span, Sequential: true, Sets: computed})
		return strings.Join(append(before, eval, text), p.br()), no
	case plan.Rename:
		sources, parts := map[string]bool{}, []string{}
		for _, c := range x.Cols {
			from, ok := fieldName(c.From)
			if !ok {
				return "", emit.No(plan.NotMapped, "rename")
			}
			// A field renamed to its own name stays as it is.
			if from == c.Name {
				continue
			}
			sources[from] = true
			parts = append(parts, column(from)+" AS "+column(c.Name))
		}
		// SPL renames one pair after the other.
		for i, c := range x.Cols {
			if from, _ := fieldName(c.From); from != c.Name && sources[c.Name] && i < len(x.Cols)-1 {
				return "", emit.No(plan.NotMapped, "rename")
			}
		}
		if len(parts) == 0 {
			return "", nil
		}
		return "rename " + strings.Join(parts, ", "), nil
	}
	return "", emit.No(plan.NotMapped, "project")
}

func (p *printer) dedup(x *plan.Dedup) (string, *emit.Cannot) {
	parts := []string{"dedup"}
	if x.N != "" {
		parts = append(parts, x.N)
	}
	if len(x.Keys) == 0 {
		return "", emit.No(plan.NotMapped, "dedup")
	}
	for _, k := range x.Keys {
		name, ok := fieldName(k)
		if !ok {
			return "", emit.No(plan.NotMapped, "dedup")
		}
		if !slices.Contains(parts, column(name)) {
			parts = append(parts, column(name))
		}
	}
	if x.KeepMissing {
		parts = append(parts, "keepempty=true")
	}
	return strings.Join(parts, " "), nil
}

// marker is the field that tells which rows found a match in a join.
const marker = "matched"

func (p *printer) join(x *plan.Join) (string, *emit.Cannot) {
	what := "join-" + string(x.Kind)
	if len(x.Keys) == 0 || x.Right == nil {
		return "", emit.No(plan.NotMapped, what)
	}
	var keys, equal []string
	for _, k := range x.Keys {
		keys = append(keys, column(k.Left))
		if k.Left != k.Right {
			equal = append(equal, reference(k.Left)+"="+reference(k.Right))
		}
	}
	left := &plan.Pipeline{Span: x.Span, Source: p.from, Stages: slices.Clone(p.came[:p.at])}
	sub, no := p.pipeline(x.Right)
	if no != nil {
		return "", no
	}
	if equal != nil {
		sub += " | eval " + strings.Join(equal, ", ")
	}
	var before, after []string
	options := ""
	max := ""
	if !x.FirstMatch {
		max = " max=0"
	}
	switch x.Kind {
	case plan.JoinFullOuter:
		missing, no := p.rightOnly(x, left, keys, sub)
		if no != nil {
			return "", no
		}
		options = " type=left" + max
		after = []string{missing}
	case plan.JoinInner:
		options = max
	case plan.JoinLeftOuter:
		options = " type=left" + max
	case plan.JoinInnerUnique:
		before = []string{"dedup " + strings.Join(keys, " ")}
		options = max
	case plan.JoinLeftSemi, plan.JoinLeftAnti:
		test := "isnotnull"
		if x.Kind == plan.JoinLeftAnti {
			test = "isnull"
		}
		options = " type=left"
		found := p.unused(marker)
		sub += " | eval " + found + "=1 | table " + strings.Join(append(append([]string(nil), keys...), found), " ")
		after = []string{"where " + test + "(" + found + ")", "fields - " + found}
	default:
		return "", emit.No(plan.NotMapped, what)
	}
	if p.foreign() {
		p.note(x.Span, "result-limit", "A subsearch of join returns at most 50,000 rows.")
		if note, ok := p.joinNotes[x.Span]; ok && note != "" {
			p.note(x.Span, "function-nuance", note)
		} else if !ok && len(after) == 0 {
			p.note(x.Span, "function-nuance", cmp.Or(bothSides[x.Kind], rightWins))
		}
	}
	text := "join" + options + " " + strings.Join(keys, ", ") + " [" + sub + "]"
	return strings.Join(append(append(before, text), after...), p.br()), nil
}

// rightOnly writes the rows of the right side of a full outer join that no row
// of the left side matches: join itself keeps only those of the left.
func (p *printer) rightOnly(x *plan.Join, rows *plan.Pipeline, keys []string, sub string) (string, *emit.Cannot) {
	left, no := p.pipeline(rows)
	if no != nil {
		return "", no
	}
	found := p.unused(marker)
	drop := []string{found}
	for i, k := range x.Keys {
		if k.Left != k.Right {
			drop = append(drop, keys[i])
		}
	}
	p.note(x.Span, "function-nuance", "A row that only the right side has is added by append; it has the columns of the right side only, so the left side's columns are absent (null in Kusto); where both sides call the key by one name it stands in that column.")
	return "append [" + sub + " | join type=left " + strings.Join(keys, ", ") + " [" + left + " | eval " + found + "=1 | table " +
		strings.Join(append(slices.Clone(keys), found), " ") + "] | where isnull(" + found + ") | fields - " + strings.Join(once(drop), " ") + "]", nil
}

func (p *printer) union(x *plan.Union) (string, *emit.Cannot) {
	// Every table cannot be enumerated: append searches every index, and the
	// source column holds the index name where the query asks for one.
	if x.AllTables {
		text := "append [search index=*]"
		if x.SourceColumn != "" {
			text = "append [search index=* | eval " + column(x.SourceColumn) + "=_index]"
		}
		if p.foreign() {
			p.note(x.Span, "result-shape", "Kusto's union * takes every table in the database; SPL's append [search index=*] adds every index behind the placeholder source, and _index holds the index name, not the table name.")
		}
		return text, nil
	}
	var subs []string
	for _, b := range x.Branches {
		branch := b
		if x.SourceColumn != "" {
			table, ok := branchTable(b)
			if !ok {
				return "", emit.No(plan.NotMapped, "union-source")
			}
			copied := *b
			copied.Stages = append([]plan.Stage{&plan.Extend{Span: x.Span, Sets: []plan.Assign{{Span: x.Span, Name: x.SourceColumn, Value: &plan.Lit{Span: x.Span, Kind: plan.String, Text: table}}}}}, b.Stages...)
			branch = &copied
		}
		text, no := p.pipeline(branch)
		if no != nil {
			return "", no
		}
		subs = append(subs, "["+text+"]")
	}
	if len(subs) == 0 {
		return "", emit.No(plan.NotMapped, "union")
	}
	if p.foreign() {
		p.note(x.Span, "result-limit", "A subsearch returns at most 50,000 rows.")
		if x.SourceColumn != "" {
			p.note(x.Span, "result-shape", "SPL's append/union has no withsource option; the source column is set by eval in each branch.")
		}
	}
	if len(subs) == 1 {
		return "append " + subs[0], nil
	}
	return "union " + strings.Join(subs, " "), nil
}

// branchTable names the table a union branch reads, when it reads one.
func branchTable(b *plan.Pipeline) (string, bool) {
	if b == nil || b.Source == nil || b.Source.Kind != plan.SourceNamed || len(b.Source.Names) != 1 {
		return "", false
	}
	return b.Source.Names[0], true
}

func (p *printer) lookup(x *plan.Lookup) (string, *emit.Cannot) {
	if x.Right != nil {
		right := x.Right
		if x.Out != nil {
			keep := &plan.Project{Span: x.Span, Mode: plan.Keep}
			for _, k := range x.Keys {
				keep.Cols = append(keep.Cols, plan.Col{Name: k.Right})
			}
			keep.Cols = append(keep.Cols, x.Out...)
			copied := *right
			copied.Stages = append(append([]plan.Stage(nil), right.Stages...), keep)
			right = &copied
		}
		return p.join(&plan.Join{Span: x.Span, Kind: plan.JoinLeftOuter, Keys: x.Keys, Right: right})
	}
	if x.Table == "" || len(x.Keys) == 0 {
		return "", emit.No(plan.NotMapped, "lookup")
	}
	var keys, out []string
	for _, k := range x.Keys {
		text := column(k.Right)
		if k.Left != k.Right {
			text += " AS " + column(k.Left)
		}
		keys = append(keys, text)
	}
	text := "lookup " + column(x.Table) + " " + strings.Join(keys, ", ")
	for _, c := range x.Out {
		from := c.Name
		if c.From != nil {
			name, ok := fieldName(c.From)
			if !ok {
				return "", emit.No(plan.NotMapped, "lookup")
			}
			from = name
		}
		item := column(from)
		if from != c.Name {
			item += " AS " + column(c.Name)
		}
		out = append(out, item)
	}
	if out != nil {
		text += " OUTPUT " + strings.Join(out, ", ")
	}
	return text, nil
}

var groupName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// nameGroups writes the names into the capture groups of an expression that
// has one unnamed group per name.
func nameGroups(expression string, names []string) (string, bool) {
	var b strings.Builder
	n, class := 0, false
	for i := 0; i < len(expression); i++ {
		c := expression[i]
		b.WriteByte(c)
		switch {
		case c == '\\' && i+1 < len(expression):
			i++
			b.WriteByte(expression[i])
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '(' && !strings.HasPrefix(expression[i+1:], "?"):
			if n >= len(names) {
				return "", false
			}
			b.WriteString("?<" + names[n] + ">")
			n++
		}
	}
	return b.String(), n == len(names)
}

// nameGroup names the n-th capture group of an expression.
func nameGroup(expression, name string, n int) (string, bool) {
	seen, class := 0, false
	for i := 0; i < len(expression); i++ {
		switch c := expression[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '(' && !strings.HasPrefix(expression[i+1:], "?"):
			if seen++; seen == n {
				return expression[:i+1] + "?<" + name + ">" + expression[i+1:], true
			}
		}
	}
	return "", false
}

func (p *printer) extract(x *plan.Extract) (string, *emit.Cannot) {
	from := "_raw"
	if _, anyField := x.From.(*plan.AnyField); !anyField {
		name, ok := fieldName(x.From)
		if !ok {
			return "", emit.No(plan.NotMapped, "extract")
		}
		from = name
	}
	for _, n := range x.Names {
		if !groupName.MatchString(n) {
			return "", emit.No(plan.NotMapped, "extract")
		}
	}
	var named []string
	for _, m := range namedGroup.FindAllStringSubmatch(x.Regex, -1) {
		named = append(named, m[1])
	}
	expression := x.Regex
	if strings.Join(named, ",") != strings.Join(x.Names, ",") {
		ok := false
		if expression, ok = nameGroups(x.Regex, x.Names); !ok || named != nil {
			return "", emit.No(plan.NotMapped, "extract")
		}
	}
	text := "rex "
	if from != "_raw" {
		text += "field=" + column(from) + " "
	}
	return text + quote(expression), nil
}

// extracted reports members read by json_extract, which is written back as it
// is and not as spath.
func extracted(e plan.Expr) bool { return parsedBy(e) == "json_extract" }

// spathCall reports members read by spath, which also reads XML.
func spathCall(e plan.Expr) bool { return parsedBy(e) == "spath" }

// parsedBy is the function whose text a member is read from.
func parsedBy(e plan.Expr) string {
	for {
		switch x := e.(type) {
		case *plan.Index:
			e = x.X
		case *plan.Call:
			if x.Fn == plan.FnParseJSON {
				return x.Native
			}
			return ""
		default:
			return ""
		}
	}
}

// consumed reports whether the columns a step is written with are gone after
// it or after a later step of its pipeline: an aggregation and a table leave
// out what they do not name.
func (p *printer) consumed(st plan.Stage) bool {
	pipe := find(p.w.Query().Root, func(x *plan.Pipeline) bool {
		for _, s := range x.Stages {
			if s == st {
				return true
			}
		}
		return false
	})
	later := []plan.Stage{st}
	if pipe != nil {
		for i, s := range pipe.Stages {
			if s == st {
				later = pipe.Stages[i:]
			}
		}
	}
	for _, s := range later {
		switch x := s.(type) {
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				return true
			}
		case *plan.Project:
			if x.Mode == plan.Keep {
				return true
			}
		}
	}
	return false
}

// filledBefore reports a field that an earlier step filled for the rows
// without it, as its fillnull reads back.
func filledBefore(stages []plan.Stage, name string) bool {
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Aggregate:
			for _, k := range x.Keys {
				if _, ok := filled(k); ok && k.Name == name {
					return true
				}
			}
		case *plan.Extend:
			if _, names, ok := fillValue(x); ok && slices.Contains(names, column(name)) {
				return true
			}
		}
	}
	return false
}
