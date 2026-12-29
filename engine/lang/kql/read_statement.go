package kql

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// placeholder matches the table names the KQL writer uses for a data source
// it cannot name.
const placeholderBase = "Source"

var placeholder = regexp.MustCompile(`^` + placeholderBase + `(_[0-9]+)?$`)

const (
	whatLet       = "let"
	whatSource    = "source"
	fnPrefix      = "fn:"
	wordMaterial  = "materialize"
	watchlist     = "_GetWatchlist"
	whatEmptyList = "empty-list"
)

// qualifiers are the functions that qualify a table name.
var qualifiers = words("database cluster workspace app")

var rowSources = words("datatable externaldata range print find search materialize")

// let reads "let name = …".
func (r *reader) let(p *parser) {
	let := r.readLet(p)
	if fn := r.nativeBySpan[let.Span]; fn != nil {
		if r.nativeArities == nil {
			r.nativeArities = map[string]*nativeFunction{}
		}
		if r.nativeFuncs == nil {
			r.nativeFuncs = map[string]*nativeFunction{}
		}
		fn.declaration = let
		if !fn.unsupported && !fn.invalidDefault {
			let.Params = make([]plan.Param, len(fn.params))
			copy(let.Params, fn.params)
		}
		fn.captured = r.nativeFrame
		r.nativeArities[let.Name] = fn
		if fn.requiresNative {
			r.nativeFuncs[let.Name] = fn
		} else {
			delete(r.nativeFuncs, let.Name)
		}
		r.nativeFrame = r.nativeFrame.extend(&nativeBinding{id: fn.id, kind: nativeFunctionBinding, name: let.Name, function: fn, captured: fn.captured})
	} else {
		delete(r.nativeArities, let.Name)
		delete(r.nativeFuncs, let.Name)
		if let.Value != nil {
			r.nativeFrame = r.nativeFrame.extend(&nativeBinding{id: freshNativeDeclID(), kind: nativeValueBinding, name: let.Name, typeName: nativeLiteralType(let.Value), value: valueOf(let.Value), captured: r.nativeFrame})
		}
	}
	r.q.Lets = append(r.q.Lets, let)
}

// readLet reads one binding and registers it, without adding it to the query.
func (r *reader) readLet(p *parser) *plan.Let {
	start := p.pos
	let := &plan.Let{Span: p.span(p.pos, p.end)}
	reason := try(func() {
		p.expect("let")
		let.Name = p.name()
		p.expect("=")
		// A literal table of one column that is only ever a list of values
		// is read as that list.
		if p.listOnly(let.Name) {
			at := p.pos
			if items, ok := p.literalTable(); ok {
				let.Value = &plan.Call{Span: p.since(at), Fn: plan.FnArray, Native: "datatable", Lang: plan.KQL, Args: items}
				return
			}
		}
		p.binding(let)
	})
	if reason != "" {
		if let.Name == "" && start+1 < p.end {
			let.Name = p.toks[start+1].text
		}
		let.Params, let.Value, let.Table = nil, nil, nil
		let.Opaque = &plan.Opaque{Span: let.Span, Lang: plan.KQL, Text: p.text(start, p.end), Reason: reason, What: whatLet}
		p.pos = p.end
	} else {
		let.Span = p.span(start, p.pos)
	}
	if fn := r.nativeBySpan[let.Span]; fn != nil {
		let.Name = fn.name
		let.Span = fn.span
	}
	r.lets[let.Name] = let
	return let
}

// binding reads the right side of a let.
func (p *parser) binding(let *plan.Let) {
	if p.accept("view") {
		if !p.is("(") {
			p.fail()
		}
	}
	// (params) { body }
	if p.is("(") {
		if close := p.match[p.pos]; close+1 < p.end && p.toks[close+1].text == "{" {
			params := p.group()
			let.Params = []plan.Param{}
			if !params.done() {
				for _, part := range params.split(params.pos, params.end, ",") {
					let.Params = append(let.Params, params.sub(part[0], part[1]).param())
				}
			}
			body := p.group()
			end := body.end
			if end > body.pos && body.toks[end-1].text == ";" {
				end--
			}
			if body.find(body.pos, end, ";") < end {
				p.notMapped() // statements inside a function
			}
			// The parameters hide bindings of the same name outside the body.
			names := map[string]string{}
			for _, param := range let.Params {
				names[param.Name] = param.Type
			}
			old := p.r.params
			p.r.params = names
			defer func() { p.r.params = old }()
			p.value(let, body.sub(body.pos, end))
			return
		}
	}
	rest := p.sub(p.pos, p.end)
	p.valueRest(let, rest)
}

// valueRest reads the value of a let statement that has no semicolon: the
// tokens that follow the value are the next statement, and p.pos is left where
// the value ends. A tabular value takes the rest of the statement.
func (p *parser) valueRest(let *plan.Let, v *parser) {
	if v.done() {
		p.fail()
	}
	outerEnd := v.end
	if v.peek().text == "let" && v.peek().kind == tIdent {
		nested, rest := p.nestedLets(v)
		if rest.done() {
			p.fail()
		}
		let.Table = p.inlineNested(nested, rest.pipeline())
		p.pos = outerEnd
		return
	}
	for {
		i := v.pos
		if v.toks[i].text == wordMaterial {
			i++
		}
		if i < v.end && v.toks[i].text == "(" && v.match[i] == v.end-1 {
			inner := v.sub(i+1, v.end-1)
			if i == v.pos && !inner.tabular() {
				break
			}
			outerEnd = v.end
			v = inner
			if v.done() {
				p.fail()
			}
			continue
		}
		break
	}
	if v.tabular() {
		let.Table = v.pipeline()
	} else {
		n := v.expr()
		let.Value = n.value()
	}
	if v.pos == v.end {
		p.pos = outerEnd
	} else {
		p.pos = v.pos
	}
}

// value reads a tabular or a scalar value into let.
func (p *parser) value(let *plan.Let, v *parser) {
	if v.done() {
		p.fail()
	}
	if v.peek().text == "let" && v.peek().kind == tIdent {
		nested, rest := p.nestedLets(v)
		if rest.done() {
			p.fail()
		}
		if rest.tabular() {
			let.Table = p.inlineNested(nested, rest.pipeline())
			return
		}
		n := rest.expr()
		if !rest.done() {
			rest.fail()
		}
		let.Value = p.inlineNestedExpr(nested, n.value())
		return
	}
	// materialize(x) and (x) are x.
	for {
		i := v.pos
		if v.toks[i].text == wordMaterial {
			i++
		}
		if i < v.end && v.toks[i].text == "(" && v.match[i] == v.end-1 {
			inner := v.sub(i+1, v.end-1)
			if i == v.pos && !inner.tabular() {
				break
			}
			v = inner
			if v.done() {
				p.fail()
			}
			continue
		}
		break
	}
	if v.tabular() {
		let.Table = v.pipeline()
		return
	}
	n := v.expr()
	if !v.done() {
		v.fail()
	}
	let.Value = n.value()
}

// nestedLets reads the bindings at the start of a value, up to the last
// semicolon before the value itself.
func (p *parser) nestedLets(v *parser) ([]*plan.Let, *parser) {
	var nested []*plan.Let
	for v.peek().text == "let" && v.peek().kind == tIdent {
		semi := v.find(v.pos, v.end, ";")
		if semi >= v.end {
			break
		}
		nested = append(nested, p.r.readLet(v.sub(v.pos, semi)))
		v.pos = semi + 1
	}
	return nested, v.sub(v.pos, v.end)
}

// inlineNested puts the bindings of a value in place in its table.
func (p *parser) inlineNested(nested []*plan.Let, table *plan.Pipeline) *plan.Pipeline {
	q := &plan.Query{Lang: plan.KQL, Lets: nested, Root: table}
	in := plan.InlineLets(q)
	root := in.Query.Root
	for depth := 0; depth < maxTableDepth && root.Source != nil && root.Source.Kind == plan.SourceLet && len(root.Source.Names) == 1; depth++ {
		name := root.Source.Names[0]
		var found *plan.Let
		for _, l := range nested {
			if l.Name == name && l.Table != nil {
				found = l
			}
		}
		if found == nil {
			break
		}
		root.Source = found.Table.Source
		root.Stages = append(append([]plan.Stage(nil), found.Table.Stages...), root.Stages...)
	}
	return root
}

// inlineNestedExpr puts the bindings of a value in place in its expression.
func (p *parser) inlineNestedExpr(nested []*plan.Let, e plan.Expr) plan.Expr {
	q := &plan.Query{Lang: plan.KQL, Lets: nested, Root: &plan.Pipeline{
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{&plan.Extend{Sets: []plan.Assign{{Name: "x", Value: e}}}},
	}}
	in := plan.InlineLets(q)
	if len(in.Query.Root.Stages) > 0 {
		if ext, ok := in.Query.Root.Stages[0].(*plan.Extend); ok && len(ext.Sets) > 0 {
			return ext.Sets[0].Value
		}
	}
	return e
}

// tabular reports whether the tokens are a table expression rather than a
// scalar one.
func (p *parser) tabular() bool {
	if p.done() {
		return false
	}
	if p.find(p.pos, p.end, "|") < p.end {
		// A scalar function call cannot hold a pipe of its own; the pipe is of
		// the statement that follows a let without a semicolon.
		if p.peek().kind != tIdent || !isScalarFunction(p.peek().text) {
			return true
		}
	}
	first, second := p.peek(), p.peekAt(1)
	if first.text == "(" {
		if close := p.match[p.pos]; close == p.end-1 {
			return p.sub(p.pos+1, close).tabular()
		}
		return false
	}
	if first.kind != tIdent {
		return false
	}
	if first.text == "union" || rowSources[first.text] && first.text != wordMaterial && !(first.text == "range" && second.text == "(") {
		return true
	}
	bound := p.r.lets[first.text]
	if p.pos+1 == p.end {
		switch first.text {
		case "true", "false", "null":
			return false
		}
		return bound == nil || bound.Value == nil
	}
	if second.text != "(" {
		return false
	}
	if qualifiers[first.text] || first.text == "table" {
		return true
	}
	if p.match[p.pos+1] != p.end-1 {
		return false
	}
	if bound != nil {
		return bound.Table != nil || bound.Opaque != nil
	}
	return !isScalarFunction(first.text)
}

func (p *parser) param() plan.Param {
	param := plan.Param{Name: p.name()}
	if p.accept(":") {
		start := p.pos
		if p.is("(") {
			p.group()
		} else {
			p.next()
		}
		param.Type = p.text(start, p.pos)
	}
	if p.accept("=") {
		param.Default = p.expr().value()
	}
	if !p.done() {
		p.fail()
	}
	return param
}

// pipeline reads "source | step | step".
func (p *parser) pipeline() *plan.Pipeline {
	out := &plan.Pipeline{Span: p.span(p.pos, p.end)}
	// The columns made are those of this pipeline.
	made, madeAll := p.r.made, p.r.madeAll
	p.r.made, p.r.madeAll = map[string]bool{}, false
	defer func() { p.r.made, p.r.madeAll = made, madeAll }()
	parts := p.split(p.pos, p.end, "|")
	for i := 0; i < len(parts); i++ {
		seg := p.sub(parts[i][0], parts[i][1])
		if i == 0 {
			out.Source, out.Stages = seg.source()
			p.r.defineSource(out.Source, 0)
			p.r.define(out.Stages)
			if out.Source.Kind == plan.SourceUnion && seg.toks[parts[0][0]].text == "union" {
				out.Stages = append(out.Stages, &plan.Unsorted{Span: out.Source.Span})
			}
			continue
		}
		if seg.done() {
			continue
		}
		if stage, n := p.limitedSequences(parts[i:], perRow(slices.Clone(out.Stages))); n > 0 {
			out.Stages = append(out.Stages, stage)
			i += n - 1
			continue
		}
		if stage, n := p.readKeptOrder(parts[i:], perRow(slices.Clone(out.Stages))); n > 0 {
			out.Stages = append(out.Stages, stage)
			p.r.define([]plan.Stage{stage})
			i += n - 1
			continue
		}
		if stage, n := p.readFirstRow(parts[i:], perRow(slices.Clone(out.Stages))); n > 0 {
			out.Stages = append(out.Stages, stage)
			p.r.define([]plan.Stage{stage})
			i += n - 1
			continue
		}
		if stages, n := p.lookedBack(parts[i:], out.Stages); n > 0 {
			out.Stages = append(out.Stages, stages...)
			p.r.define(stages)
			i += n - 1
			continue
		}
		if stage, n := p.sequence(parts[i:], out.Stages); stage != nil {
			out.Stages = append(out.Stages, stage)
			p.r.define([]plan.Stage{stage})
			i += n - 1
			continue
		}
		if stage := seg.distinctAll(out.Stages); stage != nil {
			out.Stages = append(out.Stages, stage)
			p.r.define([]plan.Stage{stage})
			continue
		}
		stages := seg.step()
		out.Stages = append(out.Stages, stages...)
		p.r.define(stages)
	}
	out.Stages = p.ended(p.partitioned(p.dedups(perRow(out.Stages))))
	p.clashingCopies(out)
	p.pos = p.end
	return out
}

// dedups turns a summarize that keeps one whole row for each key, what is
// left of them after perRow, into a Dedup.
func (p *parser) dedups(stages []plan.Stage) []plan.Stage {
	for i, stage := range stages {
		agg, ok := stage.(*plan.Aggregate)
		if !ok || len(agg.Keys) == 0 || len(agg.Aggs) != 1 || !anyRow(agg.Aggs[0]) {
			continue
		}
		keys := make([]plan.Expr, len(agg.Keys))
		for j, key := range agg.Keys {
			if key.Value != nil {
				keys = nil
				break
			}
			keys[j] = plan.F(key.Name)
		}
		if keys != nil {
			if !allPresent(stages, i, keys) {
				p.r.q.Notes = append(p.r.q.Notes, plan.Notef(agg.Span, "missing-values", "summarize keeps one of the rows without a key, as a group of their own; the translated step drops them."))
			}
			stages[i] = &plan.Dedup{Span: agg.Span, Keys: keys}
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(agg.Span, "row-order", "Which row of each key is kept is not fixed by the query."))
		}
	}
	return stages
}

// anyRow reports whether an aggregate is "take_any(*)" or "any(*)".
func anyRow(a plan.Agg) bool {
	if a.Native != takeAny && a.Native != "any" || len(a.Args) != 1 || a.Cond != nil {
		return false
	}
	_, star := a.Args[0].(*plan.Star)
	return star
}

func (p *parser) origin(span plan.Span, reason plan.Reason, what string) *plan.Opaque {
	return &plan.Opaque{Span: span, Lang: plan.KQL, Text: p.src[span.Start:span.End], Reason: reason, What: what}
}

// source reads the first segment of a pipeline. A leading search also gives a
// stage.
func (p *parser) source() (*plan.Source, []plan.Stage) {
	if p.done() {
		return &plan.Source{Kind: plan.SourceNone}, nil
	}
	start, span := p.pos, p.span(p.pos, p.end)
	if source, stages, ok := p.searchSource(); ok {
		return source, stages
	}
	if p.peek().kind == tIdent && p.peek().text == "union" {
		p.pos++
		var u *plan.Union
		reason := try(func() { u = p.unionStage(span, false) })
		if reason != "" {
			// A union option the plan does not hold keeps the union step as text;
			// the steps behind it still translate.
			return &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: &plan.Opaque{Span: span, Lang: plan.KQL, Text: p.text(start, p.end), Reason: reason, What: "union"}}, nil
		}
		if u.SourceColumn != "" || u.AllTables {
			return &plan.Source{Span: span, Kind: plan.SourceNone}, []plan.Stage{u}
		}
		return &plan.Source{Span: span, Kind: plan.SourceUnion, Sub: u.Branches}, nil
	}
	var out *plan.Source
	reason := try(func() {
		out = p.table()
		if !p.done() {
			p.fail()
		}
	})
	if reason != "" {
		what := whatSource
		if t := p.toks[start]; t.kind == tIdent && (rowSources[t.text] || t.text == "union") {
			what = t.text
		}
		out = &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: p.origin(span, reason, what)}
	}
	return out, nil
}

// searchSource reads a leading "search in (tables) predicate" as the tables
// and a filter. Any other form stays one piece of text.
func (p *parser) searchSource() (*plan.Source, []plan.Stage, bool) {
	var source *plan.Source
	var filter []plan.Stage
	notes := len(p.r.q.Notes)
	q := *p
	reason := try(func() {
		q.expect("search")
		opts := q.options()
		q.hints(opts, p.span(p.pos, p.end), "kind")
		if !q.accept("in") {
			// search without tables looks at all of them: no data source.
			source = &plan.Source{Kind: plan.SourceNone}
			filter = q.searchFilter(opts, p.pos)
			return
		}
		var branches []*plan.Pipeline
		for _, item := range q.group().items() {
			table := item.table()
			if !item.done() || table.Kind != plan.SourceNamed && table.Kind != plan.SourceLet {
				item.notMapped()
			}
			branches = append(branches, &plan.Pipeline{Span: table.Span, Source: table})
		}
		at := p.span(p.pos, q.pos)
		if len(branches) == 1 {
			one := *branches[0].Source
			one.Span = at
			source = &one
		} else {
			source = &plan.Source{Span: at, Kind: plan.SourceUnion, Sub: branches}
		}
		filter = q.searchFilter(opts, q.pos)
	})
	if reason != "" {
		p.r.q.Notes = p.r.q.Notes[:notes]
		return nil, nil, false
	}
	p.pos = q.pos
	return source, filter, true
}

// searchFilter reads the predicate that fills the rest of a leading search;
// from is where the text that the filter stands for starts.
func (p *parser) searchFilter(opts map[string]string, from int) []plan.Stage {
	if p.done() {
		p.fail()
	}
	span := p.span(from, p.end)
	if p.everything() {
		return []plan.Stage{p.noEffect(span, "search")}
	}
	p.search, p.searchCS = true, opts["kind"] == "case_sensitive"
	cond := p.expr().truth().T
	if !p.done() || !hasTest(cond) {
		p.notMapped()
	}
	return p.filter(span, plan.Simplify(cond))
}

// table reads one table expression without steps.
func (p *parser) table() *plan.Source {
	start := p.pos
	first := p.peek()
	switch {
	case first.text == "(":
		inner := p.group()
		if inner.done() {
			p.fail()
		}
		sub := inner.pipeline()
		if p.accept("union") {
			u := p.unionStage(p.since(start), false)
			return &plan.Source{Span: p.since(start), Kind: plan.SourceUnion, Sub: append([]*plan.Pipeline{sub}, u.Branches...)}
		}
		return &plan.Source{Span: p.since(start), Kind: plan.SourceUnion, Sub: []*plan.Pipeline{sub}}
	case first.kind == tIdent && first.text == "union":
		p.pos++
		u := p.unionStage(p.since(start), false)
		return &plan.Source{Span: p.since(start), Kind: plan.SourceUnion, Sub: u.Branches}
	case first.kind == tIdent && rowSources[first.text] && p.r.lets[first.text] == nil && (first.text != "range" || p.peekAt(1).kind == tIdent):
		if out := p.rows(); out != nil {
			return out
		}
		p.pos = p.end
		span := p.since(start)
		reason := plan.NotMapped
		if first.text == "externaldata" {
			reason = plan.DataSource // data the user has to map
		}
		return &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: p.origin(span, reason, first.text)}
	}
	name, quoted := "", first.text == "["
	switch {
	case first.kind == tIdent && qualifiers[first.text] && p.peekAt(1).text == "(":
		for {
			p.next()
			p.group()
			if !p.accept(".") {
				break
			}
			if t := p.peek(); t.kind != tIdent || !qualifiers[t.text] || p.peekAt(1).text != "(" {
				p.name()
				break
			}
		}
		name = p.text(start, p.pos)
	case first.kind == tIdent && first.text == "table" && p.peekAt(1).text == "(":
		p.next()
		p.group()
		name = p.text(start, p.pos)
	case first.kind == tIdent && p.peekAt(1).text == "(":
		return p.invocation()
	case quoted:
		name = p.name()
	default:
		var glob bool
		name, glob = p.pattern()
		quoted = glob
	}
	span := p.since(start)
	out := &plan.Source{Span: span, Kind: plan.SourceNamed, Names: []string{name}}
	switch {
	case tabularType(p.r.params[name]):
		// A tabular parameter is the table of its schema, not the outer let
		// of the same name.
	case p.r.lets[name] != nil:
		out.Kind = plan.SourceLet
	case placeholder.MatchString(name) && !quoted:
		return &plan.Source{Span: span, Kind: plan.SourceNone}
	}
	out.Origin = p.origin(span, plan.DataSource, "")
	return out
}

// rows reads "datatable(name:type, …)[values]" and "print name = value, …"
// as the rows written there; nil, with nothing consumed, when a value is not
// a literal or the text is something else.
func (p *parser) rows() *plan.Source {
	start := p.pos
	out := &plan.Source{Kind: plan.SourceRows}
	reason := try(func() {
		switch p.next().text {
		case "datatable":
			schema := p.group()
			for _, part := range schema.split(schema.pos, schema.end, ",") {
				column := schema.sub(part[0], part[1])
				out.Names = append(out.Names, column.name())
				column.expect(":")
				column.next()
				if !column.done() {
					column.fail()
				}
			}
			body := p.group()
			end := body.end
			if end > body.pos && body.toks[end-1].text == "," {
				end--
			}
			items := values(body.sub(body.pos, end).list(), nil)
			if len(out.Names) == 0 || len(items)%len(out.Names) != 0 {
				p.fail()
			}
			for i := 0; i < len(items); i += len(out.Names) {
				out.Rows = append(out.Rows, items[i:i+len(out.Names)])
			}
		case "print":
			var row []plan.Expr
			for i, item := range p.items() {
				name, named := item.alias()
				if !named {
					name = "print_" + strconv.Itoa(i)
				}
				value := item.expr().value()
				if !item.done() {
					item.fail()
				}
				out.Names, row = append(out.Names, name), append(row, value)
			}
			out.Rows = [][]plan.Expr{row}
			p.pos = p.end
		default:
			p.fail()
		}
		for _, row := range out.Rows {
			for _, value := range row {
				if _, ok := value.(*plan.Lit); !ok {
					p.fail()
				}
			}
		}
		if !p.done() {
			p.fail()
		}
	})
	if reason != "" {
		p.pos = start
		return nil
	}
	out.Span = p.since(start)
	return out
}

// invocation reads a function used as a table: a let function or one that is
// defined outside the query.
func (p *parser) invocation() *plan.Source {
	start := p.pos
	name := p.next().text
	args := p.group()
	span := p.since(start)
	builtin := isDefaultKustoFunction(name)
	var argItems []*parser
	if fn := p.r.nativeArities[name]; fn != nil && !builtin && (fn.requiresNative || !fn.unsupported) {
		argItems = args.items()
		if fn.unsupported || fn.invalidDefault {
			p.r.nativeFault, p.r.nativeFaultSpan = errNativeStrictRefusal, span
			return &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: p.origin(span, plan.Unreadable, "native-function")}
		}
		if nativeLocalArityMismatch(fn, len(argItems)) {
			p.r.nativeFault, p.r.nativeFaultSpan = errNativeLocalArity, span
			return &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: p.origin(span, plan.Unreadable, "native-function")}
		}
	}
	// A watchlist of Microsoft Sentinel is a table of the workspace.
	if name == watchlist {
		return &plan.Source{Span: span, Kind: plan.SourceNamed, Names: []string{name}, Origin: p.origin(span, plan.DataSource, "")}
	}
	if p.r.lets[name] == nil || builtin {
		return &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: p.origin(span, plan.External, fnPrefix+strings.ToLower(name))}
	}
	if argItems == nil {
		argItems = args.items()
	}
	out := &plan.Source{Span: span, Kind: plan.SourceLet, Names: []string{name}, Origin: p.origin(span, plan.DataSource, "")}
	for _, item := range argItems {
		arg := item.expr()
		if !item.done() {
			item.fail()
		}
		out.Args = append(out.Args, arg.value())
	}
	return out
}

// options reads "name=value" parameters before the operands of a command.
func (p *parser) options() map[string]string {
	out := map[string]string{}
	for {
		i := p.pos
		if p.peek().kind != tIdent {
			return out
		}
		key := p.next().text
		for p.accept(".") && p.peek().kind == tIdent {
			key += "." + p.next().text
		}
		if !optionNames[key] && !strings.HasPrefix(key, hintPrefix) || !p.accept("=") || p.done() {
			p.pos = i
			return out
		}
		value := p.next()
		out[key] = value.text
		p.accept(",")
	}
}

// hintOptions reads the "hint.x=y" parameters of a command that takes no
// others, so that a column named like an option stays a column.
func (p *parser) hintOptions(at plan.Span) {
	if p.peek().text == "hint" {
		p.hints(p.options(), at)
	}
}

// optionNames are the parameters of the commands that are read here; hint.*
// parameters only tune how a command runs.
var optionNames = words("kind isfuzzy isouter withsource with_source flags bagexpansion with_itemindex")

const hintPrefix = "hint."

// hints records the execution hints of a command; any other option that is
// not listed in known stops the command.
func (p *parser) hints(opts map[string]string, at plan.Span, known ...string) {
	for key := range opts {
		if strings.HasPrefix(key, hintPrefix) {
			continue
		}
		found := false
		for _, k := range known {
			found = found || k == key
		}
		if !found {
			p.notMapped()
		}
	}
	for _, key := range sortedKeys(opts) {
		if strings.HasPrefix(key, hintPrefix) {
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(at, "assumed-definition", "The execution hint %s only affects performance and is not part of the plan.", key))
		}
	}
}

// unionStage reads the options and operands of union.
func (p *parser) unionStage(span plan.Span, piped bool) *plan.Union {
	at := p.span(p.pos-1, p.end)
	opts := p.options()
	if kind, ok := opts["kind"]; ok && kind != "outer" {
		p.notMapped()
	}
	if outer, ok := opts["isouter"]; ok {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(at, "assumed-definition", "union isouter is not a documented option; isouter=%s is read as kind=%s.", outer, map[string]string{"true": "outer", "false": "inner"}[outer]))
		if outer == "false" {
			p.notMapped()
		}
	}
	if fuzzy, ok := opts["isfuzzy"]; ok && fuzzy == "true" {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(at, "assumed-definition", "union isfuzzy=true only tolerates missing tables; the plan reads all the tables named."))
	}
	column := opts["withsource"] + opts["with_source"]
	p.hints(opts, at, "kind", "isfuzzy", "isouter", "withsource", "with_source")
	if p.done() {
		p.fail()
	}
	out := &plan.Union{Span: span, SourceColumn: column}
	for _, part := range p.split(p.pos, p.end, ",") {
		item := p.sub(part[0], part[1])
		if item.done() {
			p.fail()
		}
		if item.peek().text == "*" && item.pos+1 == item.end {
			out.AllTables = true
			continue
		}
		if item.peek().text == "(" && item.match[item.pos] == item.end-1 {
			item = item.group()
			if item.done() {
				p.fail()
			}
			out.Branches = append(out.Branches, item.pipeline())
			continue
		}
		source := item.table()
		if !item.done() {
			item.fail()
		}
		out.Branches = append(out.Branches, &plan.Pipeline{Span: source.Span, Source: source})
	}
	p.pos = p.end
	return out
}
