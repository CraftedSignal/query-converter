package kql

import (
	"context"
	"errors"
	"math"

	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	nativeNodeLimit = 4096
	nativeSlotLimit = 4 * nativeNodeLimit
	nativeWorkLimit = 64 * nativeNodeLimit
)

var errNativeResource = errors.New("native scalar resource limit")
var errNativeStrictRefusal = errors.New("native scalar invocation refused")
var errNativeInvalidSource = errors.New("native semantic source invalidity")
var errNativeLocalArity = errors.New("native local scalar function arity mismatch")

type nativeLimits struct {
	Nodes, Slots, Bytes, Work, Depth int
}

type nativeBudget struct {
	ctx          context.Context
	limit        nativeLimits
	used         plan.NativeCost
	closed       plan.NativeCost
	rejected     plan.NativeCost
	failurePhase string
}

func newNativeBudget(ctx context.Context, limits nativeLimits) *nativeBudget {
	if ctx == nil {
		ctx = context.Background()
	}
	return &nativeBudget{ctx: ctx, limit: limits}
}

func (b *nativeBudget) Check() error {
	if b == nil || b.ctx == nil {
		return errNativeResource
	}
	if err := b.ctx.Err(); err != nil {
		b.failurePhase = "context-check"
		return errNativeResource
	}
	return nil
}

func (b *nativeBudget) Reserve(cost plan.NativeCost) error {
	if err := b.Check(); err != nil {
		return err
	}
	if b.limit.Nodes < 0 || b.limit.Slots < 0 || b.limit.Bytes < 0 || b.limit.Work < 0 || b.limit.Depth < 0 ||
		cost.Nodes < 0 || cost.Slots < 0 || cost.Bytes < 0 || cost.Work < 0 || cost.Depth < 0 {
		b.failurePhase, b.rejected = "invalid-reservation", cost
		return errNativeResource
	}
	nodes, ok1 := addWithin(b.used.Nodes, cost.Nodes, b.limit.Nodes)
	slots, ok2 := addWithin(b.used.Slots, cost.Slots, b.limit.Slots)
	bytes, ok3 := addWithin(b.used.Bytes, cost.Bytes, b.limit.Bytes)
	work, ok4 := addWithin(b.used.Work, cost.Work, b.limit.Work)
	depth := max(b.used.Depth, cost.Depth)
	if !ok1 || !ok2 || !ok3 || !ok4 || depth > b.limit.Depth {
		b.failurePhase, b.rejected = "reservation", cost
		return errNativeResource
	}
	b.used = plan.NativeCost{Nodes: nodes, Slots: slots, Bytes: bytes, Work: work, Depth: depth}
	return nil
}

func addWithin(current, delta, limit int) (int, bool) {
	if current < 0 || delta < 0 || current > limit || delta > limit-current || current > math.MaxInt-delta {
		return 0, false
	}
	return current + delta, true
}
