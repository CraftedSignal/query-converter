package plan

import (
	"errors"
	"math"
)

// NativeCost is the cumulative finalization budget. Nodes count expression
// records constructed or copied, Slots count logical list/map/container
// positions materialized, Work counts bounded visits plus examined string
// bytes, Bytes counts newly produced text, and Depth is a peak.
type NativeCost struct {
	Nodes, Slots, Bytes, Work, Depth int
}

// NativeGate is the per-read admission and cancellation boundary.
type NativeGate interface {
	Reserve(NativeCost) error
	Check() error
}

var errInvalidNativeFinish = errors.New("invalid native finish gate")

func satAdd(a, b int) int {
	if a < 0 || b < 0 || a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func satMul(a, b int) int {
	if a < 0 || b < 0 || (a != 0 && b > math.MaxInt/a) {
		return math.MaxInt
	}
	return a * b
}

type finishAbort struct{ err error }

type finishMeter struct {
	gate  NativeGate
	abort *finishAbort
	depth int
}

func newFinishMeter(g NativeGate) *finishMeter {
	return &finishMeter{gate: g, abort: &finishAbort{}}
}

func (m *finishMeter) reserve(c NativeCost) {
	if m == nil {
		return
	}
	if c.Nodes < 0 || c.Slots < 0 || c.Bytes < 0 || c.Work < 0 || c.Depth < 0 {
		m.abort.err = errInvalidNativeFinish
		panic(m.abort)
	}
	if err := m.gate.Reserve(c); err != nil {
		m.abort.err = err
		panic(m.abort)
	}
}

func (m *finishMeter) visit(n int) {
	if m == nil {
		return
	}
	if n < 0 || n == math.MaxInt {
		m.abort.err = errInvalidNativeFinish
		panic(m.abort)
	}
	if err := m.gate.Check(); err != nil {
		m.abort.err = err
		panic(m.abort)
	}
	m.reserve(NativeCost{Work: n})
}

func (m *finishMeter) enter() func() {
	if m == nil {
		return func() {}
	}
	m.depth++
	m.reserve(NativeCost{Depth: m.depth})
	return func() { m.depth-- }
}

func finishNative(q *Query, g NativeGate, timeNames ...string) (out *Query, err error) {
	if q == nil {
		return nil, nil
	}
	if g == nil {
		return nil, errInvalidNativeFinish
	}
	m := newFinishMeter(g)
	defer func() {
		if recovered := recover(); recovered != nil {
			if recovered == m.abort {
				out, err = nil, m.abort.err
				return
			}
			panic(recovered)
		}
	}()
	checks := &finishChecks{meter: m}
	return finish(q, checks, timeNames...)
}

// FinishNative finishes a native-bearing query under the same cumulative
// per-read gate used while lowering. On refusal it returns no query; callers
// must discard q because earlier private mutations may have occurred.
func FinishNative(q *Query, g NativeGate, timeNames ...string) (*Query, error) {
	return finishNative(q, g, timeNames...)
}
