package spl

import (
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var (
	absoluteTime = regexp.MustCompile(`^([0-9]{1,2})/([0-9]{1,2})/([0-9]{4}):([0-9]{2}):([0-9]{2}):([0-9]{2})$`)
	isoTime      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9:.]+(Z|[+-][0-9:]+)?)?$`)
	relativePart = regexp.MustCompile(`^(?:([+-])([0-9]*)([a-z]+)|@([a-z]+[0-7]?))`)
)

var timeUnits = map[string]string{
	"s": "s", "sec": "s", "secs": "s", "second": "s", "seconds": "s",
	"m": "m", "min": "m", "mins": "m", "minute": "m", "minutes": "m",
	"h": "h", "hr": "h", "hrs": "h", "hour": "h", "hours": "h",
	"d": "d", "day": "d", "days": "d",
	"w": "w", "week": "w", "weeks": "w",
}

var snapFunctions = map[string]string{
	"h": plan.FnStartOfHour, "d": plan.FnStartOfDay, "w": plan.FnStartOfWeek, "w0": plan.FnStartOfWeek,
	"w7": plan.FnStartOfWeek, "mon": plan.FnStartOfMon, "y": plan.FnStartOfYear,
}

func call(fn, native string, span plan.Span, args ...plan.Expr) *plan.Call {
	return &plan.Call{Span: span, Fn: fn, Native: native, Lang: plan.SPL, Args: args}
}

func duration(text string, span plan.Span) *plan.Lit {
	return &plan.Lit{Span: span, Kind: plan.Duration, Text: text}
}

// relativeTime applies a relative time string such as -7d@d to base.
func relativeTime(spec string, base plan.Expr, span plan.Span) (plan.Expr, bool) {
	if spec == "" {
		return nil, false
	}
	out := base
	for spec != "" {
		m := relativePart.FindStringSubmatch(spec)
		if m == nil {
			return nil, false
		}
		spec = spec[len(m[0]):]
		if m[4] != "" {
			if fn := snapFunctions[m[4]]; fn != "" {
				out = call(fn, "relative_time", span, out)
			} else if u := timeUnits[m[4]]; u == "s" || u == "m" {
				out = call(plan.FnBin, "relative_time", span, out, duration("1"+u, span))
			} else if u == "h" || u == "d" || u == "w" {
				out = call(snapFunctions[u], "relative_time", span, out)
			} else {
				return nil, false
			}
			continue
		}
		unit := timeUnits[m[3]]
		if unit == "" {
			return nil, false
		}
		n := m[2]
		if n == "" {
			n = "1"
		}
		d := duration(n+unit, span)
		if c, ok := out.(*plan.Call); ok && c.Fn == plan.FnNow && m[1] == "-" {
			out = call(plan.FnAgo, "relative_time", span, d)
		} else {
			out = &plan.Arith{Span: span, Op: m[1], L: out, R: d}
		}
	}
	return out, true
}

// timeValue reads the value of earliest= and latest=.
func timeValue(s string, span plan.Span) (plan.Expr, bool) {
	now := call(plan.FnNow, "now", span)
	switch {
	case strings.EqualFold(s, "now"):
		return now, true
	case intText.MatchString(s) && !strings.HasPrefix(s, "-"):
		return call(plan.FnFromUnix, "earliest", span, &plan.Lit{Span: span, Kind: plan.Int, Text: s}), true
	case isoTime.MatchString(s):
		return &plan.Lit{Span: span, Kind: plan.Time, Text: s}, true
	}
	if m := absoluteTime.FindStringSubmatch(s); m != nil {
		pad := func(v string) string { return strings.Repeat("0", 2-len(v)) + v }
		return &plan.Lit{Span: span, Kind: plan.Time, Text: m[3] + "-" + pad(m[1]) + "-" + pad(m[2]) + "T" + m[4] + ":" + m[5] + ":" + m[6]}, true
	}
	return relativeTime(s, now, span)
}

const timeField = "_time"
