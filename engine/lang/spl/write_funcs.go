package spl

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// spelled are the canonical functions SPL has under one name with the same
// arguments.
var spelled = map[string]string{
	plan.FnLower: "lower", plan.FnUpper: "upper", plan.FnLen: "len", plan.FnReplaceRe: "replace",
	plan.FnSplit: "split", plan.FnTrim: "trim", plan.FnLTrim: "ltrim", plan.FnRTrim: "rtrim",
	plan.FnToString: "tostring", plan.FnToNumber: "tonumber", plan.FnCoalesce: "coalesce",
	plan.FnAbs: "abs", plan.FnRound: "round", plan.FnFloor: "floor", plan.FnCeil: "ceiling",
	plan.FnSqrt: "sqrt", plan.FnPow: "pow", plan.FnExp: "exp", plan.FnLn: "ln", plan.FnLog10: "log",
	plan.FnMinOf: "min", plan.FnMaxOf: "max", plan.FnNow: "now",
	plan.FnFormatTime: "strftime", plan.FnParseTime: "strptime", plan.FnURLDecode: "urldecode",
	plan.FnArrayLen: "mvcount", plan.FnArrayJoin: "mvjoin", plan.FnArrayDistinct: "mvdedup",
	plan.FnArraySort: "mvsort", plan.FnArrayConcat: "mvappend",
	plan.FnSin: "sin", plan.FnCos: "cos", plan.FnTan: "tan", plan.FnAsin: "asin", plan.FnAcos: "acos",
	plan.FnAtan: "atan", plan.FnAtan2: "atan2", plan.FnPi: "pi",
	plan.FnBitAnd: "bit_and", plan.FnBitOr: "bit_or", plan.FnBitXor: "bit_xor", plan.FnBitNot: "bit_not",
	plan.FnShiftLeft: "bit_shift_left", plan.FnShiftRight: "bit_shift_right",
	plan.FnMD5: "md5", plan.FnSHA1: "sha1", plan.FnSHA256: "sha256", plan.FnSHA512: "sha512",
}

// timeParts are the functions SPL says with a strftime format.
var timeParts = map[string]string{
	plan.FnHourOfDay: "%H", plan.FnDayOfWeek: "%w", plan.FnDayOfMonth: "%d", plan.FnMonthOfYear: "%m", plan.FnYearOf: "%Y",
}

var unitSeconds = map[string]int{"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800}

var timeDiffSeconds = map[string]int{"second": 1, "minute": 60, "hour": 3600, "day": 86400}

var privateNetworks = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8"}

// seconds converts a duration literal to whole seconds.
func seconds(e plan.Expr) (int, bool) {
	l, ok := e.(*plan.Lit)
	if !ok || l.Kind != plan.Duration || !relativeUnit.MatchString(l.Text) {
		return 0, false
	}
	n, err := strconv.Atoi(l.Text[:len(l.Text)-1])
	return n * unitSeconds[l.Text[len(l.Text)-1:]], err == nil && n > 0
}

// secondsWritten is the number of seconds a written timespan stands for. It is
// a number a span of zero has too, though it is the size of no bucket.
func secondsWritten(e plan.Expr) (int, bool) {
	if n, ok := seconds(e); ok {
		return n, true
	}
	l, ok := e.(*plan.Lit)
	return 0, ok && l.Kind == plan.Duration && relativeUnit.MatchString(l.Text) && strings.Trim(l.Text[:len(l.Text)-1], "0") == ""
}

// zero reports a number literal that is zero.
func zero(l *plan.Lit) bool {
	n, err := strconv.ParseFloat(l.Text, 64)
	return (l.Kind == plan.Int || l.Kind == plan.Float) && err == nil && n == 0
}

// args writes the arguments of a call.
func (p *printer) args(items []plan.Expr) ([]string, *emit.Cannot) {
	out := make([]string, len(items))
	for i, item := range items {
		v, no := p.value(item)
		if no != nil {
			return nil, no
		}
		out[i] = v.text
	}
	return out, nil
}

func (p *printer) call(c *plan.Call) (piece, *emit.Cannot) {
	no := func(reason plan.Reason) (piece, *emit.Cannot) {
		name := c.Native
		if name == "" {
			name = c.Fn
		}
		return piece{}, emit.No(reason, "fn:"+strings.ToLower(name))
	}
	form := func(name string, items ...plan.Expr) (piece, *emit.Cannot) {
		args, cannot := p.args(items)
		return atomic(name + "(" + strings.Join(args, ", ") + ")"), cannot
	}
	text := func(s string) *plan.Lit { return plan.Str(s) }
	whole := func(n string) *plan.Lit { return &plan.Lit{Kind: plan.Int, Text: n} }
	natural := func(i int) (int, bool) {
		n, ok := intValue(c.Args[i])
		return n, ok && n >= 0
	}
	if out, ok, cannot := p.canonical(c); ok {
		return out, cannot
	}
	if c.Fn == plan.FnToString {
		if out, written, cannot := p.stringMember(c); written {
			return out, cannot
		}
	}
	switch c.Fn {
	case "":
		if c.Lang == plan.KQL {
			if out, ok, cannot := p.kqlNative(c); ok {
				return out, cannot
			}
			if out, ok, cannot := p.kqlCall(c); ok {
				return out, cannot
			}
		}
		if c.Lang != plan.SPL {
			return no(plan.NotMapped)
		}
		return form(c.Native, c.Args...)
	case plan.FnToTime:
		// The event time is a time already.
		if len(c.Args) == 1 {
			if _, ok := c.Args[0].(*plan.EventTime); ok {
				return p.value(c.Args[0])
			}
			// Kusto parses a written date by its known format. An SPL-origin
			// ISO-or-number call keeps its numeric fallback instead: "2024"
			// means epoch seconds there, not the first day of that year.
			if lit, known := literalTime(c); known {
				return p.literal(lit)
			}
			out, no := p.textTime(c.Args[0])
			if no == nil && c.Lang != plan.SPL {
				p.note(c.Span, "time-format", "Text is read as an ISO 8601 time (date, T, time, zone); another form gives nothing.")
			}
			return out, no
		}
	case plan.FnExtract:
		if len(c.Args) == 3 {
			pattern, lit := c.Args[1].(*plan.Lit)
			group, ok := natural(2)
			if lit && pattern.Kind == plan.String && ok && group <= 9 {
				if out, written, cannot := p.captured(c.Args[0], pattern.Text, group); written {
					return out, cannot
				}
			}
		}
	case plan.FnBag:
		if out, written, cannot := p.object(c); written {
			return out, cannot
		}
	case plan.FnParseJSON:
		// SPL holds JSON as the text it is; spath reads its members.
		if len(c.Args) == 1 {
			p.json(c.Span)
			return p.value(c.Args[0])
		}
	case plan.FnIf:
		if len(c.Args) == 3 {
			cond, cannot := p.condition(c.Args[0])
			if cannot != nil {
				return piece{}, cannot
			}
			rest, cannot := p.args(c.Args[1:])
			return atomic("if(" + cond + ", " + strings.Join(rest, ", ") + ")"), cannot
		}
	case plan.FnCase:
		if len(c.Args)%2 == 1 {
			var parts []string
			for i := 0; i+1 < len(c.Args); i += 2 {
				cond, cannot := p.condition(c.Args[i])
				if cannot != nil {
					return piece{}, cannot
				}
				v, cannot := p.value(c.Args[i+1])
				if cannot != nil {
					return piece{}, cannot
				}
				parts = append(parts, cond, v.text)
			}
			last := c.Args[len(c.Args)-1]
			if l, ok := last.(*plan.Lit); !ok || l.Kind != plan.Null {
				v, cannot := p.value(last)
				if cannot != nil {
					return piece{}, cannot
				}
				parts = append(parts, "true()", v.text)
			}
			return atomic("case(" + strings.Join(parts, ", ") + ")"), nil
		}
	case plan.FnConcat:
		// One piece alone is the piece as text.
		if len(c.Args) == 1 && !isString(c.Args[0]) {
			return form("tostring", c.Args[0])
		}
		var parts []string
		for _, a := range c.Args {
			v, cannot := p.value(a)
			if cannot != nil {
				return piece{}, cannot
			}
			if isConcat(a) {
				// Joining is associative.
				parts = append(parts, v.text)
				continue
			}
			parts = append(parts, v.at(bindProduct))
		}
		return piece{text: strings.Join(parts, " . "), bind: bindSum}, nil
	case plan.FnSubstr:
		if len(c.Args) >= 2 {
			if start, ok := natural(1); ok {
				args := append([]plan.Expr{c.Args[0], whole(itoa(start + 1))}, c.Args[2:]...)
				return form("substr", args...)
			}
		}
	case plan.FnReplace:
		if len(c.Args) == 3 {
			old, a := c.Args[1].(*plan.Lit)
			new, b := c.Args[2].(*plan.Lit)
			if a && b {
				return form("replace", c.Args[0], text(regexp.QuoteMeta(old.Text)), text(strings.ReplaceAll(new.Text, `\`, `\\`)))
			}
		}
	case plan.FnToInt:
		if len(c.Args) == 1 {
			// Rounding toward zero drops the fraction, as the conversion does.
			v, cannot := p.value(c.Args[0])
			number := "tonumber(" + v.text + ")"
			return atomic("if(" + number + "<0, ceiling(" + number + "), floor(" + number + "))"), cannot
		}
	case plan.FnLog2:
		if len(c.Args) == 1 {
			return form("log", c.Args[0], whole("2"))
		}
	case plan.FnRand:
		// random() is a whole number from 0 to 2^31-1.
		if len(c.Args) == 0 {
			return piece{text: "random() / " + randomRange, bind: bindProduct}, nil
		}
	case plan.FnToSpan:
		// A timespan is its number of seconds, which a written one and a
		// difference of times already are.
		if len(c.Args) == 1 {
			_, written := secondsWritten(c.Args[0])
			a, arith := c.Args[0].(*plan.Arith)
			if written || arith && a.Op == "-" && p.subtracted(a) {
				return p.value(c.Args[0])
			}
		}
	case plan.FnAgo:
		if spec, ok := relative(c); ok {
			return atomic(`relative_time(now(), "` + spec + `")`), nil
		}
		// A span that a value holds is its number of seconds.
		if len(c.Args) == 1 {
			if l, ok := c.Args[0].(*plan.Lit); !ok || l.Kind != plan.Duration {
				return p.value(&plan.Arith{Span: c.Span, Op: "-", L: &plan.Call{Span: c.Span, Fn: plan.FnNow}, R: c.Args[0]})
			}
		}
	case plan.FnStartOfDay, plan.FnStartOfHour, plan.FnStartOfWeek, plan.FnStartOfMon, plan.FnStartOfYear:
		if len(c.Args) == 1 {
			return form("relative_time", c.Args[0], text("@"+snapUnits[c.Fn]))
		}
	case plan.FnHourOfDay, plan.FnDayOfWeek, plan.FnDayOfMonth, plan.FnMonthOfYear, plan.FnYearOf:
		if len(c.Args) == 1 {
			v, cannot := form("strftime", c.Args[0], text(timeParts[c.Fn]))
			return atomic("tonumber(" + v.text + ")"), cannot
		}
	case plan.FnUnixTime, plan.FnFromUnix:
		// A time is a number of seconds since 1970 in SPL.
		if len(c.Args) == 1 {
			return p.value(c.Args[0])
		}
	case plan.FnTimeDiff:
		if len(c.Args) == 3 {
			if unit, ok := c.Args[0].(*plan.Lit); ok && timeDiffSeconds[unit.Text] > 0 {
				later, earlier := c.Args[1], c.Args[2]
				size := whole(itoa(timeDiffSeconds[unit.Text]))
				units := func(from, to plan.Expr) plan.Expr {
					return call(plan.FnFloor, "floor", c.Span, &plan.Arith{Op: "/", L: &plan.Arith{Op: "-", L: from, R: to}, R: size})
				}
				p.note(c.Span, "function-nuance", "The difference counts complete units, not crossed unit boundaries.")
				// Whole units are counted toward zero in both directions.
				return p.value(call(plan.FnIf, "if", c.Span, &plan.Cmp{Op: plan.Lt, L: later, R: earlier},
					&plan.Neg{X: units(earlier, later)}, units(later, earlier)))
			}
		}
	case plan.FnBin:
		if spec, ok := relative(c); ok {
			return atomic(`relative_time(now(), "` + spec + `")`), nil
		}
		if len(c.Args) == 2 {
			size := c.Args[1]
			// Zero is no bin size.
			if l, ok := size.(*plan.Lit); ok && zero(l) {
				return no(plan.NotMapped)
			}
			if n, ok := seconds(size); ok {
				size = whole(itoa(n))
			}
			if l, ok := size.(*plan.Lit); ok && number(l) {
				down := call(plan.FnFloor, "floor", c.Span, &plan.Arith{Op: "/", L: c.Args[0], R: l})
				return p.value(&plan.Arith{Op: "*", L: down, R: l})
			}
		}
	case plan.FnArraySlice:
		if len(c.Args) == 3 {
			_, a := natural(1)
			_, b := natural(2)
			if a && b {
				return form("mvindex", c.Args...)
			}
		}
	case plan.FnArrayHas, plan.FnArrayIndexOf:
		if len(c.Args) == 2 {
			if l, ok := c.Args[1].(*plan.Lit); ok {
				v, cannot := form("mvfind", c.Args[0], text("^"+regexp.QuoteMeta(l.Text)+"$"))
				if c.Fn == plan.FnArrayHas {
					return atomic("isnotnull(" + v.text + ")"), cannot
				}
				return atomic("coalesce(" + v.text + ", -1)"), cannot
			}
		}
	case plan.FnIsIPv4:
		if len(c.Args) == 1 {
			return form("cidrmatch", text("0.0.0.0/0"), c.Args[0])
		}
	case plan.FnIsPrivateIP:
		if len(c.Args) == 1 {
			return p.networks(privateNetworks, c.Args[0])
		}
	case plan.FnReverse, plan.FnRepeat, plan.FnBase64Decode, plan.FnBase64Encode:
		// SPL has no eval function for these.
		return no(plan.NoEquivalent)
	default:
		if name := spelled[c.Fn]; name != "" {
			if c.Fn == plan.FnArraySort {
				p.note(c.Span, "function-nuance", "mvsort orders the values as text.")
			}
			if strings.HasPrefix(name, "bit_") {
				p.note(c.Span, "function-nuance", bitNuance)
			}
			return form(name, c.Args...)
		}
	}
	return no(plan.NotMapped)
}

// isConcat reports an expression that is written as a chain of . itself.
func isConcat(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Call:
		return x.Fn == plan.FnConcat
	case *plan.Arith:
		return x.Op == "+" && (isString(x.L) || isString(x.R) || isConcat(x.L) || isConcat(x.R))
	}
	return false
}

// json says once per place that SPL reads JSON from text.
func (p *printer) json(span plan.Span) {
	if p.foreign() {
		p.note(span, "function-nuance", "SPL keeps JSON as text; json_extract reads its members.")
	}
}

// kqlDiffUnits are the units of datetime_diff that count fixed lengths.
var kqlDiffUnits = map[string]int{"second": 1, "minute": 60, "hour": 3600, "day": 86400}

// kqlPrivateNetworks are the ranges ipv4_is_private knows.
var kqlPrivateNetworks = privateNetworks[:3]

// kqlCall writes the KQL functions that have no canonical name. ok is false
// when the function is not one of them.
func (p *printer) kqlCall(c *plan.Call) (piece, bool, *emit.Cannot) {
	switch strings.ToLower(c.Native) {
	case "substring":
		// A start counted from the end of the text is the same in substr.
		if len(c.Args) < 2 || len(c.Args) > 3 {
			break
		}
		if start, ok := intValue(c.Args[1]); !ok || start >= 0 {
			break
		}
		items, no := p.args(c.Args)
		if no != nil {
			return piece{}, true, no
		}
		return atomic("substr(" + strings.Join(items, ", ") + ")"), true, nil
	case "datetime_diff":
		if len(c.Args) != 3 {
			break
		}
		unit, ok := c.Args[0].(*plan.Lit)
		if ok && strings.EqualFold(unit.Text, "millisecond") {
			items, no := p.args(c.Args[1:])
			if no != nil {
				return piece{}, true, no
			}
			return piece{text: "floor(" + items[0] + " * 1000) - floor(" + items[1] + " * 1000)", bind: bindSum}, true, nil
		}
		if !ok || kqlDiffUnits[strings.ToLower(unit.Text)] == 0 {
			break
		}
		// It counts the unit boundaries between the two times.
		size := itoa(kqlDiffUnits[strings.ToLower(unit.Text)])
		a, no := p.value(c.Args[1])
		if no != nil {
			return piece{}, true, no
		}
		b, no := p.value(c.Args[2])
		if size == "1" {
			return piece{text: "floor(" + a.text + ") - floor(" + b.text + ")", bind: bindSum}, true, no
		}
		return piece{text: "floor(" + a.at(bindProduct) + " / " + size + ") - floor(" + b.at(bindProduct) + " / " + size + ")", bind: bindSum}, true, no
	case "column_ifexists":
		if len(c.Args) != 2 {
			break
		}
		name, ok := c.Args[0].(*plan.Lit)
		if !ok || name.Kind != plan.String {
			break
		}
		out, no := p.value(&plan.Call{Span: c.Span, Fn: plan.FnCoalesce, Args: []plan.Expr{&plan.Field{Span: c.Span, Name: name.Text}, c.Args[1]}})
		p.note(c.Span, "function-nuance", "The default also replaces an empty value of a column that exists.")
		return out, true, no
	case "parse_xml":
		if len(c.Args) == 1 {
			p.note(c.Span, "function-nuance", "SPL keeps XML as text; spath reads its members.")
			out, no := p.value(c.Args[0])
			return out, true, no
		}
	case "ipv4_is_private":
		if len(c.Args) == 1 {
			out, no := p.networks(kqlPrivateNetworks, c.Args[0])
			return out, true, no
		}
	}
	return piece{}, false, nil
}

// networks writes a test for an address in one of the networks.
func (p *printer) networks(networks []string, address plan.Expr) (piece, *emit.Cannot) {
	v, no := p.value(address)
	parts := make([]string, len(networks))
	for i, n := range networks {
		parts[i] = "cidrmatch(" + quote(n) + ", " + v.text + ")"
	}
	return alternatives(parts), no
}

const bitNuance = "The bit functions of eval need a current Splunk version."
