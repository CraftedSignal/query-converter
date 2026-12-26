package spl

import (
	"encoding/csv"
	"encoding/json"
	"regexp"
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

var (
	fromDataset = regexp.MustCompile(`(?i)^from\s+(datamodel|inputlookup|lookup|savedsearch)\s*[:= ]\s*((?:"[^"]*"|[A-Za-z0-9_\-]+)(?:\.(?:"[^"]*"|[A-Za-z0-9_\-]+))*)(?:\s+where\s+(.+))?$`)
	quoteMarks  = strings.NewReplacer(`"`, "")
)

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
	text := c.r.masked[c.span.Start:c.span.End]
	m := fromDataset.FindStringSubmatch(text)
	switch {
	case m == nil:
		c.opaqueSource(plan.NotMapped, c.name)
	case strings.EqualFold(m[1], "savedsearch"):
		c.opaqueSource(plan.External, c.name)
	default:
		fromText := text
		if m[3] != "" {
			at := strings.Index(strings.ToLower(text), " where ")
			if at >= 0 {
				fromText = text[:at]
			}
		}
		c.p.Source = c.namedSource(quoteMarks.Replace(m[2]), fromText)
		if m[3] != "" {
			at := strings.Index(strings.ToLower(text), " where ")
			toks := lexSearch(c.r.masked, c.span.Start+at+7, c.span.End)
			n, err := c.r.parseSearch(toks)
			if err != nil {
				c.keep(plan.Unreadable, "from")
				return
			}
			cond := n.condition()
			if cond == nil {
				cond = &plan.Lit{Span: c.span, Kind: plan.Bool, Text: "true"}
			}
			c.add(&plan.Filter{Span: c.span, Cond: plan.Simplify(cond)})
		}
	}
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
