package kql

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// sentinelTime is the event-time column of Microsoft Sentinel tables.
const sentinelTime = "TimeGenerated"

// eventTime writes the time of the event: a KQL query keeps its own name.
func (c *speller) eventTime(x *plan.EventTime) string { return c.timeName(x.Span) }

// timeName is the name of the event-time column where the plan reads or names
// it. span is the part of a KQL query that the node comes from.
func (c *speller) timeName(span plan.Span) string {
	if !c.own {
		// A plan that came through another language keeps the KQL name.
		for _, name := range eventTimeNames {
			if c.w.Query().TimeField == name {
				return c.freeTimeName(name)
			}
		}
		name := c.freeTimeName(sentinelTime)
		if name == sentinelTime {
			c.w.Note(span, "assumed-definition", "The event time is written as TimeGenerated (Microsoft Sentinel); Microsoft Defender XDR tables name it Timestamp.")
		} else {
			c.w.Note(span, "assumed-definition", "The event time is written as %s (Microsoft Defender XDR), because the query has another column of the name TimeGenerated.", name)
		}
		return name
	}
	q := c.w.Query()
	bound := map[string]bool{}
	for _, let := range q.Lets {
		bound[let.Name] = true
	}
	// The name the step uses first (an assignment names its target first), else
	// the one the query uses.
	for _, text := range []string{c.w.Text(span), q.Text} {
		found, at := "", len(text)
		for _, name := range eventTimeNames {
			if i := strings.Index(text, name); !bound[name] && i >= 0 && i < at {
				found, at = name, i
			}
		}
		if found != "" {
			return c.freeTimeName(found)
		}
	}
	return c.freeTimeName(sentinelTime)
}

// column writes the name of a column; span is the step that names it.
func (c *speller) column(name string, span plan.Span) string {
	if name == plan.TimeName {
		return c.timeName(span)
	}
	return columnName(name)
}

func (c *speller) lit(x *plan.Lit) frag {
	switch x.Kind {
	case plan.String:
		return atom(quote(x.Text))
	case plan.Int, plan.Float, plan.Bool:
		text := x.Text
		if x.Kind == plan.Int {
			text = plainInteger(text)
		}
		if strings.HasPrefix(text, "-") {
			return leveled(text, lvlUnary)
		}
		return atom(text)
	case plan.Null:
		return atom("dynamic(null)")
	case plan.Time:
		if strings.ContainsAny(x.Text, "()\n\r") {
			return c.cannot(plan.NotMapped, "datetime")
		}
		return atom("datetime(" + x.Text + ")")
	case plan.Duration:
		text := x.Text
		if days, ok := strings.CutSuffix(text, "w"); ok {
			n, err := strconv.Atoi(days)
			if err != nil {
				return c.cannot(plan.NotMapped, "timespan")
			}
			text = strconv.Itoa(7*n) + "d"
		}
		if strings.HasPrefix(text, "-") {
			return leveled(text, lvlUnary)
		}
		return atom(text)
	}
	return c.cannot(plan.NotMapped, "literal")
}

// canonicalNames are the functions whose KQL form takes the canonical
// arguments in the canonical order.
var canonicalNames = map[string]string{
	plan.FnLower: "tolower", plan.FnUpper: "toupper", plan.FnLen: "strlen", plan.FnSubstr: "substring",
	plan.FnConcat: "strcat", plan.FnReplace: "replace_string", plan.FnReplaceRe: "replace_regex",
	plan.FnSplit: "split", plan.FnIndexOf: "indexof", plan.FnCountOf: "countof", plan.FnReverse: "reverse",
	plan.FnRepeat: "strrep", plan.FnToString: "tostring", plan.FnToNumber: "todouble", plan.FnToInt: "tolong",
	plan.FnToBool: "tobool", plan.FnToTime: "todatetime", plan.FnToSpan: "totimespan",
	plan.FnCoalesce: "coalesce", plan.FnAbs: "abs", plan.FnRound: "round", plan.FnCeil: "ceiling",
	plan.FnSqrt: "sqrt", plan.FnPow: "pow", plan.FnExp: "exp", plan.FnLn: "log", plan.FnLog10: "log10",
	plan.FnLog2: "log2", plan.FnMinOf: "min_of", plan.FnMaxOf: "max_of", plan.FnRand: "rand",
	plan.FnBin: "bin", plan.FnNow: "now", plan.FnAgo: "ago", plan.FnFromUnix: "unixtime_seconds_todatetime",
	plan.FnStartOfDay: "startofday", plan.FnStartOfWeek: "startofweek", plan.FnStartOfMon: "startofmonth",
	plan.FnStartOfYear: "startofyear", plan.FnHourOfDay: "hourofday", plan.FnDayOfMonth: "dayofmonth",
	plan.FnMonthOfYear: "monthofyear", plan.FnYearOf: "getyear", plan.FnArrayLen: "array_length",
	plan.FnArrayJoin: "strcat_array", plan.FnArraySort: "array_sort_asc", plan.FnArrayConcat: "array_concat",
	plan.FnArraySlice: "array_slice", plan.FnArrayHas: "set_has_element", plan.FnArrayIndexOf: "array_index_of",
	plan.FnParseJSON: "parse_json", plan.FnToJSON: "dynamic_to_json", plan.FnBag: "bag_pack",
	plan.FnBagKeys: "bag_keys", plan.FnBase64Decode: "base64_decode_tostring",
	plan.FnBase64Encode: "base64_encode_tostring", plan.FnURLDecode: "url_decode",
	plan.FnURLEncode: "url_encode", plan.FnMD5: "hash_md5", plan.FnSHA1: "hash_sha1",
	plan.FnSHA256: "hash_sha256",
	plan.FnBitAnd: "binary_and", plan.FnBitOr: "binary_or", plan.FnBitXor: "binary_xor",
	plan.FnBitNot: "binary_not", plan.FnShiftLeft: "binary_shift_left", plan.FnShiftRight: "binary_shift_right",
	plan.FnSin: "sin", plan.FnCos: "cos", plan.FnTan: "tan", plan.FnAsin: "asin",
	plan.FnAcos: "acos", plan.FnAtan: "atan", plan.FnAtan2: "atan2", plan.FnPi: "pi",
}

var trimNames = map[string]string{plan.FnTrim: "trim", plan.FnLTrim: "trim_start", plan.FnRTrim: "trim_end"}

var timeUnits = map[string]string{"second": "1s", "minute": "1m", "hour": "1h", "day": "1d"}

func invoke(name string, args ...string) frag {
	return atom(name + "(" + strings.Join(args, ", ") + ")")
}

func (c *speller) call(x *plan.Call) frag {
	args := func() []string {
		out := make([]string, len(x.Args))
		for i, a := range x.Args {
			out[i] = c.value(a)
		}
		return out
	}
	if x.Fn == "" {
		if x.Lang == plan.SPL {
			return c.splCall(x)
		}
		if x.Lang != plan.KQL {
			return c.cannot(plan.NotMapped, "fn:"+strings.ToLower(x.Native))
		}
		return invoke(x.Native, args()...)
	}
	need := func(n int) bool {
		if len(x.Args) == n {
			return true
		}
		c.cannot(plan.NotMapped, "fn:"+x.Fn)
		return false
	}
	switch x.Fn {
	case plan.FnBag:
		if literalValue(x) {
			return atom("dynamic(" + c.dynamic(x) + ")")
		}
	}
	if out, ok := c.optionalColumn(x); ok {
		return out
	}
	if out, ok := c.splitPart(x); ok {
		return out
	}
	switch x.Fn {
	case plan.FnIf, plan.FnCase:
		return c.choice(x)
	case plan.FnHasAny, plan.FnHasAll:
		if !need(2) {
			return atom("?")
		}
		op := "has_any"
		if x.Fn == plan.FnHasAll {
			op = "has_all"
		}
		subject := c.subject(x.Args[0])
		// A literal list is its term tests.
		if list, ok := x.Args[1].(*plan.Call); ok && list.Fn == plan.FnArray {
			items := make([]frag, len(list.Args))
			for i, item := range list.Args {
				items[i] = leveled(subject+" has "+c.operand(item, lvlAdd), lvlTest)
			}
			if len(items) == 0 {
				return c.cannot(plan.NotMapped, "empty-list")
			}
			if x.Fn == plan.FnHasAll {
				return combine(lvlAnd, items)
			}
			return combine(lvlOr, items)
		}
		return leveled(subject+" "+op+" ("+c.value(x.Args[1])+")", lvlTest)
	case plan.FnExtract:
		if !need(3) {
			return atom("?")
		}
		a := args()
		return invoke("extract", a[1], a[2], a[0])
	case plan.FnTrim, plan.FnLTrim, plan.FnRTrim:
		if !need(1) {
			return atom("?")
		}
		return invoke(trimNames[x.Fn], quote(`\s+`), c.value(x.Args[0]))
	case plan.FnFloor:
		if !need(1) {
			return atom("?")
		}
		return invoke("bin", c.value(x.Args[0]), "1")
	case plan.FnStartOfHour:
		if !need(1) {
			return atom("?")
		}
		return invoke("bin", c.value(x.Args[0]), "1h")
	case plan.FnDayOfWeek:
		if !need(1) {
			return atom("?")
		}
		return atom("tolong(dayofweek(" + c.value(x.Args[0]) + ") / 1d)")
	case plan.FnUnixTime:
		if !need(1) {
			return atom("?")
		}
		return atom("tolong((" + c.operand(x.Args[0], lvlAdd) + " - datetime(1970-01-01)) / 1s)")
	case plan.FnTimeDiff:
		if !need(3) {
			return atom("?")
		}
		if x.Lang == plan.KQL && x.Native == "datetime_diff" {
			return invoke("datetime_diff", args()...)
		}
		unit, ok := x.Args[0].(*plan.Lit)
		if !ok || timeUnits[unit.Text] == "" {
			return c.cannot(plan.NotMapped, "fn:time_diff")
		}
		return atom("tolong((" + c.operand(x.Args[1], lvlAdd) + " - " + c.operand(x.Args[2], lvlMul) + ") / " + timeUnits[unit.Text] + ")")
	case plan.FnFormatTime:
		if !need(2) {
			return atom("?")
		}
		lit, ok := x.Args[1].(*plan.Lit)
		if !ok {
			return c.cannot(plan.NotMapped, "fn:format_time")
		}
		return c.formatTime(x, c.value(x.Args[0]), lit.Text)
	case plan.FnArray:
		if literalValue(x) {
			return atom("dynamic(" + c.dynamic(x) + ")")
		}
		return invoke("pack_array", args()...)
	case plan.FnArrayDistinct:
		if !need(1) {
			return atom("?")
		}
		return invoke("set_union", c.value(x.Args[0]), c.value(x.Args[0]))
	case plan.FnIsIPv4:
		if !need(1) {
			return atom("?")
		}
		return atom("isnotnull(parse_ipv4(" + c.value(x.Args[0]) + "))")
	case plan.FnIsPrivateIP:
		if !need(1) {
			return atom("?")
		}
		v := c.value(x.Args[0])
		return combine(lvlOr, []frag{invoke("ipv4_is_private", v), invoke("ipv4_is_in_range", v, quote("127.0.0.0/8"))})
	case plan.FnGeoCountry:
		if !need(1) {
			return atom("?")
		}
		return atom("geo_info_from_ip_address(" + c.value(x.Args[0]) + ").country")
	case plan.FnMvfilter:
		c.w.Note(x.Span, "function-nuance", "KQL has no mvfilter function; mv-apply filters the values of a row.")
		return c.cannot(plan.NoEquivalent, "fn:mvfilter")
	case plan.FnMvzip:
		c.w.Note(x.Span, "function-nuance", "KQL zip pairs values into arrays; no function joins each pair into one text.")
		return c.cannot(plan.NoEquivalent, "fn:mvzip")
	}
	name, ok := canonicalNames[x.Fn]
	if !ok {
		return c.cannot(plan.NotMapped, "fn:"+x.Fn)
	}
	return invoke(name, args()...)
}

// sameMath are the SPL functions Kusto has under the same name.
var sameMath = words("sin cos tan asin acos atan atan2 sqrt exp")

// splCall writes an SPL function that the plan has no canonical form for.
func (c *speller) splCall(x *plan.Call) frag {
	name := strings.ToLower(x.Native)
	n := len(x.Args)
	switch {
	case sameMath[name]:
		args := make([]string, n)
		for i, a := range x.Args {
			args[i] = c.value(a)
		}
		return invoke(name, args...)
	case name == "mvindex" && n == 2:
		// A position counted from the end; Kusto counts it the same way.
		if i, ok := x.Args[1].(*plan.Lit); ok && i.Kind == plan.Int {
			return atom(c.expr(x.Args[0]).at(lvlAtom) + "[" + i.Text + "]")
		}
	case name == "mvindex" && n == 3:
		return invoke("array_slice", c.value(x.Args[0]), c.value(x.Args[1]), c.value(x.Args[2]))
	case name == "substr" && (n == 2 || n == 3):
		if _, literal := x.Args[1].(*plan.Lit); !literal {
			c.w.Note(x.Span, "assumed-definition", "substr with a computed start: the start is taken to be positive.")
			args := []string{c.value(x.Args[0]), c.operand(x.Args[1], lvlAdd) + " - 1"}
			if n == 3 {
				args = append(args, c.value(x.Args[2]))
			}
			return invoke("substring", args...)
		}
	case name == "printf" && n > 0:
		if out, ok := c.printf(x); ok {
			return out
		}
	case name == "mvzip":
		// zip pairs the values; nothing joins each pair into a text.
		return c.cannot(plan.NoEquivalent, "fn:mvzip")
	}
	return c.cannot(plan.NotMapped, "fn:"+name)
}

// printf writes a format of text and number fields as the pieces joined.
func (c *speller) printf(x *plan.Call) (frag, bool) {
	format, ok := x.Args[0].(*plan.Lit)
	if !ok || format.Kind != plan.String {
		return frag{}, false
	}
	var parts []string
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			parts = append(parts, quote(text.String()))
			text.Reset()
		}
	}
	next := 1
	for i := 0; i < len(format.Text); i++ {
		if format.Text[i] != '%' {
			text.WriteByte(format.Text[i])
			continue
		}
		if i+1 >= len(format.Text) {
			return frag{}, false
		}
		i++
		switch format.Text[i] {
		case '%':
			text.WriteByte('%')
		case 's', 'd':
			if next >= len(x.Args) {
				return frag{}, false
			}
			flush()
			parts = append(parts, c.value(x.Args[next]))
			next++
		default:
			return frag{}, false
		}
	}
	flush()
	// strcat takes at most 64 pieces.
	if next != len(x.Args) || len(parts) == 0 || len(parts) > 64 {
		return frag{}, false
	}
	return invoke("strcat", parts...), true
}

// choice writes iff and case. A missing result takes the type of the others:
// a KQL text is never null.
func (c *speller) choice(x *plan.Call) frag {
	n := len(x.Args)
	if x.Fn == plan.FnIf && n != 3 || x.Fn == plan.FnCase && (n < 3 || n%2 == 0) {
		return c.cannot(plan.NotMapped, "fn:"+x.Fn)
	}
	isTest := func(i int) bool {
		return x.Fn == plan.FnIf && i == 0 || x.Fn == plan.FnCase && i%2 == 0 && i+1 < n
	}
	null := "dynamic(null)"
	for i, a := range x.Args {
		if lit, ok := a.(*plan.Lit); ok && !isTest(i) && lit.Kind != plan.Null {
			null = map[plan.LitKind]string{plan.String: `""`, plan.Int: "long(null)", plan.Float: "real(null)", plan.Bool: "bool(null)"}[lit.Kind]
			if null == "" {
				null = "dynamic(null)"
			}
			break
		}
	}
	// Where every value is the time of the event, nothing is a null of the
	// time type: the branches of iff and case have one type.
	times := false
	for i, a := range x.Args {
		if lit, ok := a.(*plan.Lit); isTest(i) || ok && lit.Kind == plan.Null {
			continue
		}
		f, named := a.(*plan.Field)
		if times = isEventTime(a) || named && slices.Contains(eventTimeNames, f.Name); !times {
			break
		}
	}
	if times {
		null = "datetime(null)"
	}
	args := make([]string, n)
	for i, a := range x.Args {
		switch {
		case isTest(i):
			args[i] = c.condition(a).String()
		case nullLit(a):
			args[i] = null
		default:
			args[i] = c.value(a)
		}
	}
	name := "case"
	if x.Fn == plan.FnIf {
		name = "iff"
	}
	return invoke(name, args...)
}

// literalValue reports whether e can stand inside dynamic().
func literalValue(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Lit:
		return x.Kind == plan.String || x.Kind == plan.Int || x.Kind == plan.Float || x.Kind == plan.Bool || x.Kind == plan.Null
	case *plan.Call:
		if x.Fn != plan.FnArray && (x.Fn != plan.FnBag || len(x.Args)%2 != 0) {
			return false
		}
		for i, a := range x.Args {
			if x.Fn == plan.FnBag && i%2 == 0 && !stringLit(a) || !literalValue(a) {
				return false
			}
		}
		return true
	}
	return false
}

// dynamic writes the inside of dynamic().
func (c *speller) dynamic(e plan.Expr) string {
	switch x := e.(type) {
	case *plan.Lit:
		if x.Kind == plan.Null {
			return "null"
		}
		return c.value(x)
	case *plan.Call:
		if x.Fn == plan.FnBag {
			var parts []string
			for i := 0; i+1 < len(x.Args); i += 2 {
				parts = append(parts, c.value(x.Args[i])+": "+c.dynamic(x.Args[i+1]))
			}
			return "{" + strings.Join(parts, ", ") + "}"
		}
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = c.dynamic(a)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return c.value(e)
}

// The strftime fields that format_datetime writes, and the longer forms that
// stand for several of them.
var (
	dotNetFields = map[byte]string{'Y': "yyyy", 'y': "yy", 'm': "MM", 'd': "dd", 'H': "HH", 'I': "hh", 'p': "tt", 'M': "mm", 'S': "ss", 'Q': "fff"}
	shortForms   = strings.NewReplacer("%%", "%%", "%F", "%Y-%m-%d", "%T", "%H:%M:%S", "%X", "%H:%M:%S", "%3Q", "%Q")
)

// The names strftime writes for "%a", "%A", "%b" and "%B", in the order of
// dayofweek and monthofyear.
var (
	dayNames   = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	monthNames = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
)

// names lists the names a strftime letter stands for.
func names(letter byte) []string {
	all := dayNames
	if letter == 'b' || letter == 'B' {
		all = monthNames
	}
	out := slices.Clone(all)
	if letter == 'a' || letter == 'b' {
		for i := range out {
			out[i] = out[i][:3]
		}
	}
	return out
}

// timeName takes the name of the weekday or the month of a time out of a
// list: format_datetime has none (learn.microsoft.com/kusto/query/
// day-of-week-function, monthofyear-function).
func timeName(letter byte, value string) string {
	quoted := names(letter)
	for i, name := range quoted {
		quoted[i] = quote(name)
	}
	index := "toint(dayofweek(" + value + ") / 1d)"
	if letter == 'b' || letter == 'B' {
		index = "monthofyear(" + value + ") - 1"
	}
	return "dynamic([" + strings.Join(quoted, ", ") + "])[" + index + "]"
}

// formatTime writes a time in a strftime format. format_datetime takes only a
// few separators, so other text is joined to its results.
func (c *speller) formatTime(x *plan.Call, value, format string) frag {
	var parts []string
	var date, text strings.Builder
	dated := false
	flushText := func() {
		if text.Len() > 0 {
			parts = append(parts, quote(text.String()))
			text.Reset()
		}
	}
	flushDate := func() bool {
		defer func() { date.Reset(); dated = false }()
		if !dated {
			text.WriteString(date.String())
			return true
		}
		flushText()
		parts = append(parts, invoke("format_datetime", value, quote(date.String())).String())
		// The reader has to know the format again.
		_, ok := strftime(date.String())
		return ok
	}
	if strings.Contains(format, "%X") {
		c.w.Note(x.Span, plan.NoteTimeFormat, "%%X is the time of day of the user's locale; it is written as hours, minutes and seconds.")
	}
	if strings.Contains(format, "%c") {
		c.w.Note(x.Span, plan.NoteTimeFormat, "%%c is the date and time in the server's locale; it is written as the US English Linux form %%a %%b %%d %%H:%%M:%%S %%Y.")
		format = strings.ReplaceAll(format, "%c", "%a %b %d %H:%M:%S %Y")
	}
	format = shortForms.Replace(format)
	for i := 0; i < len(format); i++ {
		switch {
		case format[i] == '%' && i+1 < len(format):
			i++
			if field := dotNetFields[format[i]]; field != "" {
				if !dated {
					before := date.String()
					date.Reset()
					text.WriteString(before)
					dated = true
				}
				date.WriteString(field)
				continue
			}
			if !flushDate() {
				return c.cannot(plan.NotMapped, "fn:format_time")
			}
			switch format[i] {
			case 'Z':
				c.w.Note(x.Span, "function-nuance", "KQL times are in UTC; the source writes the name of the user's time zone.")
				c.w.Note(x.Span, plan.NoteTimeFormat, "The time zone is written as the letters UTC.")
				text.WriteString("UTC")
			case '%':
				text.WriteString("%")
			case 'P':
				// am and pm in lower case.
				flushText()
				parts = append(parts, invoke("tolower", invoke("format_datetime", value, quote("tt")).String()).String())
			case 'a', 'A', 'b', 'B':
				flushText()
				parts = append(parts, timeName(format[i], value))
			case 'c':
				// The date and time of the user's locale has no fixed form.
				return c.cannot(plan.NoEquivalent, "fn:format_time")
			default:

				return c.cannot(plan.NotMapped, "fn:format_time")
			}
		case strings.IndexByte("-/: ._,[]", format[i]) >= 0:
			date.WriteByte(format[i])
		default:
			if !flushDate() {
				return c.cannot(plan.NotMapped, "fn:format_time")
			}
			text.WriteByte(format[i])
		}
	}
	if !flushDate() {
		return c.cannot(plan.NotMapped, "fn:format_time")
	}
	flushText()
	// One name is an element of a dynamic array, which strcat makes a text.
	named := len(parts) == 1 && strings.HasPrefix(parts[0], "dynamic([")
	if len(parts) == 1 && strings.HasPrefix(parts[0], "format_datetime(") {
		return atom(parts[0])
	}
	if len(parts) < 2 && !named {
		return c.cannot(plan.NotMapped, "fn:format_time")
	}
	return invoke("strcat", parts...)
}
