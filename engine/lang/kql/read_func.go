package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type function struct {
	fn       string
	min, max int // accepted argument counts; max < 0 means any
}

// functions are the KQL functions whose meaning and argument order are those of
// a canonical function. Every other call stays native.
var functions = map[string]function{
	"tolower": {plan.FnLower, 1, 1}, "toLower": {plan.FnLower, 1, 1},
	"toupper": {plan.FnUpper, 1, 1}, "toUpper": {plan.FnUpper, 1, 1},
	"strlen": {plan.FnLen, 1, 1}, "substring": {plan.FnSubstr, 2, 3},
	"strcat": {plan.FnConcat, 1, -1}, "replace_string": {plan.FnReplace, 3, 3},
	"replace_regex": {plan.FnReplaceRe, 3, 3}, "split": {plan.FnSplit, 2, 2},
	"indexof": {plan.FnIndexOf, 2, 2}, "countof": {plan.FnCountOf, 2, 2},
	"reverse": {plan.FnReverse, 1, 1}, "strrep": {plan.FnRepeat, 2, 2},

	"tostring": {plan.FnToString, 1, 1}, "todouble": {plan.FnToNumber, 1, 1},
	"toreal": {plan.FnToNumber, 1, 1}, "toint": {plan.FnToInt, 1, 1},
	"tolong": {plan.FnToInt, 1, 1}, "tobool": {plan.FnToBool, 1, 1},
	"toboolean": {plan.FnToBool, 1, 1}, "todatetime": {plan.FnToTime, 1, 1},
	// totime is the deprecated alias of totimespan, not of todatetime.
	"totimespan": {plan.FnToSpan, 1, 1}, "totime": {plan.FnToSpan, 1, 1},

	"iff": {plan.FnIf, 3, 3}, "iif": {plan.FnIf, 3, 3}, "case": {plan.FnCase, 3, -1},
	"coalesce": {plan.FnCoalesce, 1, -1},

	"abs": {plan.FnAbs, 1, 1}, "round": {plan.FnRound, 1, 2}, "ceiling": {plan.FnCeil, 1, 1},
	"sqrt": {plan.FnSqrt, 1, 1}, "pow": {plan.FnPow, 2, 2}, "exp": {plan.FnExp, 1, 1},
	"log": {plan.FnLn, 1, 1}, "log10": {plan.FnLog10, 1, 1}, "log2": {plan.FnLog2, 1, 1},
	"min_of": {plan.FnMinOf, 2, -1}, "max_of": {plan.FnMaxOf, 2, -1}, "rand": {plan.FnRand, 0, 0},
	// KQL floor(x, size) is bin(x, size).
	"bin": {plan.FnBin, 2, 2}, "floor": {plan.FnBin, 2, 2},

	"sin": {plan.FnSin, 1, 1}, "cos": {plan.FnCos, 1, 1}, "tan": {plan.FnTan, 1, 1},
	"asin": {plan.FnAsin, 1, 1}, "acos": {plan.FnAcos, 1, 1}, "atan": {plan.FnAtan, 1, 1},
	"atan2": {plan.FnAtan2, 2, 2}, "pi": {plan.FnPi, 0, 0},

	"binary_and": {plan.FnBitAnd, 2, 2}, "binary_or": {plan.FnBitOr, 2, 2},
	"binary_xor": {plan.FnBitXor, 2, 2}, "binary_not": {plan.FnBitNot, 1, 1},
	"binary_shift_left": {plan.FnShiftLeft, 2, 2}, "binary_shift_right": {plan.FnShiftRight, 2, 2},

	"now": {plan.FnNow, 0, 0}, "ago": {plan.FnAgo, 1, 1},
	"unixtime_seconds_todatetime": {plan.FnFromUnix, 1, 1},
	"startofday":                  {plan.FnStartOfDay, 1, 1}, "startofweek": {plan.FnStartOfWeek, 1, 1},
	"startofmonth": {plan.FnStartOfMon, 1, 1}, "startofyear": {plan.FnStartOfYear, 1, 1},
	"hourofday": {plan.FnHourOfDay, 1, 1}, "dayofmonth": {plan.FnDayOfMonth, 1, 1},
	"monthofyear": {plan.FnMonthOfYear, 1, 1}, "getmonth": {plan.FnMonthOfYear, 1, 1},
	"getyear": {plan.FnYearOf, 1, 1},

	"array": {plan.FnArray, 0, -1}, "pack_array": {plan.FnArray, 0, -1},
	"array_length": {plan.FnArrayLen, 1, 1}, "arraylength": {plan.FnArrayLen, 1, 1},
	"strcat_array":   {plan.FnArrayJoin, 2, 2},
	"array_sort_asc": {plan.FnArraySort, 1, 1}, "array_concat": {plan.FnArrayConcat, 1, -1},
	"array_slice": {plan.FnArraySlice, 3, 3}, "set_has_element": {plan.FnArrayHas, 2, 2},
	"array_index_of": {plan.FnArrayIndexOf, 2, 2},

	"parse_json": {plan.FnParseJSON, 1, 1}, "todynamic": {plan.FnParseJSON, 1, 1},
	"toobject": {plan.FnParseJSON, 1, 1}, "bag_pack": {plan.FnBag, 2, -1}, "pack": {plan.FnBag, 2, -1},
	"bag_keys": {plan.FnBagKeys, 1, 1},

	"base64_decode_tostring": {plan.FnBase64Decode, 1, 1}, "base64_decodestring": {plan.FnBase64Decode, 1, 1},
	"base64_encode_tostring": {plan.FnBase64Encode, 1, 1}, "url_decode": {plan.FnURLDecode, 1, 1},
	"url_encode": {plan.FnURLEncode, 1, 1}, "hash_md5": {plan.FnMD5, 1, 1}, "hash_sha1": {plan.FnSHA1, 1, 1},
	"hash_sha256": {plan.FnSHA256, 1, 1},
}

// otherScalars are built-in scalar functions without a canonical name. They
// tell a scalar let from a tabular one.
var otherScalars = words(`not isnull isnotnull isempty isnotempty notempty notnull toscalar trim trim_start
	trim_end extract extract_all extractjson extract_json format_datetime format_timespan datetime_diff
	datetime_add datetime_part dayofweek dayofyear weekofyear endofday endofweek endofmonth endofyear
	make_datetime make_timespan bin_at replace parse_url parse_path parse_version parse_xml parse_ipv4
	parse_command_line ipv4_is_private ipv4_is_in_range ipv6_is_in_range ipv4_is_match hash hash_sha512
	strcat_delim todecimal toguid row_number prev next ingestion_time column_ifexists format_ipv4
	new_guid guid translate dynamic typeof int long real double decimal bool
	datetime_local_to_utc datetime_utc_to_local row_window_session make_bag
	series_fit_2lines series_fit_line series_fit_line_dynamic series_fit_2lines_dynamic series_fit_auto
	series_fit_auto_dynamic series_decompose_anomalies series_decompose series_decompose_forecast
	series_stats series_stats_dynamic series_outliers series_periods_detect series_periods_validate
	series_fill_forward series_fill_backward series_fill_const series_abs series_min series_max series_sum
	series_avg series_median series_stddev series_var series_iir series_fir series_seasonal series_add
	series_subtract series_multiply series_divide series_equal series_greater series_less
	series_greater_equals series_less_equals series_not_equals series_negate series_magnitude series_rate
	series_pearson_correlation series_cosine_similarity series_dot_product series_arima series_autocorrelation
	series_cross_correlation series_fft series_ifft series_quantiles series_quantiles_outliers
	series_quantiles_outliers_flags series_quantiles_outliers_scores series_quantiles_outliers_baseline
	series_quantiles_outliers_anomalies`)

func isScalarFunction(name string) bool {
	_, ok := functions[name]
	return ok || otherScalars[name]
}

func absBuiltinArityMismatch(name string, count int) bool {
	// Official Kusto binding evidence establishes exactly one argument for
	// abs. The canonical mapping table has different purposes and does not
	// describe vendor arity for the full built-in inventory.
	return name == "abs" && count != 1
}

// typedLiterals are the functions that write a literal of their type.
var typedLiterals = map[string]plan.LitKind{
	"int": plan.Int, "long": plan.Int, "real": plan.Float, "double": plan.Float,
	"decimal": plan.Float, "bool": plan.Bool,
}

// saved reports whether a name can only be that of a function saved in the
// workspace: built-in functions are written in lower case and none starts
// with "_".
func saved(name string) bool {
	return strings.HasPrefix(name, "_") || name != strings.ToLower(name)
}

func (p *parser) call() node {
	start := p.pos
	name := p.next().text
	return p.callNamed(start, name)
}

// callNamed parses a call after its name has already been decoded, including
// bracket-quoted KQL identifiers.
func (p *parser) callNamed(start int, name string) node {
	builtin := isDefaultKustoFunction(name)
	inner := p.group()
	switch name {
	case "dynamic":
		e := inner.dynamic()
		if !inner.done() {
			inner.fail()
		}
		return value(e)
	case "toscalar":
		inner.aggregateExpression = false
		sub := inner.nested()
		return value(&plan.Scalar{Span: p.since(start), Sub: sub})
	case wordMaterial:
		if inner.subquery() {
			p.notMapped()
		}
	}
	// Inside a call of a search predicate the values are values again.
	inner.search = inner.search && name == "not"
	var args []node
	if _, aggregate := aggregateNames[name]; p.aggregateExpression && aggregate && p.r.lets[name] == nil {
		args, _ = inner.aggregateArguments(name)
	} else {
		args = inner.list()
	}
	span := p.since(start)
	if fn := p.r.nativeArities[name]; fn != nil && !builtin {
		if nativeLocalArityMismatch(fn, len(args)) {
			p.r.nativeFault, p.r.nativeFaultSpan = errNativeLocalArity, span
			return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: p.r.q.Text[span.Start:span.End], Reason: plan.Unreadable, What: "native-function"})
		}
	}
	if fn := p.r.nativeFuncs[name]; fn != nil && !builtin {
		return p.r.expandNativeFunction(span, fn, args)
	}
	return p.callNodes(span, name, args)
}

func nativeExpansionFailed(n node) bool {
	failed := false
	check := func(e plan.Expr) {
		plan.Walk(e, func(x plan.Expr) {
			if _, ok := x.(*plan.OpaqueExpr); ok {
				failed = true
			}
		})
	}
	if n.v != nil {
		check(n.v)
	}
	if n.t != nil {
		check(n.t.T)
		check(n.t.F)
	}
	return failed
}

// callNodes lowers already-parsed arguments through the canonical KQL call
// rules. Both the token reader and the native syntax reader use this owner so
// call mappings and argument semantics stay shared.
func (p *parser) callNodes(span plan.Span, name string, args []node) node {
	builtin := isDefaultKustoFunction(name)
	if absBuiltinArityMismatch(name, len(args)) {
		p.r.nativeFault, p.r.nativeFaultSpan = errNativeInvalidSource, span
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: p.r.q.Text[span.Start:span.End], Reason: plan.Unreadable, What: "native-function"})
	}
	vals := make([]plan.Expr, len(args))
	for i, a := range args {
		vals[i] = a.value()
	}
	if n, ok := p.testCall(span, name, args, vals); ok {
		return n
	}
	if !builtin && p.r.lets[name] == nil && saved(name) {
		return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: p.r.q.Text[span.Start:span.End], Reason: plan.External, What: fnPrefix + strings.ToLower(name)})
	}
	if kind, ok := typedLiterals[name]; ok && len(vals) == 1 {
		if lit, ok := vals[0].(*plan.Lit); ok {
			switch {
			case lit.Kind == plan.Null:
				return value(&plan.Lit{Span: span, Kind: plan.Null})
			case lit.Kind == plan.Int || lit.Kind == plan.Float || lit.Kind == plan.Bool && kind == plan.Bool:
				return value(&plan.Lit{Span: span, Kind: lit.Kind, Text: lit.Text})
			}
		}
		if f, ok := vals[0].(*plan.Field); ok && f.Name == "null" {
			return value(&plan.Lit{Span: span, Kind: plan.Null})
		}
	}
	out := &plan.Call{Span: span, Native: name, Lang: plan.KQL, Args: vals}
	if p.r.lets[name] != nil && !builtin {
		return value(out)
	}
	p.canonical(out, args)
	if out.Fn != "" {
		return value(plan.LiteralArrayLength(dayNumber(out)))
	}
	return value(p.lower(out))
}

// canonical gives the call its canonical name when the meanings agree.
// joinedTime reads pieces of text and formats of one time,
// strcat(format_datetime(t, a), " UTC"), as the arguments of one format.
func joinedTime(pieces []plan.Expr) ([]plan.Expr, bool) {
	var of plan.Expr
	var format strings.Builder
	for _, piece := range pieces {
		switch x := piece.(type) {
		case *plan.Lit:
			if x.Kind != plan.String || strings.Contains(x.Text, "%") {
				return nil, false
			}
			format.WriteString(x.Text)
		case *plan.Call:
			if x.Fn != plan.FnFormatTime || len(x.Args) != 2 {
				return nil, false
			}
			lit, ok := x.Args[1].(*plan.Lit)
			if !ok || of != nil && plan.DumpExpr(of) != plan.DumpExpr(x.Args[0]) {
				return nil, false
			}
			of = x.Args[0]
			format.WriteString(lit.Text)
		default:
			return nil, false
		}
	}
	if of == nil {
		return nil, false
	}
	return []plan.Expr{of, plan.Str(format.String())}, true
}

func (p *parser) canonical(out *plan.Call, args []node) {
	n := len(out.Args)
	switch out.Native {
	case "replace":
		// The old form is replace(regex, rewrite, text).
		if n == 3 {
			out.Fn, out.Args = plan.FnReplaceRe, []plan.Expr{out.Args[2], out.Args[0], out.Args[1]}
		}
		return
	case "extract":
		// extract(regex, group, text) is extract(text, regex, group).
		if n == 3 {
			out.Fn, out.Args = plan.FnExtract, []plan.Expr{out.Args[2], out.Args[0], out.Args[1]}
		}
		return
	case "trim", "trim_start", "trim_end":
		// KQL trims what a regular expression matches.
		if n == 2 {
			if lit, ok := out.Args[0].(*plan.Lit); ok && (lit.Text == `\s+` || lit.Text == `\s*`) {
				out.Fn = map[string]string{"trim": plan.FnTrim, "trim_start": plan.FnLTrim, "trim_end": plan.FnRTrim}[out.Native]
				out.Args = out.Args[1:]
			}
		}
		return
	case "datetime_diff":
		if n == 3 {
			if unit, ok := out.Args[0].(*plan.Lit); ok && unit.Kind == plan.String && timeUnits[unit.Text] != "" {
				out.Fn = plan.FnTimeDiff
				p.r.appendNativeAwareNote(plan.Notef(out.Span, "assumed-definition", "datetime_diff counts the boundaries crossed between two times; the translation counts whole units elapsed."))
			}
		}
		return
	case "format_datetime":
		if n == 2 {
			if lit, ok := out.Args[1].(*plan.Lit); ok && lit.Kind == plan.String {
				if format, ok := strftime(lit.Text); ok {
					out.Fn = plan.FnFormatTime
					out.Args[1] = &plan.Lit{Span: lit.Span, Kind: plan.String, Text: format}
				}
			}
		}
		return
	}
	if out.Native == "strcat" && n > 0 {
		if joined, ok := joinedTime(out.Args); ok {
			out.Fn, out.Args = plan.FnFormatTime, joined
			return
		}
	}
	// "tt" in lower case is the am/pm of %P.
	if out.Native == "tolower" && n == 1 {
		if t, ok := out.Args[0].(*plan.Call); ok && t.Fn == plan.FnFormatTime {
			if format, ok := t.Args[1].(*plan.Lit); ok && format.Text == "%p" {
				out.Fn, out.Args = plan.FnFormatTime, []plan.Expr{t.Args[0], plan.Str("%P")}
				return
			}
		}
	}
	f, ok := functions[out.Native]
	if !ok || n < f.min || f.max >= 0 && n > f.max {
		return
	}
	switch f.fn {
	case plan.FnSubstr:
		// A negative start is read differently by different languages.
		if lit, ok := out.Args[1].(*plan.Lit); ok && strings.HasPrefix(lit.Text, "-") {
			return
		}
	case plan.FnIf:
		out.Args[0] = plan.Simplify(args[0].truth().T)
	case plan.FnCase:
		if n%2 == 0 {
			return
		}
		for i := 0; i+1 < n; i += 2 {
			out.Args[i] = plan.Simplify(args[i].truth().T)
		}
	}
	out.Fn = f.fn
}

// strftime converts a .NET style time format of format_datetime.
func strftime(format string) (string, bool) {
	specs := []struct{ from, to string }{
		{"yyyy", "%Y"}, {"yy", "%y"}, {"MM", "%m"}, {"dd", "%d"}, {"HH", "%H"}, {"hh", "%I"}, {"tt", "%p"}, {"mm", "%M"}, {"ss", "%S"}, {"fff", "%3Q"},
	}
	var b strings.Builder
next:
	for i := 0; i < len(format); {
		for _, s := range specs {
			if strings.HasPrefix(format[i:], s.from) && !strings.HasPrefix(format[i+len(s.from):], s.from[:1]) {
				b.WriteString(s.to)
				i += len(s.from)
				continue next
			}
		}
		if !strings.ContainsRune("-/: ._,T[]", rune(format[i])) {
			return "", false
		}
		b.WriteByte(format[i])
		i++
	}
	return b.String(), true
}

// privateNetworks are what ipv4_is_private takes as private.
var privateNetworks = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

// testCall reads the functions that are tests in the plan.
// bound is what a let gives the name e, or e.
func (p *parser) bound(e plan.Expr) plan.Expr {
	if x, ok := e.(*plan.Field); ok {
		if let := p.r.lets[x.Name]; let != nil && let.Value != nil && let.Params == nil {
			return let.Value
		}
	}
	return e
}

func literalNodes(exprs []plan.Expr) []node {
	out := make([]node, len(exprs))
	for i, e := range exprs {
		out[i] = value(e)
	}
	return out
}

// collection reports whether e is a list or a bag written in the query.
func (p *parser) collection(e plan.Expr, depth int) bool {
	switch x := e.(type) {
	case *plan.Call:
		return x.Fn == plan.FnArray || x.Fn == plan.FnBag && x.Native == "dynamic"
	case *plan.Field:
		if let := p.r.lets[x.Name]; let != nil && let.Value != nil && let.Params == nil && depth < maxTableDepth {
			return p.collection(let.Value, depth+1)
		}
	}
	return false
}

func (p *parser) testCall(span plan.Span, name string, args []node, vals []plan.Expr) (node, bool) {
	n := len(vals)
	cidr := func(x, network plan.Expr) plan.Truth {
		return plan.Strict(&plan.Match{Span: span, Kind: plan.CIDR, X: x, Pattern: network})
	}
	if (name == "isempty" || name == "isnotempty" || name == "notempty") && n == 1 && p.collection(vals[0], 0) {
		// A list or a bag is never empty to isempty, also one without items.
		if name == "isempty" {
			return test(nothing(span)), true
		}
		return test(plan.TNot(nothing(span))), true
	}
	switch {
	case name == "ipv4_is_private" && n == 1:
		var truths []plan.Truth
		for _, network := range privateNetworks {
			truths = append(truths, cidr(vals[0], &plan.Lit{Span: span, Kind: plan.String, Text: network}))
		}
		return test(plan.TOr(truths...)), true
	case name == "not" && n == 1:
		return test(plan.TNot(args[0].truth())), true
	case name == "isnull" && n == 1:
		return test(plan.Known(&plan.IsNull{Span: span, X: vals[0]})), true
	case (name == "isnotnull" || name == "notnull") && n == 1:
		return test(plan.TNot(plan.Known(&plan.IsNull{Span: span, X: vals[0]}))), true
	case name == "isempty" && n == 1:
		return test(plan.Known(&plan.IsEmpty{Span: span, X: vals[0]})), true
	case (name == "isnotempty" || name == "notempty") && n == 1:
		return test(plan.TNot(plan.Known(&plan.IsEmpty{Span: span, X: vals[0]}))), true
	case (name == "ipv4_is_in_range" || name == "ipv6_is_in_range") && n == 2:
		return test(cidr(vals[0], vals[1])), true
	case name == "ipv4_is_match" && n == 2:
		// Without a prefix length the function compares two addresses.
		if lit, ok := p.bound(vals[1]).(*plan.Lit); ok && lit.Kind == plan.String && strings.Contains(lit.Text, "/") {
			return test(cidr(vals[0], lit)), true
		}
	case (name == "ipv4_is_in_any_range" || name == "ipv6_is_in_any_range") && n >= 2:
		var truths []plan.Truth
		networks := values(args[1:], nil)
		for i := range networks {
			networks[i] = p.bound(networks[i])
		}
		for _, network := range values(literalNodes(networks), nil) {
			// A list that is not literal has no plan form.
			if lit, ok := network.(*plan.Lit); !ok || lit.Kind != plan.String {
				return node{}, false
			}
			truths = append(truths, cidr(vals[0], network))
		}
		if len(truths) == 0 {
			return node{}, false
		}
		return test(plan.TOr(truths...)), true
	}
	return node{}, false
}

// dynamic reads the literal inside dynamic(...).
func (p *parser) dynamic() plan.Expr {
	p.enter()
	defer p.leave()
	start := p.pos
	switch t := p.peek(); {
	case t.text == "[" && t.kind == tOp:
		inner := p.group()
		out := &plan.Call{Fn: plan.FnArray, Native: "dynamic", Lang: plan.KQL, Args: []plan.Expr{}}
		for _, part := range inner.split(inner.pos, inner.end, ",") {
			if part[0] == part[1] {
				if part[1] == inner.end {
					break // a trailing comma
				}
				inner.fail()
			}
			item := inner.sub(part[0], part[1])
			out.Args = append(out.Args, item.dynamic())
			if !item.done() {
				item.fail()
			}
		}
		out.Span = p.since(start)
		return out
	case t.text == "{" && t.kind == tOp:
		inner := p.group()
		out := &plan.Call{Fn: plan.FnBag, Native: "dynamic", Lang: plan.KQL, Args: []plan.Expr{}}
		for _, part := range inner.split(inner.pos, inner.end, ",") {
			if part[0] == part[1] {
				if part[1] == inner.end {
					break
				}
				inner.fail()
			}
			item := inner.sub(part[0], part[1])
			key := item.next()
			if key.kind != tString && key.kind != tIdent {
				item.fail()
			}
			item.expect(":")
			out.Args = append(out.Args, &plan.Lit{Kind: plan.String, Text: key.text}, item.dynamic())
			if !item.done() {
				item.fail()
			}
		}
		out.Span = p.since(start)
		return out
	case t.kind == tIdent && t.text == "null":
		p.pos++
		return &plan.Lit{Span: p.since(start), Kind: plan.Null}
	}
	return p.unary().value()
}

// aggregateNames are the columns KQL gives aggregates without a name: the
// prefix before the column, "" when the column keeps its own name.
var aggregateNames = map[string]string{
	"count": "count", "countif": "countif", "dcount": "dcount", "dcountif": "dcountif",
	"count_distinct": "count_distinct", "count_distinctif": "count_distinctif",
	"sum": "sum", "sumif": "sumif", "avg": "avg", "avgif": "avgif", "min": "min", "minif": "minif",
	"max": "max", "maxif": "maxif", "stdev": "stdev", "stdevif": "stdevif", "stdevp": "stdevp",
	"variance": "variance", "varianceif": "varianceif", "variancep": "variancep",
	"percentile": "percentile", "percentiles": "percentile", "percentilew": "percentile",
	"percentilesw": "percentile", "percentiles_array": "percentiles",
	"make_set": "set", "make_set_if": "set", "makeset": "set", "make_list": "list", "make_list_if": "list",
	"makelist": "list", "make_bag": "bag", "make_bag_if": "bag", "any": "any", "anyif": "",
	"take_any": "", "take_anyif": "", "arg_max": "", "arg_min": "", "argmax": "", "argmin": "",
	"hll": "hll", "hll_merge": "hll_merge", "tdigest": "tdigest", "tdigest_merge": "merge_tdigest",
	"binary_all_and": "binary_all_and", "binary_all_or": "binary_all_or", "binary_all_xor": "binary_all_xor",
	"buildschema": "schema",
}

type aggregateRule struct {
	fn    string
	args  int // arguments before the condition
	where bool
}

var aggregates = map[string]aggregateRule{
	"dcount": {plan.AggDCount, 1, false}, "dcountif": {plan.AggDCount, 1, true},
	"count_distinct": {plan.AggDCount, 1, false}, "count_distinctif": {plan.AggDCount, 1, true},
	"sum": {plan.AggSum, 1, false}, "sumif": {plan.AggSum, 1, true},
	"avg": {plan.AggAvg, 1, false}, "avgif": {plan.AggAvg, 1, true},
	"min": {plan.AggMin, 1, false}, "minif": {plan.AggMin, 1, true},
	"max": {plan.AggMax, 1, false}, "maxif": {plan.AggMax, 1, true},
	"make_set": {plan.AggValues, 1, false}, "makeset": {plan.AggValues, 1, false}, "make_set_if": {plan.AggValues, 1, true},
	"make_list": {plan.AggList, 1, false}, "makelist": {plan.AggList, 1, false}, "make_list_if": {plan.AggList, 1, true},
	"any": {plan.AggAny, 1, false}, "take_any": {plan.AggAny, 1, false},
	"anyif": {plan.AggAny, 1, true}, "take_anyif": {plan.AggAny, 1, true},
	"stdev": {plan.AggStdev, 1, false}, "stdevif": {plan.AggStdev, 1, true},
	"variance": {plan.AggVariance, 1, false}, "varianceif": {plan.AggVariance, 1, true},
	"percentile": {plan.AggPercentile, 2, false},
}

// aggregatePredicateArgument identifies the predicate's positional role. Other
// arguments can affect returned columns, generated names or size, so their
// expression labels are not interchangeable with predicate labels. Invalid
// arities retain the ordinary expression reader and its original refusal.
func aggregatePredicateArgument(name string, count int) int {
	if name == "countif" && count == 1 {
		return 0
	}
	rule, ok := aggregates[name]
	if ok && rule.where {
		want := rule.args + 1
		if count == want || count == want+1 && (rule.fn == plan.AggList || rule.fn == plan.AggValues) {
			return rule.args
		}
	}
	return -1
}

// aggregateArguments is shared by aggregateCall and wrapped-call discovery.
// A predicate label is neither a row assignment nor a named UDF parameter. Its
// RHS keeps the existing value/truth path, including symbolic Boolean columns,
// scalar bindings and calls. Only a proved non-Boolean literal is refused here;
// open input types remain the caller's precondition as for unlabelled predicates.
func (p *parser) aggregateArguments(name string) ([]node, []int) {
	if p.done() {
		return nil, nil
	}
	parts := p.split(p.pos, p.end, ",")
	predicate := -1
	if p.r.lets[name] == nil {
		predicate = aggregatePredicateArgument(name, len(parts))
	}
	var args []node
	var at []int
	for i, part := range parts {
		item := p.sub(part[0], part[1])
		if item.done() {
			item.fail()
		}
		named := false
		if i == predicate {
			_, named = item.alias()
		}
		n := item.expr()
		if !item.done() {
			item.fail()
		}
		if lit, ok := n.v.(*plan.Lit); named && ok && lit.Kind != plan.Bool && lit.Kind != plan.Null {
			item.fail()
		}
		args, at = append(args, n), append(at, part[0])
	}
	p.pos = p.end
	return args, at
}

// aggregate reads one item of summarize: "name = agg(args)" or "agg(args)".
// percentileTuple reads "(a, b) = percentiles(x, 50, 95)", one name for each
// rank; nil, with nothing consumed, for anything else.
func (p *parser) percentileTuple() []plan.Agg {
	if !p.is("(") {
		return nil
	}
	close := p.match[p.pos]
	if close+2 >= p.end || p.toks[close+1].text != "=" || p.toks[close+2].text != "percentiles" {
		return nil
	}
	var names []string
	list := p.group()
	for _, part := range list.split(list.pos, list.end, ",") {
		one := list.sub(part[0], part[1])
		names = append(names, one.name())
		if !one.done() {
			one.fail()
		}
	}
	p.expect("=")
	aggs := p.aggregateCall(p.pos, "", false)
	if len(aggs) != len(names) || aggs[0].Fn != plan.AggPercentile {
		p.notMapped()
	}
	for i := range aggs {
		aggs[i].Name = names[i]
	}
	return aggs
}

func (p *parser) aggregate() []plan.Agg {
	start := p.pos
	if aggs := p.percentileTuple(); aggs != nil {
		return aggs
	}
	name, named := p.alias()
	at := p.pos
	head := p.peek()
	if _, known := aggregateNames[head.text]; !known || head.kind != tIdent || p.peekAt(1).text != "(" {
		p.notMapped() // an expression over aggregates, or an unknown one
	}
	if close := p.match[p.pos+1]; close < p.end-1 {
		if p.toks[close+1].kind == tOp {
			p.notMapped() // arithmetic on an aggregate
		}
		p.fail()
	}
	p.pos = at
	return p.aggregateCall(start, name, named)
}

// aggregateCall reads "agg(args)", which fills the rest of the range. start is
// the first token of the item.
func (p *parser) aggregateCall(start int, name string, named bool) []plan.Agg {
	head := p.next()
	inner := p.group()
	if !p.done() {
		p.fail()
	}
	span := p.since(start)
	args, at := inner.aggregateArguments(head.text)
	vals := make([]plan.Expr, len(args))
	for i, a := range args {
		vals[i] = a.value()
	}
	column := ""
	if len(vals) > 0 {
		column = p.resultName(vals[0], at[0])
	}
	prefix := aggregateNames[head.text]
	named1 := func(own, suffix string) string {
		switch {
		case named:
			return own
		case prefix == "":
			return suffix
		}
		return prefix + "_" + suffix
	}
	agg := plan.Agg{Span: span, Native: head.text, Args: vals, Name: named1(name, column)}
	switch head.text {
	case "count":
		switch {
		case len(vals) == 0:
			agg.Fn, agg.Args = plan.AggCount, nil
		case len(vals) == 1 && args[0].t != nil:
			// The old form of countif.
			agg.Fn, agg.Args, agg.Cond = plan.AggCount, nil, plan.Simplify(args[0].truth().T)
			p.r.appendNativeAwareNote(plan.Notef(span, "assumed-definition", "count of a condition is read as countif, its obsolete form."))
		case len(vals) == 1:
			agg.Fn, agg.Args = plan.AggCount, nil
			p.r.appendNativeAwareNote(plan.Notef(span, "assumed-definition", "Kusto documents no argument for count(); it is read as the number of rows."))
		}
		return []plan.Agg{agg}
	case "countif":
		if !named {
			agg.Name = "countif_"
		}
		if len(vals) == 1 {
			agg.Fn, agg.Args, agg.Cond = plan.AggCount, nil, plan.Simplify(args[0].truth().T)
		}
		return []plan.Agg{agg}
	case "arg_max", "arg_min", "argmax", "argmin":
		if len(vals) >= 2 {
			agg.Fn = plan.AggArgMax
			if head.text == "arg_min" || head.text == "argmin" {
				agg.Fn = plan.AggArgMin
			}
		}
		return []plan.Agg{agg}
	case "percentiles":
		if len(vals) >= 2 && !named {
			out := make([]plan.Agg, 0, len(vals)-1)
			for _, rank := range vals[1:] {
				lit, ok := rank.(*plan.Lit)
				if !ok || lit.Kind != plan.Int && lit.Kind != plan.Float {
					p.notMapped()
				}
				out = append(out, plan.Agg{
					Span: span, Native: head.text, Fn: plan.AggPercentile,
					Name: "percentile_" + column + "_" + lit.Text, Args: []plan.Expr{vals[0], rank},
				})
			}
			return out
		}
		return []plan.Agg{agg}
	case "percentile":
		if len(vals) == 2 && !named {
			if lit, ok := vals[1].(*plan.Lit); ok {
				agg.Name += "_" + strings.ReplaceAll(lit.Text, ".", "_")
			}
		}
	}
	rule, ok := aggregates[head.text]
	want := rule.args
	if rule.where {
		want++
	}
	if ok && (rule.fn == plan.AggValues || rule.fn == plan.AggList) && len(vals) == want+1 {
		if lit, isLit := vals[want].(*plan.Lit); isLit && lit.Kind == plan.Int {
			agg.Max, agg.Args, vals = lit.Text, vals[:want], vals[:want]
		}
	}
	if ok && len(vals) == want {
		if _, star := vals[0].(*plan.Star); !star {
			agg.Fn, agg.Args = rule.fn, vals[:rule.args]
			if rule.where {
				agg.Cond = plan.Simplify(args[rule.args].truth().T)
			}
		}
	}
	return []plan.Agg{agg}
}
