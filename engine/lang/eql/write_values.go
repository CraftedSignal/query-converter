package eql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Binding strength of arithmetic.
const (
	levelSum = iota + 1
	levelProduct
	levelValue
)

var arithmeticLevels = map[string]int{"+": levelSum, "-": levelSum, "*": levelProduct, "/": levelProduct, "%": levelProduct}

// keywords are the words that cannot stand as a bare field or category name.
var keywords = set("and", "or", "not", "in", "like", "regex", "where", "sequence", "join", "sample", "until",
	"by", "with", "maxspan", "of", "any", "true", "false", "null")

func isIdentifier(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case c == '@' && i == 0 && len(s) > 1:
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return s != ""
}

// fieldName spells a field: each part of the dotted path bare or in
// backticks, with its array indexes. It spells every name of a plan, also the
// name of the event time.
func fieldName(name string) string {
	if name == plan.TimeName {
		return eventTimeField
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		base, index := part, ""
		for strings.HasSuffix(base, "]") {
			open := strings.LastIndexByte(base, '[')
			if open <= 0 {
				break
			}
			if _, err := strconv.ParseUint(base[open+1:len(base)-1], 10, 31); err != nil {
				break
			}
			base, index = base[:open], base[open:]+index
		}
		if base == "" {
			return backticks(name)
		}
		if !isIdentifier(base) || keywords[strings.ToLower(base)] {
			base = backticks(base)
		}
		parts[i] = base + index
	}
	return strings.Join(parts, ".")
}

func backticks(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func names(list []string) string {
	out := make([]string, len(list))
	for i, name := range list {
		out[i] = fieldName(name)
	}
	return strings.Join(out, ", ")
}

// quote writes a string literal.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u{%02x}`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func hasWildcard(s string) bool { return strings.ContainsAny(s, "*?") }

func literalText(l *plan.Lit) (string, bool) {
	switch l.Kind {
	case plan.String:
		return quote(l.Text), utf8.ValidString(l.Text)
	case plan.Int, plan.Float, plan.Bool:
		return l.Text, l.Text != ""
	case plan.Null:
		return "null", true
	}
	return "", false
}

// subject writes the value before ":", like, regex or in, which bind more
// tightly than arithmetic.
func (w *writer) subject(e plan.Expr) (string, *emit.Cannot) {
	text, level, no := w.value(e)
	if _, negative := e.(*plan.Neg); negative {
		level = levelSum
	}
	return wrap(text, level, levelValue), no
}

func (w *writer) values(items []plan.Expr) (string, *emit.Cannot) {
	out := make([]string, len(items))
	for i, item := range items {
		text, _, no := w.value(item)
		if no != nil {
			return "", no
		}
		out[i] = text
	}
	return strings.Join(out, ", "), nil
}

// value writes a value and returns its binding strength.
func (w *writer) value(e plan.Expr) (string, int, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.Field:
		if x.Optional {
			return "?" + fieldName(x.Name), levelValue, nil
		}
		return fieldName(x.Name), levelValue, nil
	case *plan.EventTime:
		return eventTimeField, levelValue, nil
	case *plan.Lit:
		text, ok := literalText(x)
		if !ok {
			return "", 0, emit.No(plan.NotMapped, "time-literal")
		}
		return text, levelValue, nil
	case *plan.Arith:
		return w.arithmetic(x)
	case *plan.Neg:
		text, level, no := w.value(x.X)
		return "-" + wrap(text, level, levelValue), levelValue, no
	case *plan.Index:
		if name, ok := indexName(x); ok {
			if x.X.(*plan.Field).Optional {
				return "?" + fieldName(name), levelValue, nil
			}
			return fieldName(name), levelValue, nil
		}
		return "", 0, emit.No(plan.NoEquivalent, "index")
	case *plan.Call:
		text, no := w.call(x)
		return text, levelValue, no
	case *plan.OpaqueExpr:
		if x.Lang == plan.EQL {
			return x.Text, levelValue, nil
		}
		return "", 0, emit.No(x.Reason, x.What)
	case *plan.AnyField:
		return "", 0, emit.No(plan.NoEquivalent, whatFreeText)
	case *plan.Scalar:
		return "", 0, emit.No(plan.NoEquivalent, whatSubquery)
	}
	return "", 0, emit.No(plan.NotMapped, "test-as-value")
}

func (w *writer) arithmetic(a *plan.Arith) (string, int, *emit.Cannot) {
	level, ok := arithmeticLevels[a.Op]
	if !ok {
		return "", 0, emit.No(plan.NotMapped, "arithmetic")
	}
	left, l, no := w.value(a.L)
	if no != nil {
		return "", 0, no
	}
	right, r, no := w.value(a.R)
	if no != nil {
		return "", 0, no
	}
	if a.Op == "/" && w.lang != plan.EQL && w.lang != plan.KQL {
		w.note(a.Span, "function-nuance", "EQL drops the fraction when it divides two whole numbers.")
	}
	// The operators group from the left.
	return wrap(left, l, level) + " " + a.Op + " " + wrap(right, r, level+1), level, nil
}

// functions are the canonical functions EQL has, under its own names.
var functions = map[string]string{plan.FnLen: "length", plan.FnConcat: "concat", plan.FnToString: "string", plan.FnToNumber: "number"}

func (w *writer) call(c *plan.Call) (string, *emit.Cannot) {
	name, args := functions[c.Fn], c.Args
	switch {
	case name != "":
	case c.Fn == plan.FnSubstr:
		ok := len(c.Args) > 0
		if ok {
			name = "substring"
			args, ok = substringArgs(c.Args)
		}
		if !ok {
			return "", emit.No(plan.NotMapped, "fn:"+c.Native)
		}
	case c.Fn != "":
		// EQL's function list has no other of the canonical functions.
		return "", emit.No(plan.NoEquivalent, "fn:"+c.Native)
	case c.Lang == plan.EQL:
		name = c.Native
	case noFunction[c.Lang][c.Native]:
		return "", emit.No(plan.NoEquivalent, "fn:"+c.Native)
	default:
		return "", emit.No(plan.NotMapped, "fn:"+c.Native)
	}
	list, no := w.values(args)
	return name + "(" + list + ")", no
}

// substringArgs turns (source, start, [length]) into EQL's (source, start,
// [end]).
func substringArgs(args []plan.Expr) ([]plan.Expr, bool) {
	var at []int
	for _, a := range args[1:] {
		lit, ok := a.(*plan.Lit)
		if !ok || lit.Kind != plan.Int {
			return nil, false
		}
		v, err := strconv.Atoi(lit.Text)
		if err != nil || v < 0 || v > maxRows {
			return nil, false
		}
		at = append(at, v)
	}
	switch len(at) {
	case 1:
		return args, true
	case 2:
		return []plan.Expr{args[0], args[1], &plan.Lit{Kind: plan.Int, Text: strconv.Itoa(at[0] + at[1])}}, true
	}
	return nil, false
}

// noFunction are functions of other languages that none of EQL's functions
// can say: it has no version type, no multivalue fields and no test for a
// field in the schema.
var noFunction = map[string]map[string]bool{
	plan.KQL: set("parse_version", "version_less_than", "column_ifexists"),
	plan.SPL: set("mvfind"),
}

// noForm are the commands of other languages that EQL has no step for: they
// aggregate, compute, reshape, order or combine result rows.
var noForm = map[string]map[string]bool{
	plan.KQL: set("summarize", "extend", "project", "project-away", "project-rename", "project-reorder", "project-keep",
		"join", "lookup", "union", "sort", "order", "top", "top-nested", "distinct", "count", "mv-expand", "mv-apply",
		"parse", "parse-where", "parse-kv", "make-series", "evaluate", "invoke", "serialize", "partition", "sample",
		"sample-distinct", "getschema", "search", "externaldata", "datatable", "print", "range", "as", "fork", "facet",
		"reduce", "scan", "consume",
		"mvexpand", "rows", "declare", "graph-match", "make-graph"),
	plan.SPL: set("stats", "eventstats", "streamstats", "tstats", "chart", "timechart", "top", "rare", "eval", "rex",
		"extract", "spath", "xmlkv", "rename", "table", "fields", "sort", "dedup", "join", "lookup", "inputlookup",
		"outputlookup", "append", "appendcols", "appendpipe", "union", "multisearch", "transaction", "bin", "bucket",
		"fillnull", "filldown", "mvexpand", "mvcombine", "makemv", "nomv", "foreach", "map", "rest", "makeresults",
		"addtotals", "addcoltotals", "xyseries", "untable", "convert", "fieldformat", "replace", "accum", "delta",
		"autoregress", "trendline", "predict", "anomalydetection", "cluster", "iplocation", "collect", "sendalert",
		"outlier", "reverse", "regex", "return", "format", "strcat", "rangemap", "tags", "from", "datamodel", "pivot",
		"inputcsv", "outputcsv", "mstats", "transpose", "gentimes", "kmeans", "subsearch", "term-wildcard"),
	plan.LEQL: set("sort", "groupby", "calculate", "timeslice"),
}

// declare says which carried steps of another language EQL cannot express.
// "where" and "search" of SPL are filters and stay unmapped.
func declare(lang, what string) plan.Reason {
	if noForm[lang][what] {
		return plan.NoEquivalent
	}
	return plan.NotMapped
}
