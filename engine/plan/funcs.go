package plan

import "strings"

// Canonical scalar functions for Call.Fn. The comment gives the argument
// order every reader produces and every writer expects. A reader maps a
// native function only when its meaning matches the line here, including the
// result on a missing argument (null unless stated); otherwise it leaves
// Call.Fn empty. Tests (startswith, like, match, cidrmatch, isnull, in) are
// not calls: they read into Match, Cmp, In, IsNull and IsEmpty.
const (
	// Strings.
	FnLower     = "lower"      // lower(s)
	FnUpper     = "upper"      // upper(s)
	FnLen       = "len"        // len(s): length in characters
	FnSubstr    = "substr"     // substr(s, start, [length]): start counts from 0
	FnConcat    = "concat"     // concat(a, b, ...): strings joined; SPL ".", KQL strcat
	FnReplace   = "replace"    // replace(s, old, new): every literal old replaced
	FnReplaceRe = "replace_re" // replace_re(s, regex, new): every regex match replaced
	FnTrim      = "trim"       // trim(s): white space off both ends
	FnLTrim     = "ltrim"      // ltrim(s)
	FnRTrim     = "rtrim"      // rtrim(s)
	FnSplit     = "split"      // split(s, delimiter): array of strings
	FnIndexOf   = "indexof"    // indexof(s, sub): position from 0, -1 when absent
	FnExtract   = "extract"    // extract(s, regex, group): text of the capture group, null when no match
	FnCountOf   = "count_of"   // count_of(s, sub): number of literal occurrences
	FnReverse   = "reverse"    // reverse(s)
	FnRepeat    = "repeat"     // repeat(s, n)

	// Conversion.
	FnToString = "tostring" // tostring(x)
	FnToNumber = "tonumber" // tonumber(x): floating point, null when not a number
	FnToInt    = "toint"    // toint(x): whole number, null when not a number
	FnToBool   = "tobool"   // tobool(x)
	FnToTime   = "totime"   // totime(x): timestamp from text or number
	FnToSpan   = "tospan"   // tospan(x): duration

	// Choice.
	FnIf       = "if"       // if(test, then, else)
	FnCase     = "case"     // case(test1, value1, ..., default): always ends with a default; a reader adds a Null default where the source has none
	FnCoalesce = "coalesce" // coalesce(a, b, ...): first argument that has a value

	// Numbers.
	FnAbs   = "abs"    // abs(x)
	FnRound = "round"  // round(x, [digits])
	FnFloor = "floor"  // floor(x)
	FnCeil  = "ceil"   // ceil(x)
	FnSqrt  = "sqrt"   // sqrt(x)
	FnPow   = "pow"    // pow(base, exponent)
	FnExp   = "exp"    // exp(x)
	FnLn    = "ln"     // ln(x): natural logarithm
	FnLog10 = "log10"  // log10(x)
	FnLog2  = "log2"   // log2(x)
	FnMinOf = "min_of" // min_of(a, b, ...)
	FnMaxOf = "max_of" // max_of(a, b, ...)
	FnRand  = "rand"   // rand(): number in [0, 1)
	FnSin   = "sin"    // sin(x): x in radians, as for cos and tan
	FnCos   = "cos"    // cos(x)
	FnTan   = "tan"    // tan(x)
	FnAsin  = "asin"   // asin(x): radians, null outside [-1, 1], as for acos
	FnAcos  = "acos"   // acos(x)
	FnAtan  = "atan"   // atan(x)
	FnAtan2 = "atan2"  // atan2(y, x): the angle of the point (x, y)
	FnPi    = "pi"     // pi()
	FnBin   = "bin"    // bin(value, size): value rounded down to a multiple of size; size a Duration literal for times

	// Whole numbers bit by bit.
	FnBitAnd     = "bit_and"     // bit_and(a, b)
	FnBitOr      = "bit_or"      // bit_or(a, b)
	FnBitXor     = "bit_xor"     // bit_xor(a, b)
	FnBitNot     = "bit_not"     // bit_not(a)
	FnShiftLeft  = "shift_left"  // shift_left(a, n): a times 2 to the power n
	FnShiftRight = "shift_right" // shift_right(a, n)

	// Time.
	FnNow         = "now"           // now()
	FnAgo         = "ago"           // ago(duration): now minus duration
	FnFormatTime  = "format_time"   // format_time(t, format): format in strftime notation (%Y-%m-%d %H:%M:%S)
	FnParseTime   = "parse_time"    // parse_time(s, format): format in strftime notation
	FnUnixTime    = "unix_time"     // unix_time(t): seconds since 1970
	FnFromUnix    = "from_unix"     // from_unix(seconds): timestamp
	FnStartOfDay  = "start_of_day"  // start_of_day(t)
	FnStartOfHour = "start_of_hour" // start_of_hour(t)
	FnStartOfWeek = "start_of_week" // start_of_week(t)
	FnStartOfMon  = "start_of_month"
	FnStartOfYear = "start_of_year"
	FnHourOfDay   = "hour_of_day"  // hour_of_day(t): 0 to 23
	FnDayOfWeek   = "day_of_week"  // day_of_week(t): 0 Sunday to 6 Saturday
	FnDayOfMonth  = "day_of_month" // day_of_month(t): 1 to 31
	FnMonthOfYear = "month_of_year"
	FnYearOf      = "year_of"
	FnTimeDiff    = "time_diff" // time_diff(unit, later, earlier): whole units, unit a String literal: second minute hour day

	// Arrays and multi-value fields.
	FnArray         = "array"          // array(a, b, ...): a literal list
	FnArrayLen      = "array_len"      // array_len(a): number of values, null for a missing field
	FnArrayJoin     = "array_join"     // array_join(a, separator)
	FnArrayDistinct = "array_distinct" // array_distinct(a)
	FnArraySort     = "array_sort"     // array_sort(a): ascending
	FnArrayConcat   = "array_concat"   // array_concat(a, b, ...)
	FnArraySlice    = "array_slice"    // array_slice(a, start, end): positions from 0, end inclusive
	FnArrayHas      = "array_has"      // array_has(a, value)
	FnArrayIndexOf  = "array_indexof"  // array_indexof(a, value): position from 0, -1 when absent
	FnHasAny        = "has_any"        // has_any(s, list): s has one of the list's values as a term; only for a list that is not literal
	FnHasAll        = "has_all"        // has_all(s, list)
	FnMvfilter      = "mvfilter"       // mvfilter(a, test): values of a for which test holds, test reading the value as the field it names
	FnMvzip         = "mvzip"          // mvzip(a, b, delim): values of a and b paired, joined by delim

	// Structured values.
	FnParseJSON = "parse_json" // parse_json(s)
	FnToJSON    = "to_json"    // to_json(x): JSON text
	FnBag       = "bag"        // bag(key1, value1, ...): an object literal
	FnBagKeys   = "bag_keys"   // bag_keys(x)

	// Encoding and hashing.
	FnBase64Decode = "base64_decode"
	FnBase64Encode = "base64_encode"
	FnURLDecode    = "url_decode"
	FnURLEncode    = "url_encode"
	FnMD5          = "md5"
	FnSHA1         = "sha1"
	FnSHA256       = "sha256"
	FnSHA512       = "sha512"

	// Addresses.
	FnIsIPv4      = "is_ipv4"       // is_ipv4(s)
	FnIsPrivateIP = "is_private_ip" // is_private_ip(s): RFC 1918 and loopback
	FnGeoCountry  = "geo_country"   // geo_country(ip)
)

// Canonical aggregates for Agg.Fn.
const (
	AggCount      = "count"      // count(): rows; count(x): rows in which x has a value
	AggDCount     = "dcount"     // dcount(x): number of distinct values (a writer notes "approximate-distinct" when its function estimates)
	AggSum        = "sum"        // sum(x)
	AggAvg        = "avg"        // avg(x)
	AggMin        = "min"        // min(x)
	AggMax        = "max"        // max(x)
	AggValues     = "values"     // values(x): the distinct values, order not defined
	AggList       = "list"       // list(x): every value, in row order
	AggFirst      = "first"      // first(x): value in the first row of the group, in current row order
	AggLast       = "last"       // last(x)
	AggAny        = "any"        // any(x): some value of the group
	AggEarliest   = "earliest"   // earliest(x): value of x in the row with the smallest event time
	AggLatest     = "latest"     // latest(x): value of x in the row with the largest event time
	AggArgMax     = "argmax"     // argmax(by, x, ...): values of x in the row where by is largest; x may be Star
	AggArgMin     = "argmin"     // argmin(by, x, ...)
	AggPercentile = "percentile" // percentile(x, p): p from 0 to 100
	AggMedian     = "median"     // median(x)
	AggStdev      = "stdev"      // stdev(x): sample standard deviation
	AggVariance   = "variance"   // variance(x): sample variance
	AggMode       = "mode"       // mode(x): most frequent value
	AggRange      = "range"      // range(x): max minus min
)

// nearly lists the functions of one language that a canonical function stands
// for but for a detail: the language, a colon and the name in small letters.
var nearly = map[string]struct{ fn, detail string }{
	KQL + ":string_size": {FnLen, "the source counts the bytes of the text in UTF-8, this counts its characters"},
	KQL + ":todecimal":   {FnToNumber, "the source keeps 34 digits, a floating-point number about 15"},
}

// Nearly returns the canonical function that stands for a function of one
// language but for a detail, and that detail. A writer whose language lacks
// the function writes the canonical one and declares the detail with the
// note NoteFunctionNuance; a translation that carries the note is compared
// without it (Loose.Nuance).
func Nearly(c *Call) (fn, detail string, ok bool) {
	if c.Fn != "" || c.Native == "" {
		return "", "", false
	}
	entry, ok := nearly[c.Lang+":"+strings.ToLower(c.Native)]
	return entry.fn, entry.detail, ok
}
