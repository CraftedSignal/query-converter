package fql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// splitWindows takes the time windows off a condition: they are written as
// timerange pipes. rest is nil when nothing else remains.
func splitWindows(cond plan.Expr) (rest plan.Expr, pipes []string) {
	items := []plan.Expr{cond}
	if and, ok := cond.(*plan.And); ok {
		items = and.Items
	}
	var others []plan.Expr
	seen := map[string]bool{}
	for _, item := range items {
		duration, ok := windowOf(item)
		if !ok {
			others = append(others, item)
		} else if !seen[duration] {
			seen[duration] = true
			pipes = append(pipes, "timerange("+duration+")")
		}
	}
	return plan.AndOf(others...), pipes
}

// windowOf reads "event time >= ago(d)", with the boundary in or out.
func windowOf(e plan.Expr) (string, bool) {
	cmp, ok := e.(*plan.Cmp)
	if !ok || cmp.Op != plan.Ge && cmp.Op != plan.Gt {
		return "", false
	}
	if _, ok := cmp.L.(*plan.EventTime); !ok {
		return "", false
	}
	duration, ok := agoOf(cmp.R)
	return duration, ok && window.MatchString(duration)
}

// agoOf returns d of ago(d).
func agoOf(e plan.Expr) (string, bool) {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != plan.FnAgo || len(call.Args) != 1 {
		return "", false
	}
	lit, ok := call.Args[0].(*plan.Lit)
	if !ok || lit.Kind != plan.Duration {
		return "", false
	}
	return lit.Text, true
}

func writeSort(span plan.Span, keys []plan.SortKey, own bool, w *emit.Writer) (string, *emit.Cannot) {
	if len(keys) == 0 {
		return "", emit.No(plan.NotMapped, "sort")
	}
	parts := make([]string, len(keys))
	unplaced := false
	for i, key := range keys {
		field, ok := key.Value.(*plan.Field)
		if t, isTime := key.Value.(*plan.EventTime); isTime {
			w.Note(t.Span, "assumed-definition", "%s", timeNote)
			field, ok = &plan.Field{Name: eventTime}, true
		}
		if !ok {
			return "", emit.No(plan.NoEquivalent, "sort-expression")
		}
		if field.Name == plan.TimeName {
			w.Note(field.Span, "assumed-definition", "%s", timeNote)
			field = &plan.Field{Name: eventTime}
		}
		part := field.Name + ".asc"
		if key.Desc {
			part = field.Name + ".desc"
		}
		if read := sortKeys(part); len(read) != 1 || read[0].Value.(*plan.Field).Name != field.Name {
			return "", emit.No(plan.NoEquivalent, "field-name")
		}
		parts[i] = part
		unplaced = unplaced || key.Nulls != plan.NullsDefault
	}
	if unplaced && !own {
		w.Note(span, "missing-values", "FQL does not say where records without the sort property go.")
	}
	return "sort(" + strings.Join(parts, ",") + ")", nil
}

func writeLimit(n string) (string, *emit.Cannot) {
	if !rowCount.MatchString(n) {
		return "", emit.No(plan.NotMapped, "limit")
	}
	return "limit(" + n + ")", nil
}
