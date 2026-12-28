package spl

import (
	"encoding/csv"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// namedSource is a dataset named by a command; text is what an SPL writer
// writes back.
func (c *command) namedSource(name, text string) *plan.Source {
	return &plan.Source{Span: c.span, Kind: plan.SourceNamed, Names: []string{name},
		Origin: &plan.Opaque{Span: c.span, Lang: plan.SPL, Text: text, Reason: plan.DataSource}}
}

func (c *command) opaqueSource(reason plan.Reason, what string) {
	c.p.Source = &plan.Source{Span: c.span, Kind: plan.SourceOpaque, Origin: c.opaque(reason, what)}
}

// generators make their own rows.
var generators = map[string]bool{
	"makeresults": true, "rest": true, "gentimes": true, "metadata": true, "metasearch": true, "datamodel": true,
	"pivot": true, "dbxquery": true, "history": true, "mcatalog": true, "mstats": true, "eventcount": true,
	"walklex": true, "searchtxn": true, "loadjob": true, "savedsearch": true,
}

// stored are the generators whose rows the user has to map to data of the
// target: they read what Splunk holds.
var stored = map[string]bool{
	"rest": true, "metadata": true, "datamodel": true, "dbxquery": true, "history": true, "mcatalog": true, "eventcount": true, "walklex": true,
}

// generates reports a generating command other than search.
func generates(name string) bool {
	switch name {
	case "inputlookup", "tstats", "from", "multisearch", "union":
		return true
	}
	return generators[name]
}

// generating reads a command that starts a pipeline with rows of its own.
func (c *command) generating() bool {
	if !c.first {
		return false
	}
	switch {
	case c.name == "loadjob" || c.name == "savedsearch":
		c.opaqueSource(plan.External, c.name)
	case c.name == "makeresults" && c.data():
	case stored[c.name]:
		c.opaqueSource(plan.DataSource, c.name)
	case generators[c.name]:
		c.opaqueSource(plan.NotMapped, c.name)
	case c.name == "inputlookup":
		c.inputlookup()
	case c.name == "inputcsv":
		c.inputcsv()
	case c.name == "mstats":
		stages, err := c.mstats()
		if err != nil {
			c.opaqueSource(plan.NotMapped, c.name)
			return true
		}
		c.p.Stages = append(c.p.Stages, stages...)
	case c.name == "gentimes":
		stages, err := c.gentimes()
		if err != nil {
			c.opaqueSource(plan.NotMapped, c.name)
			return true
		}
		c.p.Stages = append(c.p.Stages, stages...)
	case c.name == "from":
		c.from()
	case c.name == "multisearch" || c.name == "union":
		subs, err := c.branches()
		if err != nil {
			c.opaqueSource(plan.NotMapped, c.name)
			return true
		}
		c.p.Source = &plan.Source{Span: c.span, Kind: plan.SourceUnion, Sub: subs}
	default:
		return false
	}
	return true
}

func (c *command) inputlookup() {
	opts, toks := options(c.toks, "append", "start", "max", "strict")
	var cond plan.Expr
	if len(toks) > 2 && toks[1].word("where") {
		n, err := c.r.parseSearch(toks[2:])
		if err != nil {
			c.opaqueSource(plan.Unreadable, c.name)
			return
		}
		cond, toks = n.condition(), toks[:1]
	}
	delete(opts, "append") // there are no rows yet to append to
	if len(toks) != 1 || !isName(toks[0]) || len(opts) != 0 {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	c.p.Source = c.namedSource(toks[0].name(), c.text())
	if cond != nil {
		c.add(&plan.Filter{Span: c.span, Cond: plan.Simplify(cond)})
	}
}

// inputcsv reads inputcsv: "loads search results from the specified .csv file"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/inputcsv).
func (c *command) inputcsv() {
	opts, toks := options(c.toks, "append", "start", "max", "strict", "dispatch", "events")
	if len(opts) != 0 || len(toks) != 1 || !isName(toks[0]) {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	c.p.Source = c.namedSource(toks[0].name(), c.text())
}

func (c *command) from() {
	kind, inline, at, ok := fromKind(c.r.masked, c.toks)
	if !ok {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	name, end, ok := fromName(c.toks, at, inline)
	if !ok {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	if end != len(c.toks) {
		c.opaqueSource(plan.NotMapped, c.name)
		return
	}
	if kind == "savedsearch" {
		c.opaqueSource(plan.External, c.name)
		return
	}
	c.p.Source = c.namedSource(name, c.text())
}

// fromKind reads a source kind and its separator from the command's native
// search tokens. inline is the dataset suffix of a compact kind:dataset token.
func fromKind(text string, toks []token) (kind, inline string, at int, ok bool) {
	if len(toks) == 0 || toks[0].kind != tWord {
		return "", "", 0, false
	}
	first := toks[0].text
	if colon := strings.IndexByte(first, ':'); colon >= 0 {
		kind, inline = strings.ToLower(first[:colon]), first[colon+1:]
		at = 1
	} else {
		kind, at = strings.ToLower(first), 1
		if at < len(toks) && toks[at].kind == tWord && strings.HasPrefix(toks[at].text, ":") {
			inline, at = toks[at].text[1:], at+1
		} else if at < len(toks) && hasSpace(text[toks[0].end:toks[at].start]) {
			// A whitespace gap is the documented separator.
		} else {
			return "", "", 0, false
		}
	}
	switch kind {
	case "datamodel", "lookup", "savedsearch":
		return kind, inline, at, true
	default:
		return "", "", 0, false
	}
}

// fromName reads a dataset name. Quoted components use the native token's
// decoder; bare components are checked as bounded identifier pieces.
func fromName(toks []token, at int, inline string) (string, int, bool) {
	var names []string
	if inline != "" {
		name, ok := bareFromName(inline)
		return name, at, ok
	}
	if at >= len(toks) {
		return "", at, false
	}
	for {
		t := toks[at]
		var name string
		switch t.kind {
		case tString:
			name = t.name()
			if name == "" {
				return "", at, false
			}
		case tWord:
			var ok bool
			name, ok = bareFromName(t.text)
			if !ok {
				return "", at, false
			}
		default:
			return "", at, false
		}
		names = append(names, name)
		at++
		if at >= len(toks) || toks[at].kind != tWord || toks[at].text != "." {
			break
		}
		dot := toks[at]
		if dot.start != toks[at-1].end || at+1 >= len(toks) || toks[at+1].start != dot.end {
			return "", at, false
		}
		at++
	}
	return strings.Join(names, "."), at, true
}

func bareFromName(text string) (string, bool) {
	if text == "" {
		return "", false
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '.' {
			if i == 0 || i+1 == len(text) || text[i-1] == '.' {
				return "", false
			}
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "", false
		}
	}
	return text, text[len(text)-1] != '.'
}

func hasSpace(text string) bool {
	for i := 0; i < len(text); i++ {
		if isSpace(text[i]) {
			return true
		}
	}
	return false
}

// data reads makeresults with the rows written as its data. Other arguments
// make rows of their own.
func (c *command) data() bool {
	opts, toks := options(c.toks, "format", "data")
	text, ok := opts["data"]
	if !ok || len(toks) != 0 || len(opts) != 2 {
		return false
	}
	read := jsonRows
	switch strings.ToLower(opts["format"].value) {
	case "json":
	case "csv":
		read = csvRows
	default:
		return false
	}
	names, rows, ok := read(text.value)
	if !ok || len(names) == 0 || len(rows) == 0 {
		return false
	}
	for _, row := range rows {
		for _, v := range row {
			v.(*plan.Lit).Span = c.span
		}
	}
	c.p.Source = &plan.Source{Span: c.span, Kind: plan.SourceRows, Names: names, Rows: rows}
	return true
}

// jsonRows reads an array of objects that all name the same columns, in the
// order of the first.
func jsonRows(text string) ([]string, [][]plan.Expr, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	open := func(want json.Delim) bool {
		t, err := dec.Token()
		return err == nil && t == want
	}
	if !open('[') {
		return nil, nil, false
	}
	var names []string
	var rows [][]plan.Expr
	for dec.More() {
		if !open('{') {
			return nil, nil, false
		}
		var row []plan.Expr
		for dec.More() {
			key, err := dec.Token()
			name, isName := key.(string)
			if err != nil || !isName {
				return nil, nil, false
			}
			if rows == nil {
				names = append(names, name)
			} else if len(row) >= len(names) || names[len(row)] != name {
				return nil, nil, false
			}
			value, err := dec.Token()
			if err != nil {
				return nil, nil, false
			}
			cell := &plan.Lit{}
			switch v := value.(type) {
			case nil:
				cell.Kind = plan.Null
			case string:
				cell.Kind, cell.Text = plan.String, v
			case bool:
				cell.Kind, cell.Text = plan.Bool, strconv.FormatBool(v)
			case json.Number:
				cell.Kind, cell.Text = plan.Int, v.String()
				if strings.ContainsAny(cell.Text, ".eE") {
					cell.Kind = plan.Float
				}
			default:
				return nil, nil, false
			}
			row = append(row, cell)
		}
		if !open('}') || len(row) != len(names) {
			return nil, nil, false
		}
		rows = append(rows, row)
	}
	_, err := dec.Token()
	return names, rows, err == nil
}

func csvRows(text string) ([]string, [][]plan.Expr, bool) {
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil || len(records) < 2 {
		return nil, nil, false
	}
	var rows [][]plan.Expr
	for _, record := range records[1:] {
		row := make([]plan.Expr, len(record))
		for i, v := range record {
			row[i] = literal(v, false, plan.Span{})
		}
		rows = append(rows, row)
	}
	return records[0], rows, true
}
