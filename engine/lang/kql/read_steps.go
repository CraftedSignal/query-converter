package kql

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// commands are the tabular operators of KQL. A step that starts with one of
// them and has no plan node is understood but not mapped.
var commands = words(`as consume count distinct evaluate extend externaldata facet filter find fork
	getschema graph-match graph-merge graph-shortest-paths graph-to-table invoke join limit lookup
	macro-expand make-graph make-series mv-apply mv-expand mvexpand order parse parse-kv parse-where
	partition project project-away project-by-names project-keep project-rename project-reorder
	range reduce render sample sample-distinct scan search serialize sort summarize take top
	top-hitters top-nested union where assert-schema`)

const (
	whatDisplay = "render"
	whatExpr    = "expression"
)

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// step reads one step. All its stages get the span of the step.
func (p *parser) step() []plan.Stage {
	start, span := p.pos, p.span(p.pos, p.end)
	var out []plan.Stage
	name := ""
	mark := len(p.r.q.Notes)
	p.r.failed = ""
	reason := try(func() {
		name = p.word()
		out = p.command(name, span)
		if !p.done() {
			p.fail()
		}
	})
	if reason == "" {
		p.noteEnd(name, out)
		return out
	}
	p.r.q.Notes = p.r.q.Notes[:mark]
	what := name
	syntaxFailure := reason == plan.Unreadable && !commands[name] && p.r.failed == ""
	switch {
	case p.r.failed != "":
		what = p.r.failed
	case !commands[name] && reason == plan.Unreadable:
		what = ""
	case name == whatDisplay:
		reason = plan.Display
	}
	return []plan.Stage{&plan.Opaque{Span: span, Lang: plan.KQL, Text: p.text(start, p.end), Reason: reason, What: what, SyntaxFailure: syntaxFailure}}
}

// fileProfile is the Microsoft Defender XDR function that adds the profile of
// a file to each row.
const fileProfile = "FileProfile"

// profileColumns are the columns its documentation lists.
var profileColumns = strings.Fields("SHA1 SHA256 MD5 FileSize GlobalPrevalence GlobalFirstSeen GlobalLastSeen Signer Issuer SignerHash IsCertificateValid IsRootSignerMicrosoft SignatureState IsExecutable ThreatName Publisher SoftwareName ProfileAvailability")

// profileKey is the column of the profile that the hash column x is looked up
// in.
func profileKey(x string) string {
	if strings.Contains(strings.ToUpper(x), "SHA256") {
		return "SHA256"
	}
	return "SHA1"
}

func (p *parser) fileProfile(span plan.Span) plan.Stage {
	p.pos++
	args := p.group().list()
	if len(args) > 2 {
		p.notMapped()
	}
	column := "SHA1"
	if len(args) > 0 {
		switch x := args[0].value().(type) {
		case *plan.Field:
			column = x.Name
		case *plan.Lit:
			if x.Kind != plan.String {
				p.notMapped()
			}
			column = x.Text
		default:
			p.notMapped()
		}
	}
	key := profileKey(column)
	out := &plan.Lookup{Span: span, Table: fileProfile, Keys: []plan.JoinKey{{Left: column, Right: key}}}
	for _, name := range profileColumns {
		if name != key {
			out.Out = append(out.Out, plan.Col{Name: name})
		}
	}
	p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "FileProfile() is data of Microsoft Defender XDR; the translation expects a lookup of that name with these columns; the limit of records is not kept."))
	return out
}

// isProfile reports whether a lookup is the one FileProfile() is read as.
func isProfile(x *plan.Lookup) bool {
	if x.Table != fileProfile || x.Right != nil || len(x.Keys) != 1 || x.Keys[0].Right != profileKey(x.Keys[0].Left) || len(x.Out) != len(profileColumns)-1 {
		return false
	}
	at := 0
	for _, col := range x.Out {
		for at < len(profileColumns) && profileColumns[at] == x.Keys[0].Right {
			at++
		}
		if at >= len(profileColumns) || col.Name != profileColumns[at] || col.From != nil {
			return false
		}
		at++
	}
	return true
}

func (p *parser) command(name string, span plan.Span) []plan.Stage {
	one := func(st plan.Stage) []plan.Stage { return []plan.Stage{st} }
	switch name {
	case "where", "filter":
		return p.where(span)
	case "extend", "exend":
		if name == "exend" {
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "repaired-input", "exend was read as extend."))
		}
		return p.extend(span)
	case "project", "project-keep", "project-away", "project-rename", "project-reorder":
		return one(p.project(name, span))
	case "summarize":
		return p.summarize(span)
	case "distinct":
		return one(p.distinct(span))
	case "count":
		if !p.done() {
			p.notMapped()
		}
		return one(&plan.Aggregate{Span: span, KeepMissing: true, Aggs: []plan.Agg{{Name: "Count", Fn: plan.AggCount, Native: name}}})
	case "sort", "order":
		p.hintOptions(span)
		p.expect("by")
		return one(&plan.Sort{Span: span, Keys: p.sortKeys()})
	case "top":
		n := p.count()
		p.expect("by")
		return one(&plan.Top{Span: span, N: n, Keys: p.sortKeys()})
	case "serialize":
		if p.done() {
			return one(p.noEffect(span, "serialize"))
		}
		return p.extend(span)
	case "take", "limit":
		return one(&plan.Limit{Span: span, N: p.count()})
	case "join":
		return one(p.join(span))
	case "lookup":
		return one(p.lookup(span))
	case "union":
		return one(p.unionStage(span, true))
	case "mv-expand", "mvexpand":
		return p.expand(span)
	case "mv-apply":
		return p.mvApply(span)
	case "evaluate":
		return p.evaluate(span)
	case "make-series":
		return one(p.makeSeries(span))
	case "top-nested":
		return one(p.topNested(span))
	case "partition":
		return one(p.partition(span))
	case "parse", "parse-where":
		return p.parse(span, name == "parse-where")
	case "search":
		return p.searchStep(span)
	case "":
		p.fail()
	}
	if name == "invoke" && p.peek().text == fileProfile {
		return one(p.fileProfile(span))
	}
	if name == "invoke" {
		if fn := p.peek(); fn.kind == tIdent && p.r.lets[fn.text] == nil {
			p.r.failed = fnPrefix + strings.ToLower(fn.text)
			p.pos = p.end
			panic(failure{plan.External})
		}
	}
	if commands[name] || name == "invoke" {
		p.pos = p.end
		p.notMapped()
	}
	p.fail()
	return nil
}

// count reads the row count of take and top.
func (p *parser) count() string {
	t := p.next()
	if let := p.r.lets[t.text]; t.kind == tIdent && let != nil && let.Params == nil {
		if lit, ok := let.Value.(*plan.Lit); ok && lit.Kind == plan.Int {
			t.kind, t.text = tNumber, lit.Text
		}
	}
	if t.kind == tNumber && countRepresentable(t.text) {
		return t.text
	}
	p.notMapped()
	return ""
}

func countRepresentable(text string) bool {
	_, err := strconv.ParseUint(text, 10, 64)
	return err == nil
}

// conjuncts reads a condition. A part of a conjunction that cannot be read is
// kept as text beside the others.
func (p *parser) conjuncts() plan.Expr {
	parts := [][2]int{{p.pos, p.end}}
	if p.find(p.pos, p.end, "or") == p.end {
		parts = p.split(p.pos, p.end, "and")
	}
	items := make([]plan.Expr, 0, len(parts))
	var failed plan.Reason
	read := 0
	for _, part := range parts {
		item := p.sub(part[0], part[1])
		var cond plan.Expr
		reason := try(func() {
			n := item.expr()
			if !item.done() {
				item.fail()
			}
			cond = n.truth().T
		})
		if reason != "" {
			failed = reason
			if item.done() && part[0] >= part[1] {
				p.fail()
			}
			span := p.span(part[0], part[1])
			cond = &plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: p.src[span.Start:span.End], Reason: reason, What: whatExpr}
		} else {
			read++
		}
		items = append(items, cond)
	}
	if read == 0 {
		panic(failure{failed})
	}
	p.pos = p.end
	return plan.Simplify(plan.AndOf(items...))
}

func (p *parser) where(span plan.Span) []plan.Stage {
	p.hintOptions(span)
	if p.done() {
		p.fail()
	}
	return p.filter(span, p.conjuncts())
}

// filter is the step that keeps the rows where cond holds. A test that every
// row passes (a text contains the empty text) is left out of the condition; a
// step of nothing else has no effect and only keeps its text.
func (p *parser) filter(span plan.Span, cond plan.Expr) []plan.Stage {
	if cond == nil {
		p.notMapped()
	}
	cond = withoutTrue(cond)
	if truth(cond) {
		return []plan.Stage{p.noEffect(span, "where")}
	}
	return []plan.Stage{&plan.Filter{Span: span, Cond: cond}}
}

// truth reports whether e is the literal true.
func truth(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Bool && lit.Text == "true"
}

// withoutTrue takes the literal true out of a condition.
func withoutTrue(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		var kept []plan.Expr
		for _, item := range x.Items {
			if item = withoutTrue(item); !truth(item) {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			return &plan.Lit{Kind: plan.Bool, Text: "true"}
		}
		return plan.AndOf(kept...)
	case *plan.Or:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			if items[i] = withoutTrue(item); truth(items[i]) {
				return items[i]
			}
		}
		return plan.OrOf(items...)
	}
	return e
}

// items returns the comma-separated parts of the rest of the step.
func (p *parser) items() []*parser {
	var out []*parser
	for _, part := range p.split(p.pos, p.end, ",") {
		if part[0] >= part[1] {
			p.fail()
		}
		out = append(out, p.sub(part[0], part[1]))
	}
	p.pos = p.end
	return out
}

// alias reads a leading "name =". A tuple "(a, b) =" has no plan form.
func (p *parser) alias() (string, bool) {
	i := p.pos
	if p.is("(") {
		if close := p.match[p.pos]; close+1 < p.end && p.toks[close+1].text == "=" {
			p.notMapped()
		}
		return "", false
	}
	if t := p.peek(); t.kind == tIdent || t.text == "[" {
		var name string
		if try(func() { name = p.name() }) == "" && p.accept("=") {
			return name, true
		}
		p.pos = i
	}
	return "", false
}

// assignment reads "name = value" or a value whose column KQL names itself.
func (p *parser) assignment(unnamed *int) (name string, value plan.Expr, named bool, span plan.Span) {
	start := p.pos
	name, named = p.alias()
	at := p.pos
	n := p.expr()
	if !p.done() {
		p.fail()
	}
	value = n.value()
	if named {
	}
	if !named {
		if name = p.resultName(value, at); name == "" {
			*unnamed++
			name = "Column" + strconv.Itoa(*unnamed)
		}
	}
	return name, value, named, p.since(start)
}

// quoted reports whether the name that starts at token i is written ['so'].
func (p *parser) quoted(i int) bool { return i < len(p.toks) && p.toks[i].text == "[" }

// resultName is the column name KQL gives a value without one: the column it
// reads, also through a conversion or a bin.
func (p *parser) resultName(value plan.Expr, at int) string {
	switch x := value.(type) {
	case *plan.Field, *plan.Index:
		name, ok := p.resultFieldName(value)
		if !ok {
			return ""
		}
		if p.quoted(at) {
			return name
		}
		return strings.ReplaceAll(name, ".", "_")
	case *plan.Call:
		switch x.Fn {
		case plan.FnBin, plan.FnToString, plan.FnToInt, plan.FnToNumber, plan.FnToTime:
			if len(x.Args) > 0 {
				if name, ok := p.resultFieldName(x.Args[0]); ok {
					return strings.ReplaceAll(name, ".", "_")
				}
			}
		}
	}
	return ""
}

// resultFieldName returns the label KQL derives from a field and the string
// member suffixes that were previously folded into that field's name. It
// derives a result label only; the expression remains an Index.
func (p *parser) resultFieldName(value plan.Expr) (string, bool) {
	var keys []string
	for {
		index, ok := value.(*plan.Index)
		if !ok {
			break
		}
		key, ok := index.Key.(*plan.Lit)
		if !ok || key.Kind != plan.String || key.Text == "" || strings.ContainsAny(key.Text, ". ") {
			return "", false
		}
		keys = append(keys, key.Text)
		value = index.X
	}
	field, ok := value.(*plan.Field)
	if !ok {
		return "", false
	}
	name := field.Name
	for i := len(keys) - 1; i >= 0; i-- {
		if p.r.isMade(name) {
			return "", false
		}
		name += "." + keys[i]
	}
	return name, true
}

func (p *parser) extend(span plan.Span) []plan.Stage {
	var sets []plan.Assign
	unnamed := 0
	for _, item := range p.items() {
		if item.is("(") && item.match[item.pos]+1 < item.end && item.toks[item.match[item.pos]+1].text == "=" {
			sets = append(sets, p.tupleExtend(item, span)...)
			continue
		}
		name, value, _, at := item.assignment(&unnamed)
		sets = append(sets, plan.Assign{Span: at, Name: name, Value: value})
	}
	return running(span, sets)
}

func (p *parser) project(command string, span plan.Span) plan.Stage {
	out := &plan.Project{Span: span}
	switch command {
	case "project-away":
		out.Mode = plan.Drop
	case "project-rename":
		out.Mode = plan.Rename
	case "project-reorder":
		out.Mode = plan.Reorder
	}
	unnamed := 0
	for _, item := range p.items() {
		start := item.pos
		var col plan.Col
		switch command {
		case "project":
			name, value, _, _ := item.assignment(&unnamed)
			col.Name = name
			if f, ok := value.(*plan.Field); !ok || f.Name != name {
				col.From = value
			}
		case "project-rename":
			name, named := item.alias()
			if !named {
				item.fail()
			}
			value := item.expr().value()
			if _, ok := value.(*plan.Field); !ok || !item.done() {
				item.fail()
			}
			col.Name, col.From = name, value
		default:
			col.Name, col.Glob = item.pattern()
			if !item.done() {
				item.notMapped() // sort directions of project-reorder
			}
		}
		col.Span = item.since(start)
		out.Cols = append(out.Cols, col)
	}
	if command == "project-keep" {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "project-keep keeps the input column order; the plan lists the columns as written."))
	}
	return out
}

func (p *parser) sortKeys() []plan.SortKey {
	var out []plan.SortKey
	for _, item := range p.items() {
		key := plan.SortKey{Value: item.expr().value(), Desc: true}
		switch {
		case item.accept("asc"):
			key.Desc = false
		case item.accept("desc"):
		case item.accept("des") || item.accept("descte"):
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(item.since(item.pos-1), "repaired-input", "A misspelled desc was read as desc."))
		}
		// Without "nulls", rows without the key come first when ascending
		// and last when descending.
		key.Nulls = plan.NullsFirst
		if key.Desc {
			key.Nulls = plan.NullsLast
		}
		if item.accept("nulls") {
			switch {
			case item.accept("first"):
				key.Nulls = plan.NullsFirst
			case item.accept("last"):
				key.Nulls = plan.NullsLast
			default:
				item.fail()
			}
		}
		if !item.done() {
			item.fail()
		}
		out = append(out, key)
	}
	return out
}

// groupKey reads one group-by key.
func (p *parser) groupKey(unnamed *int) plan.Key {
	name, value, _, span := p.assignment(unnamed)
	key := plan.Key{Span: span, Name: name, Value: value}
	if f, ok := value.(*plan.Field); ok && f.Name == name {
		key.Value = nil
	}
	return key
}

func (p *parser) summarize(span plan.Span) []plan.Stage {
	p.hintOptions(span)
	out := &plan.Aggregate{Span: span, KeepMissing: true}
	by := p.find(p.pos, p.end, "by")
	var items []*parser
	if by > p.pos {
		items = p.sub(p.pos, by).items()
	}
	if by < p.end {
		unnamed := 0
		keys := p.sub(by+1, p.end)
		if keys.done() {
			p.fail()
		}
		for _, item := range keys.items() {
			out.Keys = append(out.Keys, item.groupKey(&unnamed))
		}
	}
	var after []plan.Assign
	var drop []plan.Col
	used := map[string]bool{}
	reserve := func(name string) {
		used[name] = true
		used[strings.ReplaceAll(name, ".", "_")] = true
	}
	reads := func(value plan.Expr) {
		for _, name := range plan.Reads(value) {
			reserve(name)
		}
	}
	for _, key := range out.Keys {
		reserve(key.Name)
		reads(key.Value)
	}
	for name := range p.r.lets {
		reserve(name)
	}
	// Parse every authored output before choosing internal names. Semantic
	// names include bracket member paths and tuple/implicit aggregate outputs;
	// a token inventory cannot reliably reconstruct them.
	type aggregateItem struct {
		aggs []plan.Agg
		wrap *wrappedAggregate
	}
	var parsed []aggregateItem
	needsHelpers := false
	columns := 0 // unnamed expressions, which Kusto calls Column1, Column2, …
	for _, item := range items {
		var part aggregateItem
		if item.is("(") && item.match[item.pos]+1 < item.end && item.toks[item.match[item.pos]+1].text == "=" {
			part.aggs = p.tupleAggregate(item)
		} else if part.wrap = item.wrapped(out.Keys, &columns); part.wrap != nil {
			part.aggs = part.wrap.aggs
			reserve(part.wrap.name)
			reads(part.wrap.value)
			needsHelpers = needsHelpers || len(part.wrap.calls) > 1
		} else {
			part.aggs = item.aggregate()
		}
		for _, agg := range part.aggs {
			reserve(agg.Name)
			for _, name := range agg.Names {
				reserve(name)
			}
			for _, arg := range agg.Args {
				reads(arg)
			}
			reads(agg.Cond)
		}
		parsed = append(parsed, part)
	}
	for _, part := range parsed {
		for _, agg := range part.aggs {
			if needsHelpers && wildcardAggregate(agg) {
				p.notMapped()
			}
		}
		if part.wrap != nil {
			aggs, set, temps := part.wrap.lower(used)
			out.Aggs = append(out.Aggs, aggs...)
			after = append(after, set)
			for _, name := range temps {
				drop = append(drop, plan.Col{Name: name})
			}
			continue
		}
		out.Aggs = append(out.Aggs, part.aggs...)
	}
	if len(out.Aggs) == 0 && len(out.Keys) == 0 {
		p.fail()
	}
	p.pos = p.end
	stages := []plan.Stage{out}
	if after != nil {
		stages = append(stages, &plan.Extend{Span: span, Sets: after})
	}
	if drop != nil {
		stages = append(stages, &plan.Project{Span: span, Mode: plan.Drop, Cols: drop})
	}
	return stages
}

func (p *parser) distinct(span plan.Span) plan.Stage {
	p.hintOptions(span)
	out := &plan.Aggregate{Span: span, KeepMissing: true}
	unnamed := 0
	for _, item := range p.items() {
		if item.is("*") {
			item.notMapped()
		}
		out.Keys = append(out.Keys, item.groupKey(&unnamed))
	}
	return out
}

// distinctAll reads "distinct *" behind steps that say which columns there
// are, as a distinct of those columns. It returns nil for any other step.
func (p *parser) distinctAll(before []plan.Stage) plan.Stage {
	if p.end-p.pos != 2 || p.toks[p.pos].text != "distinct" || p.toks[p.pos+1].text != "*" {
		return nil
	}
	cols := columnsBehind(before)
	if cols == nil {
		return nil
	}
	span := p.span(p.pos, p.end)
	out := &plan.Aggregate{Span: span, KeepMissing: true}
	for _, name := range cols {
		out.Keys = append(out.Keys, plan.Key{Span: span, Name: name})
	}
	return out
}

// columnPreserving are the commands that change rows or the display, not the
// columns: a step kept as text among them leaves the columns as they were.
var columnPreserving = words("where filter sort order take limit top search render serialize assert-schema sample")

// columnsBehind lists the columns behind these steps: those of the last
// "project" and what later steps add. It returns nil where that is not said.
func columnsBehind(stages []plan.Stage) []string {
	for i := len(stages) - 1; i >= 0; i-- {
		project, ok := stages[i].(*plan.Project)
		if !ok || project.Mode != plan.Keep {
			continue
		}
		var cols []string
		add := func(name string) {
			if !slices.Contains(cols, name) {
				cols = append(cols, name)
			}
		}
		for _, col := range project.Cols {
			if col.Glob {
				return nil
			}
			add(col.Name)
		}
		for j, later := range stages[i+1:] {
			switch s := later.(type) {
			case *plan.Extend:
				for _, set := range s.Sets {
					add(set.Name)
				}
			case *plan.Filter, *plan.Sort, *plan.Limit, *plan.Top, *plan.Unsorted:
			case *plan.Opaque:
				// A step written back as a comment stands between the project
				// and the distinct in the plan only: the read-back has none.
				// Only a step that changes no column can stand there: an
				// unreadable extend, project or summarize changes the columns.
				switch s.Reason {
				case plan.TimeRange, plan.Display, plan.NoEffect:
					continue
				case plan.Unreadable, plan.NotMapped:
					if columnPreserving[s.What] {
						continue
					}
				}
				// project-smart keeps the columns the rest of the query uses;
				// distinct * uses all of them, so as the last step it keeps
				// every column.
				if s.Reason == plan.Unreadable && s.What == "" && strings.HasPrefix(s.Text, "project-smart") && j == len(stages)-i-2 {
					continue
				}
				return nil
			default:
				return nil
			}
		}
		return cols
	}
	return nil
}

var joinKinds = map[string]plan.JoinKind{
	"innerunique": plan.JoinInnerUnique, "inner": plan.JoinInner,
	"leftouter": plan.JoinLeftOuter, "rightouter": plan.JoinRightOuter, "fullouter": plan.JoinFullOuter,
	"leftanti": plan.JoinLeftAnti, "anti": plan.JoinLeftAnti, "leftantisemi": plan.JoinLeftAnti,
	"rightanti": plan.JoinRightAnti, "rightantisemi": plan.JoinRightAnti,
	"leftsemi": plan.JoinLeftSemi, "rightsemi": plan.JoinRightSemi,
}

// rightSide reads the table of join and lookup, up to "on".
func (p *parser) rightSide() *plan.Pipeline {
	on := p.find(p.pos, p.end, "on")
	if on >= p.end || on == p.pos {
		p.fail()
	}
	side := p.sub(p.pos, on)
	p.pos = on + 1
	if side.peek().text == "(" && side.match[side.pos] == on-1 {
		inner := side.group()
		if inner.done() {
			p.fail()
		}
		return inner.pipeline()
	}
	source := side.table()
	if !side.done() {
		side.fail()
	}
	return &plan.Pipeline{Span: source.Span, Source: source}
}

const (
	leftNamespace  = "$left"
	rightNamespace = "$right"
	leftPrefix     = leftNamespace + "."
	rightPrefix    = rightNamespace + "."
)

// joinKeys reads "on a, $left.b == $right.c".
func (p *parser) joinKeys() []plan.JoinKey {
	var out []plan.JoinKey
	for _, item := range p.items() {
		for _, part := range item.split(item.pos, item.end, "and") {
			cond := item.sub(part[0], part[1])
			n := cond.expr()
			if !cond.done() {
				cond.fail()
			}
			switch x := n.value().(type) {
			case *plan.Field:
				if strings.HasPrefix(x.Name, "$") {
					p.notMapped()
				}
				out = append(out, plan.JoinKey{Left: x.Name, Right: x.Name})
			case *plan.Cmp:
				l, lok := x.L.(*plan.Field)
				r, rok := x.R.(*plan.Field)
				if x.Op != plan.Eq || x.CI || !lok || !rok {
					p.notMapped()
				}
				if strings.HasPrefix(l.Name, rightPrefix) {
					l, r = r, l
				}
				if !strings.HasPrefix(l.Name, leftPrefix) || !strings.HasPrefix(r.Name, rightPrefix) {
					p.notMapped()
				}
				out = append(out, plan.JoinKey{Left: l.Name[len(leftPrefix):], Right: r.Name[len(rightPrefix):]})
			default:
				p.notMapped()
			}
		}
	}
	return out
}

func (p *parser) join(span plan.Span) plan.Stage {
	opts := p.options()
	p.hints(opts, span, "kind")
	out := &plan.Join{Span: span, Kind: plan.JoinInnerUnique}
	if kind, ok := opts["kind"]; ok {
		if out.Kind, ok = joinKinds[kind]; !ok {
			p.notMapped()
		}
	}
	out.Right = p.rightSide()
	on := p.pos
	out.Keys = p.joinKeys()
	p.copyKeys(out, on, p.end)
	return out
}

func (p *parser) lookup(span plan.Span) plan.Stage {
	opts := p.options()
	p.hints(opts, span, "kind")
	kind, ok := opts["kind"]
	if ok && kind != "leftouter" && kind != "inner" {
		p.notMapped()
	}
	right := p.rightSide()
	keys := p.joinKeys()
	if kind == "inner" {
		return &plan.Join{Span: span, Kind: plan.JoinInner, Keys: keys, Right: right}
	}
	out := &plan.Lookup{Span: span, Keys: keys, Right: right}
	if src := right.Source; len(right.Stages) == 0 && src.Kind == plan.SourceNamed && len(src.Names) == 1 {
		out.Table, out.Right = src.Names[0], nil
	}
	return out
}

// conversions are the types of "mv-expand … to typeof(t)".
var conversions = map[string]string{
	"string": plan.FnToString, "long": plan.FnToInt, "int": plan.FnToInt,
	"real": plan.FnToNumber, "double": plan.FnToNumber, "bool": plan.FnToBool,
	"datetime": plan.FnToTime, "timespan": plan.FnToSpan, "dynamic": "",
}

func (p *parser) expand(span plan.Span) []plan.Stage {
	if len(p.options()) > 0 {
		p.notMapped()
	}
	if p.find(p.pos, p.end, "limit") < p.end {
		p.notMapped() // a row limit
	}
	parts := p.split(p.pos, p.end, ",")
	var names []string
	var before, after []plan.Stage
	for _, part := range parts {
		if part[0] >= part[1] {
			p.notMapped()
		}
		item := p.sub(part[0], part[1])
		name, b, a, ok := p.expandItem(item, span)
		if !ok {
			p.notMapped()
		}
		names = append(names, name)
		before = append(before, b...)
		after = append(after, a...)
	}
	p.pos = p.end
	if len(names) == 1 {
		out := append(before, &plan.Expand{Span: span, Field: names[0]})
		return append(out, after...)
	}
	out := append(before, &plan.Expand{Span: span, Fields: names})
	return append(out, after...)
}

// expandItem reads one item of mv-expand: [Name =] ArrayExpression [to typeof(type)].
func (p *parser) expandItem(item *parser, span plan.Span) (name string, before, after []plan.Stage, ok bool) {
	to := item.find(item.pos, item.end, "to")
	exprPart := item.sub(item.pos, to)
	at := exprPart.pos
	name, named := exprPart.alias()
	if named {
		at = exprPart.pos
	}
	value := exprPart.expr().value()
	if !exprPart.done() {
		exprPart.fail()
	}
	f, plain := value.(*plan.Field)
	switch {
	case plain && !named:
		name = f.Name
		if !exprPart.quoted(at) && strings.Contains(name, ".") {
			name = strings.ReplaceAll(name, ".", "_")
			before = append(before, &plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: value}}})
		}
	case plain && f.Name == name:
	case named:
		before = append(before, &plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: value}}})
	case dottedPath(item.text(at, exprPart.pos)):
		// A member of a column that is a value of its own by now, one expanded
		// before: named as a member of a column of the source is.
		name = strings.ReplaceAll(item.text(at, exprPart.pos), ".", "_")
		before = append(before, &plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: value}}})
	default:
		// A conversion of a column, left unnamed, keeps the column's name.
		call, ok := value.(*plan.Call)
		if !ok || call.Fn != plan.FnParseJSON || len(call.Args) != 1 {
			return "", nil, nil, false
		}
		column, ok := call.Args[0].(*plan.Field)
		if !ok || strings.Contains(column.Name, ".") {
			return "", nil, nil, false
		}
		name = column.Name
		before = append(before, &plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: value}}})
	}
	if to < item.end {
		rest := item.sub(to, item.end)
		rest.expect("to")
		rest.expect("typeof")
		inner := rest.group()
		fn, ok := conversions[inner.next().text]
		if !ok || !inner.done() || !rest.done() {
			return "", nil, nil, false
		}
		if fn != "" {
			call := &plan.Call{Fn: fn, Native: "typeof", Lang: plan.KQL, Args: []plan.Expr{plan.F(name)}}
			after = append(after, &plan.Extend{Span: span, Sets: []plan.Assign{{Name: name, Value: call}}})
		}
	}
	return name, before, after, true
}

// searchStep reads the predicate of search as a filter.
func (p *parser) searchStep(span plan.Span) []plan.Stage {
	opts := p.options()
	p.hints(opts, span, "kind")
	if p.everything() {
		return []plan.Stage{p.noEffect(span, "search")}
	}
	p.search = true
	p.searchCS = opts["kind"] == "case_sensitive"
	if p.done() || p.is("in") {
		p.notMapped()
	}
	cond := p.expr().truth().T
	if !hasTest(cond) {
		p.notMapped()
	}
	return p.filter(span, plan.Simplify(cond))
}

// everything consumes "*" standing alone, the search that keeps every row.
func (p *parser) everything() bool {
	return p.pos+1 == p.end && p.accept("*")
}

// noEffect keeps the text of a step that changes nothing.
func (p *parser) noEffect(span plan.Span, what string) *plan.Opaque {
	return &plan.Opaque{Span: span, Lang: plan.KQL, Text: p.r.q.Text[span.Start:span.End], Reason: plan.NoEffect, What: what}
}

// hasTest reports whether a search predicate is made of tests.
func hasTest(e plan.Expr) bool {
	ok := true
	switch x := e.(type) {
	case *plan.And:
		for _, item := range x.Items {
			ok = ok && hasTest(item)
		}
	case *plan.Or:
		for _, item := range x.Items {
			ok = ok && hasTest(item)
		}
	case *plan.Lit:
		ok = x.Kind == plan.Bool
	case *plan.Field, *plan.Call:
		ok = false
	}
	return ok
}
