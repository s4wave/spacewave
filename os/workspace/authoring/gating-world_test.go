package os_workspace_authoring_test

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// gatingWorldState wraps world.WorldState to pause inside ApplyWorldOp so tests
// can deterministically interleave successor drafts, re-imports, or competitor
// writes while SaveDraft is in flight.
type gatingWorldState struct {
	// WorldState embeds the real in-memory WorldState.
	world.WorldState
	// once fires entered once when ApplyWorldOp begins.
	once sync.Once
	// entered closes when ApplyWorldOp starts.
	entered chan struct{}
	// release unblocks ApplyWorldOp when closed.
	release chan struct{}
	// afterApply optionally runs immediately after the wrapped ApplyWorldOp succeeds.
	afterApply func(ctx context.Context)
}

// ApplyWorldOp pauses on release before delegating to the embedded WorldState.
func (g *gatingWorldState) ApplyWorldOp(
	ctx context.Context,
	op world.Operation,
	sender peer.ID,
) (uint64, bool, error) {
	// Signal entry and wait for test coordination to release the write.
	g.once.Do(func() { close(g.entered) })
	<-g.release
	rev, sysErr, err := g.WorldState.ApplyWorldOp(ctx, op, sender)
	if err == nil && g.afterApply != nil {
		g.afterApply(ctx)
	}
	return rev, sysErr, err
}

// _ is a type assertion.
var _ world.WorldState = (*gatingWorldState)(nil)
