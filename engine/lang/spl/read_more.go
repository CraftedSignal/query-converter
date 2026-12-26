package spl

// Commands of the search reference that read into their own plan forms.

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// mapCmd reads map: "a looping operator that runs a search repeatedly for each
// input event or result" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/map).
// The search substitutes $field$ placeholders with the values of the input row.
func (c *command) mapCmd() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "search", "maxsearches")
	if len(toks) != 0 {
		return nil, errNotMapped
	}
	search, ok := opts["search"]
	if !ok || search.value == "" {
		return nil, errNotMapped
	}
	out := &plan.MapSearch{Span: c.span, Search: search.value}
	if o, ok := opts["maxsearches"]; ok {
		if !intText.MatchString(o.value) || strings.HasPrefix(o.value, "-") {
			return nil, errSyntax
		}
		out.MaxSearches = o.value
	}
	out.Fields = placeholders(search.value)
	return []plan.Stage{out}, nil
}

var mapPlaceholder = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_.]*)\$`)

// placeholders lists the field names a map search substitutes, in order.
func placeholders(search string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range mapPlaceholder.FindAllStringSubmatch(search, -1) {
		if m[1] == "_serial_id" || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	return out
}

// anomalydetection reads anomalydetection: "identifies anomalous events by
// computing a probability for each event" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/anomalydetection).
func (c *command) anomalydetection() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "method", "action", "threshold", "pthresh", "cutoff")
	out := &plan.AnomalyDetection{Span: c.span}
	if o, ok := opts["method"]; ok {
		out.Method = o.value
	}
	if o, ok := opts["action"]; ok {
		out.Action = o.value
	}
	if o, ok := opts["threshold"]; ok {
		out.Threshold = o.value
	} else if o, ok := opts["pthresh"]; ok {
		out.Threshold = o.value
	}
	var by []token
	for i, t := range toks {
		if t.word("by") {
			by, toks = toks[i+1:], toks[:i]
			break
		}
	}
	if len(toks) > 0 {
		list, err := names(toks)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			out.Fields = append(out.Fields, t.name())
		}
	}
	if len(by) > 0 {
		list, err := names(by)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			out.By = append(out.By, t.name())
		}
	}
	return []plan.Stage{out}, nil
}

// transpose reads transpose: "Returns the specified number of rows (search
// results) as columns (list of field values)" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/transpose).
func (c *command) transpose() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "column_name", "header_field", "include_empty")
	out := &plan.Transpose{Span: c.span}
	if o, ok := opts["column_name"]; ok {
		out.ColumnName = o.value
	}
	if o, ok := opts["header_field"]; ok {
		out.HeaderField = o.value
	}
	if o, ok := opts["include_empty"]; ok {
		out.IncludeEmpty = o.value
	}
	if len(toks) > 1 {
		return nil, errSyntax
	}
	if len(toks) == 1 {
		if toks[0].kind != tWord || !intText.MatchString(toks[0].text) {
			return nil, errSyntax
		}
		out.Limit = toks[0].text
	}
	return []plan.Stage{out}, nil
}

// untable reads untable: "Converts results from a tabular format to a format
// similar to stats output" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/untable).
func (c *command) untable() ([]plan.Stage, error) {
	list, err := names(c.toks)
	if err != nil || len(list) != 3 {
		return nil, errNotMapped
	}
	return []plan.Stage{&plan.Untable{Span: c.span, Key: list[0].name(), NameColumn: list[1].name(), ValueColumn: list[2].name()}}, nil
}

// cluster reads cluster: "groups events by similarity" and adds cluster_count
// and cluster_label (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/cluster).
func (c *command) cluster() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "showcount", "countfield", "labelfield", "field")
	if len(toks) != 0 {
		return nil, errNotMapped
	}
	out := &plan.Cluster{Span: c.span, CountField: "cluster_count", LabelField: "cluster_label"}
	if o, ok := opts["showcount"]; ok {
		out.ShowCount = truthy(o.value)
	}
	if o, ok := opts["countfield"]; ok {
		out.CountField = o.value
	}
	if o, ok := opts["labelfield"]; ok {
		out.LabelField = o.value
	}
	if o, ok := opts["field"]; ok {
		out.Field = o.value
	}
	return []plan.Stage{out}, nil
}

var trendTerm = regexp.MustCompile(`^(sma|ema|wma)([0-9]+)$`)

// trendline reads trendline: "Computes the moving averages of fields: simple
// moving average (sma), exponential moving average (ema), and weighted moving
// average (wma)" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/trendline).
func (c *command) trendline() ([]plan.Stage, error) {
	out := &plan.Trendline{Span: c.span}
	for i := 0; i < len(c.toks); {
		t := c.toks[i]
		m := trendTerm.FindStringSubmatch(strings.ToLower(t.text))
		if t.kind != tWord || m == nil || i+3 >= len(c.toks) || !c.toks[i+1].op("(") || !isName(c.toks[i+2]) || !c.toks[i+3].op(")") {
			return nil, errSyntax
		}
		term := plan.TrendTerm{Span: plan.Span{Start: t.start, End: c.toks[i+3].end}, Kind: m[1], Period: m[2], Field: c.toks[i+2].name()}
		i += 4
		if i+1 < len(c.toks) && c.toks[i].word("as") && isName(c.toks[i+1]) {
			term.Name, term.Span.End = c.toks[i+1].name(), c.toks[i+1].end
			i += 2
		}
		out.Terms = append(out.Terms, term)
	}
	if len(out.Terms) == 0 {
		return nil, errSyntax
	}
	return []plan.Stage{out}, nil
}

// mstats reads mstats: "analyze metrics" with an aggregation, a WHERE filter
// and grouping (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/mstats).
func (c *command) mstats() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "chart", "prestats", "append", "backfill", "update_period", "fillnull_value", "chunk_size")
	for name, o := range opts {
		switch name {
		case "chart", "prestats", "append":
			if truthy(o.value) {
				return nil, errNotMapped
			}
		default:
			return nil, errNotMapped
		}
	}
	at := -1
	for i, t := range toks {
		if t.word("where") {
			at = i
			break
		}
	}
	if at < 0 {
		return nil, errNotMapped
	}
	aggToks, rest := toks[:at], toks[at+1:]
	byAt := -1
	for i, t := range rest {
		if t.word("by") || t.word("groupby") {
			byAt = i
			break
		}
	}
	var whereToks, byToks []token
	if byAt >= 0 {
		whereToks, byToks = rest[:byAt], rest[byAt+1:]
	} else {
		whereToks = rest
	}
	spanOpts, byToks := options(byToks, "span")
	out := &plan.Mstats{Span: c.span}
	if o, ok := spanOpts["span"]; ok {
		out.TimeSpan = o.value
	}
	for i := 0; i < len(aggToks); {
		if aggToks[i].op(",") {
			i++
			continue
		}
		a, next, err := c.r.aggregate(aggToks, i)
		if err != nil {
			return nil, err
		}
		out.Aggs, i = append(out.Aggs, a), next
	}
	if len(out.Aggs) == 0 {
		return nil, errSyntax
	}
	if len(whereToks) > 0 {
		n, err := c.r.parseSearch(whereToks)
		if err != nil {
			return nil, err
		}
		if cond := n.condition(); cond != nil {
			out.Where = plan.Simplify(cond)
		}
	}
	if len(byToks) > 0 {
		keys, err := c.keys(byToks, nil)
		if err != nil {
			return nil, err
		}
		out.Keys = keys
	}
	return []plan.Stage{out}, nil
}

// foreach reads foreach: "run a subsearch that includes a template to iterate
// over" fields (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/foreach).
func (c *command) foreach() ([]plan.Stage, error) {
	own := c.r.masked[c.span.Start:c.span.End]
	open := strings.IndexByte(own, '[')
	if open < 0 {
		return nil, errNotMapped
	}
	depth, close := 0, -1
	for i := open; i < len(own); i++ {
		switch own[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				close = i
			}
		}
		if close >= 0 {
			break
		}
	}
	if close < 0 {
		return nil, errSyntax
	}
	prefix := lexSearch(c.r.masked, c.toks[0].start, c.span.Start+open)
	opts, toks := options(prefix, "mode", "fieldstr", "delim", "uselower")
	if len(opts) != 0 {
		return nil, errNotMapped
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	out := &plan.Foreach{Span: c.span, Body: strings.TrimSpace(own[open+1 : close])}
	for _, t := range list {
		out.Fields = append(out.Fields, t.name())
	}
	return []plan.Stage{out}, nil
}

// gentimes reads gentimes: "Generates timestamp results starting with the exact
// time specified as start time" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/gentimes).
func (c *command) gentimes() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "start", "end", "increment")
	if len(toks) != 0 {
		return nil, errNotMapped
	}
	start, ok := opts["start"]
	if !ok {
		return nil, errSyntax
	}
	out := &plan.Gentimes{Span: c.span, Start: start.value}
	if o, ok := opts["end"]; ok {
		out.End = o.value
	}
	if o, ok := opts["increment"]; ok {
		out.Increment = o.value
	}
	return []plan.Stage{out}, nil
}

// predict reads predict: "forecasts values for one or more sets of time-series
// data" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/predict).
func (c *command) predict() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "algorithm", "future_timespan", "holdback")
	if len(opts) > 0 && len(toks) == 0 {
		return nil, errSyntax
	}
	list, err := names(toks)
	if err != nil {
		return nil, err
	}
	out := &plan.Predict{Span: c.span}
	for _, t := range list {
		out.Fields = append(out.Fields, t.name())
	}
	if o, ok := opts["algorithm"]; ok {
		out.Algorithm = o.value
	}
	if o, ok := opts["future_timespan"]; ok {
		out.FutureTimespan = o.value
	}
	if o, ok := opts["holdback"]; ok {
		out.Holdback = o.value
	}
	return []plan.Stage{out}, nil
}

// kmeans reads kmeans: "Partitions the events into k clusters, with each
// cluster defined by its mean value" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/kmeans).
func (c *command) kmeans() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "k", "maxiters", "t", "showcentroid", "cfield", "reps", "dt")
	for name := range opts {
		if name != "k" {
			return nil, errNotMapped
		}
	}
	out := &plan.Kmeans{Span: c.span}
	if o, ok := opts["k"]; ok {
		out.K = o.value
	}
	if len(toks) > 0 {
		list, err := names(toks)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			out.Fields = append(out.Fields, t.name())
		}
	}
	return []plan.Stage{out}, nil
}

// xyseries reads xyseries: "Converts results into a tabular format that is
// suitable for graphing" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/xyseries).
func (c *command) xyseries() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "grouped", "sep", "format")
	for name := range opts {
		if name != "grouped" || truthy(opts[name].value) {
			return nil, errNotMapped
		}
	}
	list, err := names(toks)
	if err != nil || len(list) < 3 {
		return nil, errNotMapped
	}
	out := &plan.Xyseries{Span: c.span, XField: list[0].name(), YNameField: list[1].name()}
	for _, t := range list[2:] {
		out.YDataFields = append(out.YDataFields, t.name())
	}
	return []plan.Stage{out}, nil
}

// outputlookup reads outputlookup: "Writes search results to a static lookup
// table, or KV store collection" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/outputlookup).
func (c *command) outputlookup() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "append", "create_empty", "override_if_empty", "max", "key_field", "allow_updates", "createinapp", "create_context", "output_format")
	if len(opts) != 0 || len(toks) != 1 || !isName(toks[0]) {
		return nil, errNotMapped
	}
	return []plan.Stage{&plan.OutputLookup{Span: c.span, Filename: toks[0].name()}}, nil
}

// outputcsv reads outputcsv: "saves search results to the specified CSV file"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/outputcsv).
func (c *command) outputcsv() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "append", "create_empty", "override_if_empty", "dispatch", "usexml", "singlefile")
	if len(opts) != 0 || len(toks) != 1 || !isName(toks[0]) {
		return nil, errNotMapped
	}
	return []plan.Stage{&plan.OutputCSV{Span: c.span, Filename: toks[0].name()}}, nil
}

// formatCmd reads format: "formats the results into a single result and places
// that result into a new field called search" (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/format).
func (c *command) formatCmd() ([]plan.Stage, error) {
	opts, toks := options(c.toks, "mvsep", "maxresults", "emptystr")
	if len(toks) != 0 {
		return nil, errNotMapped
	}
	for name := range opts {
		if name != "maxresults" {
			return nil, errNotMapped
		}
	}
	out := &plan.Format{Span: c.span}
	if o, ok := opts["maxresults"]; ok {
		out.MaxResults = o.value
	}
	return []plan.Stage{out}, nil
}
