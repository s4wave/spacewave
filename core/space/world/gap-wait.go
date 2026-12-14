package space_world

import (
	"context"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
)

// gapFetch is replay's background fetch of the block an operation stopped
// at. The body driver's goroutine owns the Adapter's gapFetch field.
type gapFetch struct {
	// ref is the block replay stopped at.
	ref *block.BlockRef
	// cancel ends the fetch.
	cancel context.CancelFunc
	// done is closed once the fetch returned, with or without the block.
	done chan struct{}
}

// waitForGap returns the wait of replay at an operation whose apply stopped
// at a block or plugin this device could not reach. Replay reads without
// waiting, so a World write never waits on a peer for a block. When err names
// the block in a *block.UnavailableError, a waiting read fetches it in the
// background, and the wait's Wake closes once that read returns, so the driver
// steps again when the block arrives without a timer. A gap with no named
// block, or a second stop at a block whose fetch already returned, steps again
// after the driver's backoff, so a block no member can serve does not spin
// the driver.
func (a *Adapter) waitForGap(err error) *sobject.BodyWait {
	// Leave a gap that names no block to the driver's backoff.
	gap := &sobject.SOReplayWait{State: &sobject.SOReplayWait_Gap{Gap: &sobject.SOReplayWaitGap{}}}
	wait := &sobject.BodyWait{Wait: gap, Err: err}
	ref := block.UnavailableRef(err)
	if ref == nil || a.runCtx == nil {
		a.endGapFetch()
		return wait
	}

	// Keep waiting on a running fetch of the same block, and back off once
	// its fetch returned without replay getting past it.
	if f := a.gapFetch; f != nil && f.ref.EqualsRef(ref) {
		select {
		case <-f.done:
			a.endGapFetch()
			return wait
		default:
			wait.Wake = f.done
			return wait
		}
	}

	// Start a waiting read of the block replay stopped at.
	a.endGapFetch()
	ctx, cancel := context.WithCancel(a.runCtx)
	f := &gapFetch{ref: ref.Clone(), cancel: cancel, done: make(chan struct{})}
	a.gapFetch = f
	a.le.WithField("ref", ref.MarshalString()).WithError(err).Debug("replay waits for a block")
	go f.fetch(block.WithWaitingRead(ctx), a.so.GetBlockStore())
	wait.Wake = f.done
	return wait
}

// fetch reads the block with a waiting read, then wakes the driver.
func (f *gapFetch) fetch(ctx context.Context, store block.StoreOps) {
	defer close(f.done)
	_, _, _ = store.GetBlock(ctx, f.ref)
}

// endGapFetch ends replay's fetch of a block, if any.
func (a *Adapter) endGapFetch() {
	if a.gapFetch == nil {
		return
	}
	a.gapFetch.cancel()
	a.gapFetch = nil
}
