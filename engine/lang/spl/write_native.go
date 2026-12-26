package spl

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The names eval gives a regex delimiter that text does not hold.
const splitMark = "§§"

var specialChars = `([^A-Za-z0-9 ])`

// escaped writes a value as an expression that matches its text.
func escaped(value string) string {
	return "replace(" + value + ", " + quote(specialChars) + ", " + quote(`\\\1`) + ")"
}

func stringLit(e plan.Expr) (string, bool) {
	l, ok := e.(*plan.Lit)
	if !ok || l.Kind != plan.String {
		return "", false
	}
	return l.Text, true
}

// listed gives the values of a literal list.
func listed(e plan.Expr) ([]string, bool) {
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnArray {
		return nil, false
	}
	out := make([]string, len(c.Args))
	for i, a := range c.Args {
		if out[i], ok = stringLit(a); !ok {
			return nil, false
		}
	}
	return out, true
}

// summed marks a result that is a chain of sums or joins.
func summed(x piece, ok bool, no *emit.Cannot) (piece, bool, *emit.Cannot) {
	x.bind = bindSum
	return x, ok, no
}

// eval builds a call from written arguments, giving up on the first that
// cannot be written.
func (p *printer) eval(build func([]string) string, items ...plan.Expr) (piece, bool, *emit.Cannot) {
	args, no := p.args(items)
	if no != nil {
		return piece{}, true, no
	}
	return atomic(build(args)), true, nil
}

// trimmed removes the matches of an expression from one or both ends.
func (p *printer) trimmed(c *plan.Call, start, end bool) (piece, bool, *emit.Cannot) {
	if len(c.Args) != 2 {
		return piece{}, false, nil
	}
	pattern, ok := stringLit(c.Args[0])
	if !ok {
		return piece{}, false, nil
	}
	var parts []string
	if start {
		parts = append(parts, "^(?:"+pattern+")+")
	}
	if end {
		parts = append(parts, "(?:"+pattern+")+$")
	}
	return p.eval(func(a []string) string {
		return "replace(" + a[0] + ", " + quote(strings.Join(parts, "|")) + `, "")`
	}, c.Args[1])
}

var ipv4Range = regexp.MustCompile(`^([0-9]{1,3}\.){3}[0-9]{1,3}(/[0-9]{1,2})?$`)

// rangesOf gives the networks of a literal list of IPv4 ranges. An IPv6 range
// is left out: the source's test reads none.
func rangesOf(ranges []plan.Expr) ([]string, bool) {
	var all []string
	for _, r := range ranges {
		if list, ok := listed(r); ok {
			all = append(all, list...)
		} else if s, ok := stringLit(r); ok {
			all = append(all, s)
		} else {
			return nil, false
		}
	}
	var networks []string
	for _, r := range all {
		if strings.Contains(r, ":") {
			continue
		}
		if !ipv4Range.MatchString(r) {
			return nil, false
		}
		if !strings.Contains(r, "/") {
			r += "/32"
		}
		networks = append(networks, r)
	}
	return networks, len(networks) > 0
}

// ipv4Terms tests text for one of the addresses, or address prefixes, that
// stands between characters that are neither letters nor digits.
func (p *printer) ipv4Terms(c *plan.Call, prefix bool) (piece, bool, *emit.Cannot) {
	if len(c.Args) < 2 {
		return piece{}, false, nil
	}
	var values []string
	for _, a := range c.Args[1:] {
		if list, ok := listed(a); ok {
			values = append(values, list...)
		} else if s, ok := stringLit(a); ok {
			values = append(values, s)
		} else {
			return piece{}, false, nil
		}
	}
	var parts []string
	for _, v := range values {
		// A value that is no address, or no prefix of one that ends in a
		// dot, is found nowhere.
		if rest, ok := addressRest(v, prefix); ok {
			parts = append(parts, regexp.QuoteMeta(v)+rest)
		}
	}
	if len(parts) == 0 {
		return atomic("false()"), true, nil
	}
	pattern := "(^|" + notTerm + ")(?:" + strings.Join(parts, "|") + ")($|" + notTerm + ")"
	return p.eval(func(a []string) string { return "match(" + a[0] + ", " + quote(pattern) + ")" }, c.Args[0])
}

var versionText = `^[0-9]+(\.[0-9]+){0,3}$`

// version writes a version number as text that sorts as the version does.
func (p *printer) version(c *plan.Call) (piece, bool, *emit.Cannot) {
	if len(c.Args) != 1 {
		return piece{}, false, nil
	}
	return p.eval(func(a []string) string {
		parts := make([]string, 4)
		for i := range parts {
			parts[i] = "tonumber(coalesce(mvindex(split(" + a[0] + `, "."), ` + strconv.Itoa(i) + `), "0"))`
		}
		return "if(match(" + a[0] + ", " + quote(versionText) + `), printf("%09d.%09d.%09d.%09d", ` + strings.Join(parts, ", ") + "), null())"
	}, c.Args[0])
}

// timeLayouts translate the pieces of a Kusto time format.
var timeLayouts = []struct{ kql, spl string }{
	{"yyyy", "%Y"}, {"yy", "%y"}, {"MM", "%m"}, {"dd", "%d"}, {"HH", "%H"}, {"hh", "%I"}, {"mm", "%M"}, {"ss", "%S"},
	{"ffffff", "%6N"}, {"fff", "%3N"}, {"tt", "%p"},
}

const formatDelimiters = ` -/:,.[]_`

func timeFormat(kql string) (string, bool) {
	var b strings.Builder
next:
	for i := 0; i < len(kql); {
		for _, l := range timeLayouts {
			if strings.HasPrefix(kql[i:], l.kql) {
				b.WriteString(l.spl)
				i += len(l.kql)
				continue next
			}
		}
		if !strings.ContainsRune(formatDelimiters, rune(kql[i])) && kql[i] != 'T' {
			return "", false
		}
		b.WriteByte(kql[i])
		i++
	}
	return b.String(), true
}

// span fields of format_timespan, each a printf of the seconds.
var spanFields = []struct{ kql, format, value string }{
	{"dd", "%02d", "floor(%s / 86400)"}, {"d", "%d", "floor(%s / 86400)"},
	{"HH", "%02d", "floor(%s / 3600) %% 24"}, {"hh", "%02d", "floor(%s / 3600) %% 24"}, {"h", "%d", "floor(%s / 3600) %% 24"},
	{"mm", "%02d", "floor(%s / 60) %% 60"}, {"m", "%d", "floor(%s / 60) %% 60"},
	{"ss", "%02d", "floor(%s) %% 60"}, {"s", "%d", "floor(%s) %% 60"},
}

func (p *printer) formatSpan(c *plan.Call) (piece, bool, *emit.Cannot) {
	if len(c.Args) != 2 {
		return piece{}, false, nil
	}
	layout, ok := stringLit(c.Args[1])
	if !ok {
		return piece{}, false, nil
	}
	var format strings.Builder
	var values []string
next:
	for i := 0; i < len(layout); {
		for _, f := range spanFields {
			if strings.HasPrefix(layout[i:], f.kql) {
				format.WriteString(f.format)
				values = append(values, f.value)
				i += len(f.kql)
				continue next
			}
		}
		if !strings.ContainsRune(formatDelimiters, rune(layout[i])) {
			return piece{}, false, nil
		}
		format.WriteByte(layout[i])
		i++
	}
	return p.eval(func(a []string) string {
		out := "printf(" + quote(format.String())
		for _, v := range values {
			out += ", " + strings.ReplaceAll(strings.Replace(v, "%s", a[0], 1), "%%", "%")
		}
		return out + ")"
	}, c.Args[0])
}

// distance writes the great-circle distance in metres of two points given as
// longitude and latitude in degrees.
func (p *printer) distance(c *plan.Call) (piece, bool, *emit.Cannot) {
	p.note(c.Span, "function-nuance", "The distance is that on a sphere of the mean radius of the earth.")
	perDegree := &plan.Lit{Span: c.Span, Kind: plan.Float, Text: strconv.FormatFloat(math.Pi/180, 'f', 15, 64)}
	radians := make([]plan.Expr, len(c.Args))
	for i, a := range c.Args {
		radians[i] = &plan.Arith{Span: c.Span, Op: "*", L: a, R: perDegree}
	}
	return p.eval(func(a []string) string {
		lat1, lat2, delta := a[0], a[1], a[2]
		return "6371008.8 * acos(sin(" + lat1 + ") * sin(" + lat2 + ") + cos(" + lat1 + ") * cos(" + lat2 + ") * cos(" + delta + "))"
	}, radians[1], radians[3], &plan.Arith{Span: c.Span, Op: "-", L: radians[2], R: radians[0]})
}

var partFormats = map[string]string{
	"year": "%Y", "month": "%m", "day": "%d", "hour": "%H", "minute": "%M", "second": "%S", "dayofyear": "%j",
}

var addUnits = map[string]int{"second": 1, "minute": 60, "hour": 3600, "day": 86400, "week": 604800}

// kqlNative writes the KQL functions beyond those of kqlCall.
func (p *printer) kqlNative(c *plan.Call) (piece, bool, *emit.Cannot) {
	if fn, detail, ok := plan.Nearly(c); ok {
		p.note(c.Span, plan.NoteFunctionNuance, detail)
		out, no := p.value(&plan.Call{Span: c.Span, Fn: fn, Args: c.Args})
		return out, true, no
	}
	n := len(c.Args)
	switch name := strings.ToLower(c.Native); name {
	case "trim":
		return p.trimmed(c, true, true)
	case "trim_start":
		return p.trimmed(c, true, false)
	case "trim_end":
		return p.trimmed(c, false, true)
	case "split":
		// With an index the result holds that one part.
		if n == 3 {
			return p.eval(func(a []string) string { return "mvindex(split(" + a[0] + ", " + a[1] + "), " + a[2] + ")" }, c.Args...)
		}
	case "has_any_ipv4_prefix", "has_ipv4_prefix":
		return p.ipv4Terms(c, true)
	case "has_any_ipv4", "has_ipv4":
		return p.ipv4Terms(c, false)
	case "parse_version":
		return p.version(c)
	case "set_has_element", "array_index_of":
		if n == 2 {
			found := func(a []string) string { return "mvfind(" + a[0] + `, "^" . ` + escaped(a[1]) + ` . "$")` }
			if name == "set_has_element" {
				return p.eval(func(a []string) string { return "isnotnull(" + found(a) + ")" }, c.Args...)
			}
			return p.eval(func(a []string) string { return "coalesce(" + found(a) + ", -1)" }, c.Args...)
		}
	case "set_intersect", "set_difference":
		if n != 2 {
			break
		}
		if f, ok := c.Args[0].(*plan.Field); ok {
			test := "isnotnull"
			if name == "set_difference" {
				test = "isnull"
			}
			return p.eval(func(a []string) string {
				return "mvdedup(mvmap(" + a[0] + ", if(" + test + "(mvfind(" + a[1] + `, "^" . ` + escaped(reference(f.Name)) + ` . "$")), ` + a[0] + ", null())))"
			}, c.Args...)
		}
	case "strcat_delim":
		if n >= 3 {
			return summed(p.eval(func(a []string) string { return strings.Join(a[1:], " . "+a[0]+" . ") }, c.Args...))
		}
	case "tobool", "toboolean":
		if n == 1 {
			return p.boolean(c.Args[0])
		}
	case "rand":
		if n == 1 {
			out, no := p.value(&plan.Arith{Span: c.Span, Op: "%", L: &plan.Call{Span: c.Span, Native: "random", Lang: plan.SPL}, R: c.Args[0]})
			return out, true, no
		}
	case "ingestion_time":
		if n == 0 {
			return atomic("_indextime"), true, nil
		}
	case "bin_at":
		if n == 3 {
			size, ok := seconds(c.Args[1])
			step := strconv.Itoa(size)
			if l, lit := c.Args[1].(*plan.Lit); !ok && lit && number(l) {
				step, ok = numberText(l)
			}
			if ok {
				return summed(p.eval(func(a []string) string {
					return "floor((" + a[0] + " - " + a[1] + ") / " + step + ") * " + step + " + " + a[1]
				}, c.Args[0], c.Args[2]))
			}
		}
	case "datetime_add":
		if n != 3 {
			break
		}
		unit, ok := stringLit(c.Args[0])
		if !ok {
			break
		}
		unit = strings.ToLower(unit)
		if size := addUnits[unit]; size > 0 {
			seconds := &plan.Arith{Span: c.Span, Op: "*", L: c.Args[1], R: &plan.Lit{Span: c.Span, Kind: plan.Int, Text: strconv.Itoa(size)}}
			out, no := p.value(&plan.Arith{Span: c.Span, Op: "+", L: c.Args[2], R: seconds})
			return out, true, no
		}
		months := map[string]string{"month": "mon", "year": "y", "quarter": "q"}[unit]
		if count, ok := intValue(c.Args[1]); ok && months != "" {
			return p.eval(func(a []string) string {
				return "relative_time(" + a[0] + ", " + quote(plusSign(count)+strconv.Itoa(count)+months) + ")"
			}, c.Args[2])
		}
	case "datetime_part":
		if n == 2 {
			if part, ok := stringLit(c.Args[0]); ok && partFormats[strings.ToLower(part)] != "" {
				return p.eval(func(a []string) string {
					return "tonumber(strftime(" + a[0] + ", " + quote(partFormats[strings.ToLower(part)]) + "))"
				}, c.Args[1])
			}
		}
	case "dayofweek":
		// A timespan since Sunday, which is seconds here.
		if n == 1 {
			return p.eval(func(a []string) string { return "tonumber(strftime(" + a[0] + `, "%w")) * 86400` }, c.Args...)
		}
	case "make_datetime":
		if n >= 3 && n <= 6 {
			return p.eval(func(a []string) string {
				for len(a) < 6 {
					a = append(a, "0")
				}
				return `strptime(printf("%04d-%02d-%02d %02d:%02d:%02d", ` + strings.Join(a, ", ") + `), "%Y-%m-%d %H:%M:%S")`
			}, c.Args...)
		}
	case "format_datetime":
		if n == 2 {
			if layout, ok := stringLit(c.Args[1]); ok {
				if format, ok := timeFormat(layout); ok {
					return p.eval(func(a []string) string { return "strftime(" + a[0] + ", " + quote(format) + ")" }, c.Args[0])
				}
			}
		}
	case "format_timespan":
		return p.formatSpan(c)
	case "parse_url", "parseurl":
		return p.urlObject(c)
	case "has_any", "has_all":
		return p.holdsTerms(c)
	case "countof":
		if n == 2 {
			return p.countOf(c)
		}
	case "replace_strings":
		if n == 3 {
			from, a := listed(c.Args[1])
			to, b := listed(c.Args[2])
			if a && b && len(from) == len(to) {
				return p.eval(func(v []string) string {
					out := v[0]
					for i := range from {
						out = "replace(" + out + ", " + quote(regexp.QuoteMeta(from[i])) + ", " + quote(strings.ReplaceAll(to[i], `\`, `\\`)) + ")"
					}
					return out
				}, c.Args[0])
			}
		}
	case "geo_distance_2points":
		if n == 4 {
			return p.distance(c)
		}
	case "extract_json", "extractjson":
		if n >= 2 {
			if path, ok := stringLit(c.Args[0]); ok && jsonMember.MatchString(path) {
				p.json(c.Span)
				return p.eval(func(a []string) string {
					return "json_extract(" + a[0] + ", " + quote(splPath(path)) + ")"
				}, c.Args[1])
			}
		}
	case "bag_keys":
		if n == 1 {
			return p.eval(func(a []string) string { return "json_array_to_mv(json_keys(" + a[0] + "))" }, c.Args...)
		}
	case "range":
		if n >= 2 && n <= 3 {
			// Kusto's range includes stop; SPL's mvrange excludes end.
			var step plan.Expr = &plan.Lit{Span: c.Span, Kind: plan.Int, Text: "1"}
			if n == 3 {
				step = c.Args[2]
			}
			end := &plan.Arith{Span: c.Span, Op: "+", L: c.Args[1], R: step}
			p.note(c.Span, "function-nuance", "Kusto's range includes stop; SPL's mvrange excludes end, so the end is written as stop + step.")
			return p.eval(func(a []string) string { return "mvrange(" + a[0] + ", " + a[1] + ", " + a[2] + ")" }, c.Args[0], end, step)
		}
	}
	return piece{}, false, nil
}

var jsonMember = regexp.MustCompile(`^\$((\.[A-Za-z_][A-Za-z0-9_]*)|(\[[0-9]+\]))+$`)

// splPath writes a Kusto JSON path as an SPL one.
func splPath(path string) string {
	path = strings.NewReplacer("[", "{", "]", "}").Replace(strings.TrimPrefix(path, "$"))
	return strings.TrimPrefix(path, ".")
}

func plusSign(n int) string {
	if n >= 0 {
		return "+"
	}
	return ""
}

func (p *printer) boolean(x plan.Expr) (piece, bool, *emit.Cannot) {
	return p.eval(func(a []string) string {
		text := "tostring(" + a[0] + ")"
		return "case(match(" + text + `, "(?i)^(true|1)$"), "true", match(` + text + `, "(?i)^(false|0)$"), "false")`
	}, x)
}

// countOf counts a literal text in a value.
func (p *printer) countOf(c *plan.Call) (piece, bool, *emit.Cannot) {
	sub, ok := stringLit(c.Args[1])
	if !ok || sub == "" {
		return piece{}, false, nil
	}
	for i := 1; i < len(sub); i++ {
		if strings.HasPrefix(sub, sub[i:]) {
			p.note(c.Span, "function-nuance", "Occurrences that overlap are counted once.")
			break
		}
	}
	return summed(p.eval(func(a []string) string {
		return "coalesce(mvcount(split(replace(" + a[0] + ", " + quote(regexp.QuoteMeta(sub)) + ", " + quote(splitMark) + "), " + quote(splitMark) + ")), 1) - 1"
	}, c.Args[0]))
}

// canonical writes the functions with a canonical name that need more than
// another name.
func (p *printer) canonical(c *plan.Call) (piece, bool, *emit.Cannot) {
	n := len(c.Args)
	switch c.Fn {
	case plan.FnArray:
		// A multivalue field cannot hold a Boolean.
		if p.foreign() && p.holdsTruth(c) {
			return piece{}, true, emit.No(plan.NoEquivalent, "bool-list")
		}
		if n == 0 {
			// json_array() makes an empty JSON array, which reads back as a list.
			return atomic("json_array()"), true, nil
		}
		if slices.ContainsFunc(c.Args, notLiteral) {
			p.note(c.Span, plan.NoteFlatLists, "SPL has no list inside a list: a member that is a list itself is joined in.")
		}
		return p.eval(func(a []string) string { return "mvappend(" + strings.Join(a, ", ") + ")" }, c.Args...)
	case plan.FnIndexOf:
		if n == 2 {
			if sub, ok := stringLit(c.Args[1]); ok {
				quoted := regexp.QuoteMeta(sub)
				return p.eval(func(a []string) string {
					return "if(match(" + a[0] + ", " + quote(quoted) + "), len(replace(" + a[0] + ", " + quote(quoted+`[\s\S]*$`) + `, "")), -1)`
				}, c.Args[0])
			}
		}
	case plan.FnCountOf:
		if n == 2 {
			return p.countOf(c)
		}
	case plan.FnSubstr:
		if n >= 2 {
			if _, constant := intValue(c.Args[1]); !constant {
				p.note(c.Span, "function-nuance", "A start below zero counts differently.")
				start := &plan.Arith{Op: "+", L: c.Args[1], R: &plan.Lit{Kind: plan.Int, Text: "1"}}
				items := append([]plan.Expr{c.Args[0], start}, c.Args[2:]...)
				return p.eval(func(a []string) string { return "substr(" + strings.Join(a, ", ") + ")" }, items...)
			}
		}
	case plan.FnArraySlice:
		if n == 3 {
			return p.eval(func(a []string) string { return "mvindex(" + strings.Join(a, ", ") + ")" }, c.Args...)
		}
	case plan.FnArrayHas, plan.FnArrayIndexOf:
		if n == 2 {
			if _, lit := c.Args[1].(*plan.Lit); !lit {
				found := func(a []string) string { return "mvfind(" + a[0] + `, "^" . ` + escaped(a[1]) + ` . "$")` }
				if c.Fn == plan.FnArrayHas {
					return p.eval(func(a []string) string { return "isnotnull(" + found(a) + ")" }, c.Args...)
				}
				return p.eval(func(a []string) string { return "coalesce(" + found(a) + ", -1)" }, c.Args...)
			}
		}
	case plan.FnToBool:
		if n == 1 {
			return p.boolean(c.Args[0])
		}
	case plan.FnHasAny, plan.FnHasAll:
		return p.holdsTerms(c)
	case plan.FnBagKeys:
		if n == 1 {
			return p.eval(func(a []string) string { return "json_array_to_mv(json_keys(" + a[0] + "))" }, c.Args...)
		}
	case plan.FnToJSON:
		if n == 1 {
			p.json(c.Span)
			return p.eval(func(a []string) string { return "tostring(" + a[0] + ")" }, c.Args...)
		}
	case plan.FnMvzip:
		if n == 2 || n == 3 {
			return p.eval(func(a []string) string { return "mvzip(" + strings.Join(a, ", ") + ")" }, c.Args...)
		}
	case plan.FnMvfilter:
		if n == 2 {
			v, no := p.value(c.Args[1])
			if no != nil {
				return piece{}, true, no
			}
			return atomic("mvfilter(" + v.text + ")"), true, nil
		}
	}
	return piece{}, false, nil
}

// bound reports a name the query binds, which as a list is not a field.
func (p *printer) bound(name string) bool {
	return regexp.MustCompile(`\blet\s+` + regexp.QuoteMeta(name) + `\b`).MatchString(p.w.Query().Text)
}

// literalItems are the texts of a list, or of several put together, that the
// query spells out.
func literalItems(e plan.Expr) ([]plan.Expr, bool) {
	if _, text := stringLit(e); text {
		return []plan.Expr{e}, true
	}
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnArray && c.Fn != plan.FnArrayConcat {
		return nil, false
	}
	var out []plan.Expr
	for _, arg := range c.Args {
		items, ok := literalItems(arg)
		if !ok {
			return nil, false
		}
		out = append(out, items...)
	}
	return out, true
}

// holdsTerms tests a value for the terms of a list that is not literal, or
// for one literal term.
func (p *printer) holdsTerms(c *plan.Call) (piece, bool, *emit.Cannot) {
	if len(c.Args) != 2 {
		return piece{}, false, nil
	}
	if one, ok := stringLit(c.Args[1]); ok {
		out, no := p.test(&plan.Match{Span: c.Span, X: c.Args[0], Kind: plan.Term, Pattern: plan.Str(one), CI: true})
		return out, true, no
	}
	if terms, ok := literalItems(c.Args[1]); ok && len(terms) > 0 {
		tests := make([]plan.Expr, len(terms))
		for i, term := range terms {
			tests[i] = &plan.Match{Span: c.Span, X: c.Args[0], Kind: plan.Term, Pattern: term, CI: true}
		}
		all := plan.OrOf(tests...)
		if c.Fn == plan.FnHasAll {
			all = plan.AndOf(tests...)
		}
		out, no := p.test(all)
		return out, true, no
	}
	list, ok := c.Args[1].(*plan.Field)
	if !ok || p.bound(list.Name) {
		return piece{}, false, nil
	}
	term := `"(?i)(^|[^0-9A-Za-z])" . ` + escaped(reference(list.Name)) + ` . "($|[^0-9A-Za-z])"`
	return p.eval(func(a []string) string {
		found := "coalesce(mvcount(mvmap(" + a[1] + ", if(match(" + a[0] + ", " + term + "), 1, null()))), 0)"
		if c.Fn == plan.FnHasAll {
			return found + " = mvcount(" + a[1] + ")"
		}
		return found + " > 0"
	}, c.Args...)
}

// literalMember reads a member whose name holds a path character, which only
// json_extract_exact takes as it stands.
func (p *printer) literalMember(x *plan.Index) (piece, bool, *emit.Cannot) {
	key, ok := stringLit(x.Key)
	if !ok || key == "" || plainKey(key) {
		return piece{}, false, nil
	}
	// An XML attribute of parsed XML is written with spath's @ path.
	if strings.HasPrefix(key, "@") && plainKey(key[1:]) && spathCall(x) {
		return piece{}, false, nil
	}
	switch b := x.X.(type) {
	case *plan.Field:
	case *plan.Index:
		if _, _, path := jsonPath(b); !path {
			return piece{}, false, nil
		}
	case *plan.Call:
		if b.Fn != plan.FnParseJSON {
			return piece{}, false, nil
		}
	default:
		return piece{}, false, nil
	}
	p.json(x.Span)
	out, known, no := p.eval(func(a []string) string { return "json_extract_exact(" + a[0] + ", " + quote(key) + ")" }, x.X)
	return out, known, no
}

// allMatches writes the assignments of every match of a one-group expression
// as rex, which alone keeps them, and the others as eval.
func (p *printer) allMatches(x *plan.Extend) (string, bool, *emit.Cannot) {
	var lines []string
	var rest []plan.Assign
	for _, set := range x.Sets {
		c, ok := set.Value.(*plan.Call)
		if !ok || !kqlNamed(c, "extract_all", 2) && !kqlNamed(c, "extract_all", 3) {
			rest = append(rest, set)
			continue
		}
		pattern, lit := stringLit(c.Args[0])
		from, field := fieldName(c.Args[len(c.Args)-1])
		group, one := 1, captureGroups(pattern) == 1
		if len(c.Args) == 3 {
			group, one = oneGroup(c.Args[1])
		}
		if !lit || !field || !one || group < 1 || group > captureGroups(pattern) || !groupName.MatchString(set.Name) {
			return "", false, nil
		}
		// rex keeps only the named group.
		named, ok := nameGroup(pattern, set.Name, group)
		if !ok {
			return "", false, nil
		}
		lines = append(lines, "rex field="+column(from)+" max_match=0 "+quote(named))
	}
	if len(lines) == 0 || !x.Sequential && conflicts(x.Sets) {
		return "", false, nil
	}
	if len(rest) > 0 {
		others := *x
		others.Sets = rest
		text, no := p.extend(&others)
		if no != nil {
			return "", true, no
		}
		lines = append(lines, text)
	}
	return strings.Join(lines, p.br()), true, nil
}

// oneGroup gives the group of a list that selects a single one by number.
func oneGroup(e plan.Expr) (int, bool) {
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnArray || len(c.Args) != 1 {
		return 0, false
	}
	return intValue(c.Args[0])
}

const octet = `(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`

var octetText = regexp.MustCompile(`^` + octet + `$`)

// addressRest gives the expression for what follows an address, or a prefix of
// one that ends in a dot.
func addressRest(v string, prefix bool) (string, bool) {
	parts := strings.Split(v, ".")
	whole := len(parts) == 4
	if prefix && len(parts) > 1 && len(parts) <= 4 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
		whole = true
	}
	if !whole {
		return "", false
	}
	for _, part := range parts {
		if !octetText.MatchString(part) {
			return "", false
		}
	}
	missing := 4 - len(parts)
	if missing == 0 {
		return "", true
	}
	return strings.TrimSuffix(strings.Repeat(octet+`\.`, missing), `\.`), true
}
