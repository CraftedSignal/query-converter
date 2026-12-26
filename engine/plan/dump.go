package plan

import (
	"strconv"
	"strings"
)

// Dump renders q as text without spans. It is the format of the readers'
// expectation files and the definition of "the same plan": two queries are
// equal when their dumps are equal.
//
//	kql
//	draft                                   only when Draft is set
//	block metadata sigma "title: x"
//	let Limit = 5
//	let Bad = {source named [T] | filter (gt $n 1)}
//	source named [SecurityEvent]
//	filter (and (eq $EventID 4625) (contains~ $Account "adm"))
//	limit 10
//
// Expressions: $name is a field ($`odd name` when it has other characters
// than letters, digits, _ . @ -; $?name when marked optional), $* the whole event, $@time the event time, "text" a string, 5 and
// 1.5 numbers, true false null, time(...) and span(5m). A trailing ~ on an
// operator means "ignore case". (not! X) is the strict negation.
func Dump(q *Query) string {
	var b strings.Builder
	b.WriteString(q.Lang + "\n")
	if q.Draft {
		b.WriteString("draft\n")
	}
	for _, block := range q.Blocks {
		b.WriteString("block " + dumpOpaque(block) + "\n")
	}
	for _, let := range q.Lets {
		b.WriteString("let " + let.Name)
		if let.Params != nil {
			parts := make([]string, len(let.Params))
			for i, p := range let.Params {
				parts[i] = p.Name
				if p.Type != "" {
					parts[i] += ":" + p.Type
				}
				if p.Default != nil {
					parts[i] += "=" + DumpExpr(p.Default)
				}
			}
			b.WriteString("(" + strings.Join(parts, ", ") + ")")
		}
		switch {
		case let.Opaque != nil:
			b.WriteString(" = opaque " + dumpOpaque(let.Opaque))
		case let.Table != nil:
			b.WriteString(" = " + DumpPipeline(let.Table))
		default:
			b.WriteString(" = " + DumpExpr(let.Value))
		}
		b.WriteString("\n")
	}
	if q.Root != nil {
		if q.Root.Source != nil {
			b.WriteString(dumpSource(q.Root.Source) + "\n")
		}
		for _, st := range q.Root.Stages {
			b.WriteString(DumpStage(st) + "\n")
		}
	}
	return b.String()
}

// DumpPipeline renders a pipeline on one line: {source ... | stage | stage}.
func DumpPipeline(p *Pipeline) string {
	if p == nil {
		return "{}"
	}
	var parts []string
	if p.Source != nil {
		parts = append(parts, dumpSource(p.Source))
	}
	for _, st := range p.Stages {
		parts = append(parts, DumpStage(st))
	}
	return "{" + strings.Join(parts, " | ") + "}"
}

func dumpOpaque(o *Opaque) string {
	out := string(o.Reason) + " " + o.Lang
	if o.What != "" {
		out += " " + o.What
	}
	if o.Carrier {
		out += " carrier"
	}
	return out + " " + strconv.Quote(o.Text)
}

func dumpSource(s *Source) string {
	out := "source "
	switch s.Kind {
	case SourceNone:
		out += "none"
	case SourceNamed:
		out += "named [" + strings.Join(s.Names, ", ") + "]"
	case SourceUnion:
		parts := make([]string, len(s.Sub))
		for i, sub := range s.Sub {
			parts[i] = DumpPipeline(sub)
		}
		out += "union " + strings.Join(parts, " ")
	case SourceLet:
		out += "let " + strings.Join(s.Names, ", ")
	case SourceOpaque:
		out += "opaque"
	case SourceRows:
		rows := make([]string, len(s.Rows))
		for i, row := range s.Rows {
			cells := make([]string, len(row))
			for j, cell := range row {
				cells[j] = DumpExpr(cell)
			}
			rows[i] = "(" + strings.Join(cells, " ") + ")"
		}
		out += "rows [" + strings.Join(s.Names, ", ") + "] [" + strings.Join(rows, " ") + "]"
	}
	if len(s.Args) > 0 {
		out += " args " + dumpList(s.Args)
	}
	if s.Origin != nil {
		out += " origin " + dumpOpaque(s.Origin)
	}
	return out
}

func dumpList(items []Expr) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = DumpExpr(item)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func dumpSortKeys(keys []SortKey) string {
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = DumpExpr(key.Value)
		if key.Desc {
			parts[i] += " desc"
		} else {
			parts[i] += " asc"
		}
		switch key.Nulls {
		case NullsFirst:
			parts[i] += " nulls-first"
		case NullsLast:
			parts[i] += " nulls-last"
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func dumpCols(cols []Col) string {
	parts := make([]string, len(cols))
	for i, col := range cols {
		parts[i] = dumpName(col.Name)
		if col.Glob {
			parts[i] += "*glob"
		}
		if col.From != nil {
			parts[i] += "=" + DumpExpr(col.From)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func dumpJoinKeys(keys []JoinKey) string {
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = dumpName(key.Left) + "=" + dumpName(key.Right)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func dumpNames(names []string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = dumpName(name)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// DumpStage renders one stage on one line.
func DumpStage(st Stage) string {
	switch x := st.(type) {
	case *Filter:
		return "filter " + DumpExpr(x.Cond)
	case *Extend:
		parts := make([]string, len(x.Sets))
		for i, set := range x.Sets {
			parts[i] = dumpName(set.Name) + "=" + DumpExpr(set.Value)
		}
		head := "extend "
		if x.Sequential {
			head = "extend sequential "
		}
		return head + strings.Join(parts, ", ")
	case *Project:
		mode := map[ProjectMode]string{Keep: "keep", Drop: "drop", Rename: "rename", Reorder: "reorder"}[x.Mode]
		return "project " + mode + " " + dumpCols(x.Cols)
	case *Aggregate:
		head := map[AggScope]string{PerGroup: "aggregate", PerRow: "aggregate per-row", Running: "aggregate running"}[x.Scope]
		if x.Window != "" {
			head += " window=" + x.Window
		}
		if x.AcrossKeys {
			head += " across-keys"
		}
		if x.SkipCurrent {
			head += " before"
		}
		if x.KeepMissing {
			head += " keep-missing"
		}
		keys := make([]string, len(x.Keys))
		for i, key := range x.Keys {
			keys[i] = dumpName(key.Name)
			if key.Value != nil {
				keys[i] += "=" + DumpExpr(key.Value)
			}
		}
		aggs := make([]string, len(x.Aggs))
		for i, agg := range x.Aggs {
			aggs[i] = dumpAgg(agg)
		}
		return head + " by [" + strings.Join(keys, ", ") + "] [" + strings.Join(aggs, ", ") + "]"
	case *Sort:
		return "sort " + dumpSortKeys(x.Keys)
	case *Limit:
		if x.Tail {
			return "limit tail " + x.N
		}
		return "limit " + x.N
	case *Unsorted:
		return "unsorted"
	case *Top:
		return "top " + x.N + " " + dumpSortKeys(x.Keys)
	case *Dedup:
		head := "dedup "
		if x.N != "" {
			head += x.N + " "
		}
		if x.KeepMissing {
			head += "keep-missing "
		}
		return head + dumpList(x.Keys)
	case *Join:
		head := "join " + string(x.Kind)
		if x.FirstMatch {
			head += " first-match"
		}
		return head + " on " + dumpJoinKeys(x.Keys) + " " + DumpPipeline(x.Right)
	case *Union:
		parts := make([]string, len(x.Branches))
		for i, branch := range x.Branches {
			parts[i] = DumpPipeline(branch)
		}
		head := "union"
		if x.SourceColumn != "" {
			head += " withsource " + dumpName(x.SourceColumn)
		}
		if x.AllTables {
			head += " all"
		}
		return head + " " + strings.Join(parts, " ")
	case *Lookup:
		table := dumpName(x.Table)
		if x.Right != nil {
			table = DumpPipeline(x.Right)
		}
		out := "lookup " + table + " on " + dumpJoinKeys(x.Keys)
		if x.Cidr {
			out += " cidr"
		}
		if x.Out != nil {
			out += " out " + dumpCols(x.Out)
		}
		return out
	case *Extract:
		return "extract " + DumpExpr(x.From) + " " + strconv.Quote(x.Regex) + " " + dumpNames(x.Names)
	case *Expand:
		if len(x.Fields) > 0 {
			return "expand parallel " + dumpNames(x.Fields)
		}
		return "expand " + dumpName(x.Field)
	case *Sequence:
		head := "sequence"
		if !x.Ordered {
			head += " unordered"
		}
		if len(x.By) > 0 {
			head += " by " + dumpNames(x.By)
		}
		if x.MaxSpan != nil {
			head += " within " + DumpExpr(x.MaxSpan)
		}
		for _, step := range x.Steps {
			head += " " + dumpSeqStep(step)
		}
		if x.Until != nil {
			head += " until " + dumpSeqStep(*x.Until)
		}
		return head
	case *Pivot:
		head := "pivot by " + dumpKeys(x.Keys) + " split " + dumpKeys(x.Split) + " " + dumpAggList(x.Aggs)
		if x.Limit != "" {
			head += " limit " + x.Limit
		}
		if x.UseNull {
			head += " usenull"
		}
		return head
	case *Totals:
		head := "totals"
		if x.Row {
			head += " row"
		}
		if x.Col {
			head += " col"
		}
		if x.Label != "" {
			head += " label " + dumpName(x.Label)
		}
		if x.LabelField != "" {
			head += " labelfield " + dumpName(x.LabelField)
		}
		if len(x.Fields) > 0 {
			head += " fields " + dumpNames(x.Fields)
		}
		return head
	case *Transaction:
		head := "transaction"
		if len(x.By) > 0 {
			head += " by " + dumpNames(x.By)
		}
		if x.Start != nil {
			head += " start " + DumpExpr(x.Start)
		}
		if x.End != nil {
			head += " end " + DumpExpr(x.End)
		}
		if x.MaxSpan != nil {
			head += " maxspan " + DumpExpr(x.MaxSpan)
		}
		if x.MaxPause != nil {
			head += " maxpause " + DumpExpr(x.MaxPause)
		}
		return head
	case *BagUnpack:
		out := "bag-unpack " + dumpName(x.Column)
		if x.Prefix != "" {
			out += " prefix " + dumpName(x.Prefix)
		}
		return out
	case *MakeSeries:
		head := "make-series by " + dumpKeys(x.Keys) + " on " + dumpName(x.TimeColumn)
		if x.From != nil {
			head += " from " + DumpExpr(x.From)
		}
		if x.To != nil {
			head += " to " + DumpExpr(x.To)
		}
		if x.Step != nil {
			head += " step " + DumpExpr(x.Step)
		}
		head += " " + dumpAggList(x.Aggs)
		if x.Default != nil {
			head += " default " + DumpExpr(x.Default)
		}
		return head
	case *MvApply:
		head := "mv-apply"
		if x.Name != "" {
			head += " " + dumpName(x.Name)
		}
		if x.Value != nil {
			head += "=" + DumpExpr(x.Value)
		}
		if x.Sub != nil {
			head += " " + DumpPipeline(x.Sub)
		}
		return head
	case *TopNested:
		parts := make([]string, len(x.Levels))
		for i, level := range x.Levels {
			head := "top-nested"
			if level.N != "" {
				head += " " + level.N
			}
			head += " of " + dumpNames(level.Of)
			if len(level.By) > 0 {
				head += " by " + dumpAggList(level.By)
			}
			if level.WithOthers {
				head += " with-others"
			}
			parts[i] = head
		}
		return strings.Join(parts, " ")
	case *MapSearch:
		out := "map search " + strconv.Quote(x.Search)
		if len(x.Fields) > 0 {
			out += " fields " + dumpNames(x.Fields)
		}
		if x.MaxSearches != "" {
			out += " maxsearches " + x.MaxSearches
		}
		return out
	case *AnomalyDetection:
		out := "anomalydetection"
		if len(x.Fields) > 0 {
			out += " fields " + dumpNames(x.Fields)
		}
		if len(x.By) > 0 {
			out += " by " + dumpNames(x.By)
		}
		if x.Method != "" {
			out += " method " + x.Method
		}
		if x.Threshold != "" {
			out += " threshold " + x.Threshold
		}
		if x.Action != "" {
			out += " action " + x.Action
		}
		return out
	case *Transpose:
		out := "transpose"
		if x.Limit != "" {
			out += " " + x.Limit
		}
		if x.ColumnName != "" {
			out += " column_name " + dumpName(x.ColumnName)
		}
		if x.HeaderField != "" {
			out += " header_field " + dumpName(x.HeaderField)
		}
		if x.IncludeEmpty != "" {
			out += " include_empty " + x.IncludeEmpty
		}
		return out
	case *FillNull:
		return "fillnull " + DumpExpr(x.Value)
	case *Tstats:
		out := "tstats"
		if x.SummariesOnly != "" {
			out += " summariesonly " + x.SummariesOnly
		}
		if x.AllowOldSummaries != "" {
			out += " allow_old_summaries " + x.AllowOldSummaries
		}
		out += " from " + dumpName(x.Datamodel)
		if x.Where != nil {
			out += " where " + DumpExpr(x.Where)
		}
		out += " " + dumpAggList(x.Aggs)
		if len(x.Keys) > 0 {
			out += " by " + dumpKeys(x.Keys)
		}
		return out
	case *TopValues:
		out := "top " + x.N
		if len(x.Fields) > 0 {
			out += " fields " + dumpNames(x.Fields)
		}
		if len(x.By) > 0 {
			out += " by " + dumpNames(x.By)
		}
		out += " countfield " + dumpName(x.CountField)
		out += " percentfield " + dumpName(x.PercentField)
		if x.ShowCount {
			out += " showcount"
		}
		if x.ShowPercent {
			out += " showperc"
		}
		if x.OtherStr != "" {
			out += " otherstr " + dumpName(x.OtherStr)
		}
		return out
	case *Makemv:
		return "makemv " + dumpName(x.Field) + " tokenizer " + strconv.Quote(x.Tokenizer)
	case *Bucket:
		return "bucket " + dumpName(x.Field) + " bins " + x.Bins
	case *Untable:
		return "untable " + dumpName(x.Key) + " " + dumpName(x.NameColumn) + " " + dumpName(x.ValueColumn)
	case *Cluster:
		out := "cluster"
		if x.ShowCount {
			out += " showcount"
		}
		if x.CountField != "" {
			out += " countfield " + dumpName(x.CountField)
		}
		if x.LabelField != "" {
			out += " labelfield " + dumpName(x.LabelField)
		}
		if x.Field != "" {
			out += " field " + dumpName(x.Field)
		}
		return out
	case *Trendline:
		parts := make([]string, len(x.Terms))
		for i, term := range x.Terms {
			parts[i] = term.Kind + term.Period + "(" + dumpName(term.Field) + ")"
			if term.Name != "" {
				parts[i] += " as " + dumpName(term.Name)
			}
		}
		return "trendline " + strings.Join(parts, " ")
	case *Mstats:
		out := "mstats " + dumpAggList(x.Aggs)
		if x.Where != nil {
			out += " where " + DumpExpr(x.Where)
		}
		if len(x.Keys) > 0 {
			out += " by " + dumpKeys(x.Keys)
		}
		if x.TimeSpan != "" {
			out += " span " + x.TimeSpan
		}
		return out
	case *Foreach:
		return "foreach " + dumpNames(x.Fields) + " " + strconv.Quote(x.Body)
	case *Gentimes:
		out := "gentimes"
		if x.Start != "" {
			out += " start " + x.Start
		}
		if x.End != "" {
			out += " end " + x.End
		}
		if x.Increment != "" {
			out += " increment " + x.Increment
		}
		return out
	case *Predict:
		out := "predict " + dumpNames(x.Fields)
		if x.FutureTimespan != "" {
			out += " future_timespan " + x.FutureTimespan
		}
		if x.Algorithm != "" {
			out += " algorithm " + x.Algorithm
		}
		if x.Holdback != "" {
			out += " holdback " + x.Holdback
		}
		return out
	case *Kmeans:
		out := "kmeans"
		if x.K != "" {
			out += " k " + x.K
		}
		if len(x.Fields) > 0 {
			out += " fields " + dumpNames(x.Fields)
		}
		return out
	case *Xyseries:
		return "xyseries " + dumpName(x.XField) + " " + dumpName(x.YNameField) + " " + dumpNames(x.YDataFields)
	case *OutputLookup:
		return "outputlookup " + dumpName(x.Filename)
	case *OutputCSV:
		return "outputcsv " + dumpName(x.Filename)
	case *Format:
		out := "format"
		if x.MaxResults != "" {
			out += " maxresults " + x.MaxResults
		}
		return out
	case *Opaque:
		return "opaque " + dumpOpaque(x)
	}
	return "unknown-stage"
}

func dumpKeys(keys []Key) string {
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = dumpName(key.Name)
		if key.Value != nil {
			parts[i] += "=" + DumpExpr(key.Value)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func dumpAggList(aggs []Agg) string {
	parts := make([]string, len(aggs))
	for i, agg := range aggs {
		parts[i] = dumpAgg(agg)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func dumpAgg(agg Agg) string {
	name := agg.Fn
	if name == "" {
		name = "?" + agg.Native
	}
	args := make([]string, len(agg.Args))
	for j, arg := range agg.Args {
		args[j] = DumpExpr(arg)
	}
	head := dumpName(agg.Name)
	if len(agg.Names) > 0 {
		head = "(" + strings.Join(agg.Names, ", ") + ")"
	}
	out := head + "=" + name + "(" + strings.Join(args, " ") + ")"
	if agg.Cond != nil {
		out += " if " + DumpExpr(agg.Cond)
	}
	if agg.Max != "" {
		out += " max " + agg.Max
	}
	return out
}

func dumpSeqStep(step SeqStep) string {
	out := "["
	if step.Missing {
		out += "missing "
	}
	out += DumpExpr(step.Cond)
	if len(step.By) > 0 {
		out += " by " + dumpNames(step.By)
	}
	if step.Runs != "" {
		out += " runs " + step.Runs
	}
	return out + "]"
}

func plainName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '@' || r == '-') {
			return false
		}
	}
	return true
}

func dumpName(name string) string {
	if plainName(name) {
		return name
	}
	return "`" + name + "`"
}

func dumpGlob(tokens []GlobTok) string {
	var b strings.Builder
	for _, tok := range tokens {
		switch {
		case tok.Any:
			b.WriteString("*")
		case tok.One:
			b.WriteString("?")
		default:
			b.WriteString(strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`).Replace(tok.Lit))
		}
	}
	return strconv.Quote(b.String())
}

// DumpExpr renders one expression on one line.
func DumpExpr(e Expr) string {
	ci := func(on bool) string {
		if on {
			return "~"
		}
		return ""
	}
	switch x := e.(type) {
	case nil:
		return "nil"
	case *Field:
		if x.Optional {
			return "$?" + dumpName(x.Name)
		}
		return "$" + dumpName(x.Name)
	case *AnyField:
		return "$*"
	case *EventTime:
		return "$@time"
	case *Lit:
		switch x.Kind {
		case String:
			return strconv.Quote(x.Text)
		case Null:
			return "null"
		case Time:
			return "time(" + x.Text + ")"
		case Duration:
			return "span(" + x.Text + ")"
		}
		return x.Text
	case *And:
		return "(and " + strings.Trim(dumpList(x.Items), "[]") + ")"
	case *Or:
		return "(or " + strings.Trim(dumpList(x.Items), "[]") + ")"
	case *Not:
		if x.Strict {
			return "(not! " + DumpExpr(x.X) + ")"
		}
		return "(not " + DumpExpr(x.X) + ")"
	case *Cmp:
		return "(" + string(x.Op) + ci(x.CI) + " " + DumpExpr(x.L) + " " + DumpExpr(x.R) + ")"
	case *Match:
		head := string(x.Kind)
		if x.Kind == Regex && x.Full {
			head = "fullregex"
		}
		if x.Kind == Glob {
			return "(" + head + ci(x.CI) + " " + DumpExpr(x.X) + " " + dumpGlob(x.Glob) + ")"
		}
		return "(" + head + ci(x.CI) + " " + DumpExpr(x.X) + " " + DumpExpr(x.Pattern) + ")"
	case *In:
		return "(in" + ci(x.CI) + " " + DumpExpr(x.X) + " " + dumpList(x.Items) + ")"
	case *InQuery:
		head := "(inquery"
		if x.Kind != "" {
			head += "-" + string(x.Kind)
		}
		return head + ci(x.CI) + " " + DumpExpr(x.X) + " " + DumpPipeline(x.Sub) + ")"
	case *IsNull:
		return "(isnull " + DumpExpr(x.X) + ")"
	case *IsEmpty:
		return "(isempty " + DumpExpr(x.X) + ")"
	case *Arith:
		return "(" + x.Op + " " + DumpExpr(x.L) + " " + DumpExpr(x.R) + ")"
	case *Neg:
		return "(neg " + DumpExpr(x.X) + ")"
	case *Call:
		name := x.Fn
		if name == "" {
			name = "?" + x.Lang + ":" + x.Native
		}
		args := make([]string, len(x.Args))
		for i, arg := range x.Args {
			args[i] = DumpExpr(arg)
		}
		return name + "(" + strings.Join(args, " ") + ")"
	case *Index:
		return "(index " + DumpExpr(x.X) + " " + DumpExpr(x.Key) + ")"
	case *Star:
		return "*"
	case *Scalar:
		return "(scalar " + DumpPipeline(x.Sub) + ")"
	case *OpaqueExpr:
		out := "(opaque " + string(x.Reason) + " " + x.Lang
		if x.What != "" {
			out += " " + x.What
		}
		return out + " " + strconv.Quote(x.Text) + ")"
	}
	return "unknown-expr"
}
