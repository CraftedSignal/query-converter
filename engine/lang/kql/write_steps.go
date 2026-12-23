package kql

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const lineBreak = "\n| "

// writeStep writes the stages of one source step, one line each.
func writeStep(group []plan.Stage, w *emit.Writer) (string, *emit.Cannot) {
	var lines []string
	for _, st := range group {
		c := newSpeller(w)
		out, no := c.stage(st)
		if no == nil {
			no = c.no
		}
		if no != nil {
			return "", no
		}
		lines = append(lines, out...)
	}
	return strings.Join(lines, lineBreak), nil
}

func line(text string) ([]string, *emit.Cannot) { return []string{text}, nil }

func (c *speller) stage(st plan.Stage) ([]string, *emit.Cannot) {
	switch x := st.(type) {
	case *plan.Filter:
		return line("where " + c.condition(x.Cond).String())
	case *plan.Extend:
		return c.extend(x)
	case *plan.Project:
		return c.project(x)
	case *plan.Aggregate:
		return c.aggregate(x)
	case *plan.Sort:
		return line("sort by " + c.sortKeys(x.Keys))
	case *plan.Limit:
		if x.Tail {
			return nil, emit.No(plan.NotMapped, "tail")
		}
		return line("take " + x.N)
	case *plan.Top:
		// KQL top takes one key.
		if len(x.Keys) != 1 && !c.own {
			return []string{"sort by " + c.sortKeys(x.Keys), "take " + x.N}, nil
		}
		return line("top " + x.N + " by " + c.sortKeys(x.Keys))
	case *plan.Dedup:
		return c.dedup(x)
	case *plan.Join:
		return c.join(x)
	case *plan.Union:
		parts := make([]string, len(x.Branches))
		for i, b := range x.Branches {
			part, no := branch(b, c.w)
			if no != nil {
				return nil, no
			}
			parts[i] = part
		}
		return line("union " + strings.Join(parts, ", "))
	case *plan.Lookup:
		return c.lookup(x)
	case *plan.Extract:
		return c.extract(x)
	case *plan.Expand:
		return line("mv-expand " + columnName(x.Field))
	case *plan.Sequence:
		return nil, emit.No(plan.NotMapped, "sequence")
	}
	return nil, emit.No(plan.NotMapped, "step")
}

func (c *speller) assign(name string, value plan.Expr) string {
	return columnName(name) + " = " + c.value(value)
}

// extend writes assignments; where a later value of a sequential step reads an
// earlier one, a new line starts.
func (c *speller) extend(x *plan.Extend) ([]string, *emit.Cannot) {
	var lines, items []string
	set := map[string]bool{}
	flush := func() {
		if len(items) > 0 {
			lines = append(lines, "extend "+strings.Join(items, ", "))
			items, set = nil, map[string]bool{}
		}
	}
	for _, a := range x.Sets {
		if x.Sequential {
			for _, name := range plan.Reads(a.Value) {
				if set[name] {
					flush()
					break
				}
			}
			if set[a.Name] {
				flush()
			}
		}
		items = append(items, c.assign(a.Name, a.Value))
		set[a.Name] = true
	}
	flush()
	if len(lines) == 0 {
		return nil, emit.No(plan.NotMapped, "extend")
	}
	return lines, nil
}

// assignsTime reports whether the KQL step names one of its own columns like
// the event time: the name then stays an ordinary column, so the assignment is
// written again.
func (c *speller) assignsTime(span plan.Span, name string) bool {
	if !c.own || name != eventTimeNames[0] && name != eventTimeNames[1] {
		return false
	}
	return regexp.MustCompile(`(^|[^\w.])` + name + `\s*=[^=~]`).MatchString(c.w.Text(span))
}

// globPattern matches the name patterns that can be written without brackets.
var globPattern = regexp.MustCompile(`^[\p{L}\p{N}_*.]+$`)

func (c *speller) project(x *plan.Project) ([]string, *emit.Cannot) {
	command := map[plan.ProjectMode]string{plan.Keep: "project", plan.Drop: "project-away", plan.Rename: "project-rename", plan.Reorder: "project-reorder"}[x.Mode]
	globs, computed := false, false
	for _, col := range x.Cols {
		globs = globs || col.Glob
		computed = computed || col.From != nil
	}
	if x.Mode == plan.Keep && globs {
		if computed {
			return nil, emit.No(plan.NotMapped, "project")
		}
		command = "project-keep"
	}
	var items []string
	for _, col := range x.Cols {
		switch {
		case col.Glob:
			if x.Mode == plan.Rename && !c.own {
				// KQL renames columns it can name, one by one.
				return nil, emit.No(plan.NoEquivalent, "wildcard-rename")
			}
			if x.Mode == plan.Rename || !globPattern.MatchString(col.Name) {
				return nil, emit.No(plan.NotMapped, command)
			}
			items = append(items, col.Name)
		case x.Mode == plan.Rename:
			from, ok := col.From.(*plan.Field)
			if !ok {
				return nil, emit.No(plan.NotMapped, command)
			}
			items = append(items, columnName(col.Name)+" = "+c.field(from.Name))
		case col.From == nil:
			item := columnName(col.Name)
			if c.assignsTime(x.Span, col.Name) {
				item += " = " + item
			}
			items = append(items, item)
		case x.Mode != plan.Keep:
			return nil, emit.No(plan.NotMapped, command)
		default:
			// A member path alone names its column with underscores.
			if f, ok := col.From.(*plan.Field); ok && f.Name != col.Name && strings.ReplaceAll(f.Name, ".", "_") == col.Name && c.field(f.Name) == f.Name {
				items = append(items, f.Name)
				continue
			}
			items = append(items, c.assign(col.Name, col.From))
		}
	}
	if command == "" || len(items) == 0 {
		return nil, emit.No(plan.NotMapped, "project")
	}
	return line(command + " " + strings.Join(items, ", "))
}

// sortKeys writes keys; "nulls" only where the place differs from KQL's.
func (c *speller) sortKeys(keys []plan.SortKey) string {
	out := make([]string, len(keys))
	for i, key := range keys {
		direction, usual := " asc", plan.NullsFirst
		if key.Desc {
			direction, usual = " desc", plan.NullsLast
		}
		out[i] = c.value(key.Value) + direction
		switch {
		case key.Nulls == plan.NullsDefault || key.Nulls == usual:
		case key.Nulls == plan.NullsFirst:
			out[i] += " nulls first"
		default:
			out[i] += " nulls last"
		}
	}
	return strings.Join(out, ", ")
}

// presentAt reports whether the field is known to have a value at this step of
// the root pipeline.
func (c *speller) presentAt(st plan.Stage, name string) bool {
	stages := c.w.Query().Root.Stages
	for i, have := range stages {
		if have == st {
			return plan.Present(stages, i, name)
		}
	}
	return false
}

// keyGuards drops the rows without a key, for a step of another language that
// does so: KQL keeps them as a group of their own.
func (c *speller) keyGuards(st plan.Stage, keys []plan.Key) []string {
	var lines []string
	for _, key := range keys {
		value := key.Value
		if value == nil {
			value = plan.F(key.Name)
		}
		reads := plan.Reads(value)
		known := len(reads) > 0
		for _, name := range reads {
			known = known && c.presentAt(st, name)
		}
		if !known {
			lines = append(lines, "where "+c.hasValue(value).String())
		}
	}
	return lines
}

func (c *speller) key(key plan.Key) string {
	if key.Value == nil {
		return columnName(key.Name)
	}
	value := c.value(key.Value)
	// KQL names a column read, converted or binned after that column.
	source := key.Value
	if call, ok := source.(*plan.Call); ok && len(call.Args) > 0 {
		switch call.Fn {
		case plan.FnBin, plan.FnToString, plan.FnToInt, plan.FnToNumber, plan.FnToTime:
			source = call.Args[0]
		}
	}
	own := ""
	switch f := source.(type) {
	case *plan.Field:
		own = strings.ReplaceAll(f.Name, ".", "_")
	case *plan.EventTime:
		own = c.eventTime(f)
	}
	if own == key.Name && own != "" {
		return value
	}
	return columnName(key.Name) + " = " + value
}

func (c *speller) aggregate(x *plan.Aggregate) ([]string, *emit.Cannot) {
	if x.Scope != plan.PerGroup {
		return nil, emit.No(plan.NotMapped, "aggregate")
	}
	var lines []string
	if !x.KeepMissing {
		lines = c.keyGuards(x, x.Keys)
	}
	if len(x.Keys) == 0 && len(x.Aggs) == 1 {
		if a := x.Aggs[0]; a.Name == "Count" && a.Fn == plan.AggCount && len(a.Args) == 0 && a.Cond == nil {
			return append(lines, "count"), nil
		}
	}
	aggs := make([]string, len(x.Aggs))
	for i, a := range x.Aggs {
		call, no := c.agg(a)
		if no != nil {
			return nil, no
		}
		if a.Name != defaultName(call) || c.assignsTime(x.Span, a.Name) {
			call = columnName(a.Name) + " = " + call
		}
		aggs[i] = call
	}
	keys := make([]string, len(x.Keys))
	plain := true
	for i, key := range x.Keys {
		keys[i] = c.key(key)
		plain = plain && key.Value == nil
	}
	switch {
	case len(aggs) == 0 && len(keys) == 0:
		return nil, emit.No(plan.NotMapped, "aggregate")
	case len(aggs) == 0 && plain:
		return append(lines, "distinct "+strings.Join(keys, ", ")), nil
	}
	text := "summarize"
	if len(aggs) > 0 {
		text += " " + strings.Join(aggs, ", ")
	}
	if len(keys) > 0 {
		text += " by " + strings.Join(keys, ", ")
	}
	return append(lines, text), nil
}

// defaultName is the column KQL gives an aggregate written without one: the
// reader's own rule.
func defaultName(call string) string {
	q := Read("T | summarize " + call)
	if len(q.Root.Stages) > 0 {
		if a, ok := q.Root.Stages[0].(*plan.Aggregate); ok && len(a.Aggs) == 1 {
			return a.Aggs[0].Name
		}
	}
	return "\x00" // no name of its own
}

var aggregateSpelling = map[string]string{
	plan.AggDCount: "dcount", plan.AggSum: "sum", plan.AggAvg: "avg", plan.AggMin: "min", plan.AggMax: "max",
	plan.AggValues: "make_set", plan.AggList: "make_list", plan.AggAny: "take_any",
	plan.AggStdev: "stdev", plan.AggVariance: "variance",
}

var conditionalSpelling = map[string]string{
	plan.AggDCount: "dcountif", plan.AggSum: "sumif", plan.AggAvg: "avgif", plan.AggMin: "minif", plan.AggMax: "maxif",
	plan.AggValues: "make_set_if", plan.AggList: "make_list_if", plan.AggAny: "take_anyif",
	plan.AggStdev: "stdevif", plan.AggVariance: "varianceif",
}

func (c *speller) agg(a plan.Agg) (string, *emit.Cannot) {
	no := emit.No(plan.NotMapped, "fn:"+strings.ToLower(a.Native))
	if a.Fn != "" {
		no = emit.No(plan.NotMapped, "fn:"+a.Fn)
	}
	args := make([]string, len(a.Args))
	for i, arg := range a.Args {
		args[i] = c.value(arg)
	}
	call := func(name string, args ...string) (string, *emit.Cannot) {
		return name + "(" + strings.Join(args, ", ") + ")", nil
	}
	if a.Max != "" && a.Fn != plan.AggValues && a.Fn != plan.AggList {
		return "", no
	}
	switch a.Fn {
	case "":
		if !c.own || a.Cond != nil {
			return "", no
		}
		return call(a.Native, args...)
	case plan.AggEarliest, plan.AggLatest:
		// The earliest and latest event time are the smallest and largest.
		if len(a.Args) != 1 || a.Cond != nil {
			return "", no
		}
		if _, ok := a.Args[0].(*plan.EventTime); !ok {
			return "", no
		}
		if a.Fn == plan.AggEarliest {
			return call("min", args...)
		}
		return call("max", args...)
	case plan.AggCount:
		var tests []frag
		for _, arg := range a.Args {
			tests = append(tests, c.hasValue(arg))
		}
		if a.Cond != nil {
			tests = append(tests, c.condition(a.Cond))
		}
		if len(tests) == 0 {
			return call("count")
		}
		return call("countif", combine(lvlAnd, tests).String())
	case plan.AggPercentile:
		if len(args) != 2 || a.Cond != nil {
			return "", no
		}
		return call("percentile", args...)
	case plan.AggMedian:
		if len(args) != 1 || a.Cond != nil {
			return "", no
		}
		return call("percentile", args[0], "50")
	case plan.AggArgMax, plan.AggArgMin:
		if len(args) < 2 || a.Cond != nil {
			return "", no
		}
		name := "arg_max"
		if a.Fn == plan.AggArgMin {
			name = "arg_min"
		}
		return call(name, args...)
	}
	name := aggregateSpelling[a.Fn]
	if a.Cond != nil {
		name = conditionalSpelling[a.Fn]
	}
	if name == "" || len(args) != 1 {
		return "", no
	}
	if a.Cond != nil {
		args = append(args, c.condition(a.Cond).String())
	}
	if a.Max != "" {
		args = append(args, a.Max)
	}
	if a.Fn == plan.AggDCount && !c.own {
		c.w.Note(a.Span, "approximate-distinct", "KQL dcount estimates the number of distinct values.")
	}
	return call(name, args...)
}

// dedup keeps one row for each combination of keys.
func (c *speller) dedup(x *plan.Dedup) ([]string, *emit.Cannot) {
	if x.N != "" && x.N != "1" {
		return nil, emit.No(plan.NotMapped, "dedup")
	}
	keys := make([]plan.Key, len(x.Keys))
	names := make([]string, len(x.Keys))
	for i, key := range x.Keys {
		f, ok := key.(*plan.Field)
		if !ok {
			return nil, emit.No(plan.NotMapped, "dedup")
		}
		if x.KeepMissing && !c.presentAt(x, f.Name) {
			return nil, emit.No(plan.NotMapped, "dedup")
		}
		keys[i] = plan.Key{Name: f.Name}
		names[i] = columnName(f.Name)
	}
	var lines []string
	if !x.KeepMissing {
		lines = c.keyGuards(x, keys)
	}
	c.w.Note(x.Span, "row-order", "KQL keeps any one row of each combination of keys, not the first one.")
	return append(lines, "summarize take_any(*) by "+strings.Join(names, ", ")), nil
}

func (c *speller) joinKeys(keys []plan.JoinKey) (string, *emit.Cannot) {
	if len(keys) == 0 {
		return "", emit.No(plan.NotMapped, "join")
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		if key.Left == key.Right {
			out[i] = c.field(key.Left)
			continue
		}
		out[i] = "$left." + c.field(key.Left) + " == $right." + c.field(key.Right)
	}
	return strings.Join(out, ", "), nil
}

var joinNames = map[plan.JoinKind]bool{
	plan.JoinInner: true, plan.JoinInnerUnique: true, plan.JoinLeftOuter: true, plan.JoinRightOuter: true,
	plan.JoinFullOuter: true, plan.JoinLeftAnti: true, plan.JoinLeftSemi: true, plan.JoinRightAnti: true,
	plan.JoinRightSemi: true,
}

// columnNote states how KQL treats a column that both sides have.
func (c *speller) columnNote(span plan.Span) {
	c.w.Note(span, "function-nuance", "KQL keeps a column that both sides have twice (the right one gets the suffix 1); the source keeps one.")
}

func (c *speller) join(x *plan.Join) ([]string, *emit.Cannot) {
	if !joinNames[x.Kind] {
		return nil, emit.No(plan.NotMapped, "join")
	}
	right, no := subquery(x.Right, c.w)
	if no != nil {
		return nil, no
	}
	on, no := c.joinKeys(x.Keys)
	if no != nil {
		return nil, no
	}
	if x.FirstMatch {
		names := make([]string, len(x.Keys))
		for i, key := range x.Keys {
			names[i] = columnName(key.Right)
		}
		right += " | summarize take_any(*) by " + strings.Join(names, ", ")
		c.w.Note(x.Span, "row-order", "KQL takes any one matching row of the right side, not the first one.")
	}
	if c.w.Query().Lang == plan.SPL {
		c.w.Note(x.Span, "missing-values", "KQL joins rows whose key is empty with each other; the source does not.")
		switch x.Kind {
		case plan.JoinLeftAnti, plan.JoinLeftSemi, plan.JoinRightAnti, plan.JoinRightSemi:
		default:
			c.columnNote(x.Span)
		}
	}
	return line("join kind=" + string(x.Kind) + " (" + right + ") on " + on)
}

func (c *speller) lookup(x *plan.Lookup) ([]string, *emit.Cannot) {
	on, no := c.joinKeys(x.Keys)
	if no != nil {
		return nil, no
	}
	var right string
	if x.Right != nil {
		if right, no = subquery(x.Right, c.w); no != nil {
			return nil, no
		}
	} else {
		right = columnName(x.Table)
		if !c.own {
			c.w.Note(x.Span, "assumed-definition", "The lookup table %s is read as a KQL table of the same name.", x.Table)
		}
	}
	if x.Out != nil {
		var cols []string
		seen := map[string]bool{}
		for _, key := range x.Keys {
			if !seen[key.Right] {
				seen[key.Right] = true
				cols = append(cols, columnName(key.Right))
			}
		}
		for _, col := range x.Out {
			switch from := col.From.(type) {
			case nil:
				if !seen[col.Name] {
					cols = append(cols, columnName(col.Name))
				}
			case *plan.Field:
				cols = append(cols, columnName(col.Name)+" = "+c.field(from.Name))
			default:
				return nil, emit.No(plan.NotMapped, "lookup")
			}
		}
		right += " | project " + strings.Join(cols, ", ")
	}
	if x.Right != nil || x.Out != nil {
		right = "(" + right + ")"
	}
	if !c.own {
		c.columnNote(x.Span)
	}
	return line("lookup kind=leftouter " + right + " on " + on)
}

// extract writes the capture groups of a regular expression as columns. A
// parse step of KQL is written as it was.
func (c *speller) extract(x *plan.Extract) ([]string, *emit.Cannot) {
	if c.own {
		if text := c.w.Text(x.Span); isParse(c.w.Query().Text, x.Span) {
			return line(text)
		}
	}
	if _, row := x.From.(*plan.AnyField); row {
		return nil, emit.No(plan.NotMapped, "extract")
	}
	pattern, outside := re2(x.Regex)
	if outside {
		return nil, emit.No(plan.NoEquivalent, "regex")
	}
	re := regexp.MustCompile(pattern)
	var groups []int
	for _, name := range x.Names {
		if i := re.SubexpIndex(name); i > 0 {
			groups = append(groups, i)
		}
	}
	if len(groups) != len(x.Names) {
		if re.NumSubexp() != len(x.Names) {
			return nil, emit.No(plan.NotMapped, "extract")
		}
		groups = groups[:0]
		for i := range x.Names {
			groups = append(groups, i+1)
		}
	}
	from := c.value(x.From)
	items := make([]string, len(x.Names))
	for i, name := range x.Names {
		items[i] = columnName(name) + " = extract(" + quote(pattern) + ", " + strconv.Itoa(groups[i]) + ", " + from + ")"
	}
	if len(items) == 0 {
		return nil, emit.No(plan.NotMapped, "extract")
	}
	return line("extend " + strings.Join(items, ", "))
}
