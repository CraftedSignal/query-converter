package converter

import "strconv"

// A limit needs an ordering contract only if it can choose between input rows.
// Track a conservative upper bound while walking the already owned stages once;
// this proof neither reorders stages nor inspects runtime data or sort values.
type rowSelectionBound struct {
	maximum uint64
	known   bool
}

func (b rowSelectionBound) needsOrder(count string) bool {
	n, err := strconv.ParseUint(count, 10, 64)
	return err != nil || n != 0 && (!b.known || b.maximum > n)
}

func (b *rowSelectionBound) observe(stage queryStage) {
	switch stage.kind {
	case "limit":
		n, err := strconv.ParseUint(stage.count, 10, 64)
		if err != nil {
			b.known = false
		} else if !b.known || n < b.maximum {
			b.maximum, b.known = n, true
		}
	case "aggregate":
		if len(stage.fields) == 0 {
			b.maximum, b.known = 1, true
		}
	case "filter", "sort", "project", "drop", "assign", "rename":
		// These stages cannot increase the row count. A grouped aggregate also
		// cannot increase it, including on an empty input.
	default:
		// UNION/append and joins require a separate combined cardinality proof.
		// Forget the bound rather than carrying a left-input fact through them.
		b.known = false
	}
}
