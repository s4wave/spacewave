package space_world

import (
	"context"
	"errors"

	"github.com/s4wave/spacewave/db/block"
)

// fetchRefused copies into the store the blocks that made it refuse the
// payloads of a local write with block.ErrRootNotHeld, from the sources the
// store reads, such as a peer.
//
// Replay applies another device's operation without reading every block the
// operation names, such as an input a Task only references. This device then
// holds the object without that block, and each local write of the object names
// the block again and is refused. The write stays refused. The caller's next
// try succeeds once the copy ended and a held block still names the copied one.
//
// Invariants:
//
//  1. The copy relaxes no check. The next try must pass the same held check,
//     and a block nothing names is unheld again once the copy ends, so the
//     collector frees it.
//  2. block.StageCopy stores each block after every block under it, and a
//     block no source serves ends the copy. So the copy stores no block that
//     names an absent one, and adds nothing to the collector's settle front.
//  3. The copy runs beside the writers, never in the refused write's turn, so
//     no writer waits for a peer. Execute ends it and waits for it.
//
// Cost: nothing for a write that is not refused. A refused one walks its kept
// payload blocks once and makes one read of the held state. One copy runs at a
// time, and a write refused meanwhile leaves its blocks to its next try.
func (a *Adapter) fetchRefused(payloads []*block.BlockRef) {
	// Run one copy at a time, for as long as Execute runs.
	if !a.fetching.CompareAndSwap(false, true) {
		return
	}
	done, ok := a.startBackground()
	if !ok {
		a.fetching.Store(false)
		return
	}

	// Find the blocks before the refused write's pages leave memory.
	need := a.payloadBoundary(payloads)

	// Copy beside the writers, until the copy or Execute ends.
	go func() {
		// Let the next refusal copy before Execute stops waiting.
		defer done()
		defer a.fetching.Store(false)
		ctx, cancel := a.backgroundContext(context.Background())
		defer cancel()
		if err := a.copyUnheld(block.WithBackground(ctx), need); err != nil && ctx.Err() == nil {
			a.le.WithError(err).Debug("blocks a refused write names were not fetched")
		}
	}()
}

// payloadBoundary returns the blocks the trees under payloads reach outside
// the kept pages, which a move that holds payloads requires held.
func (a *Adapter) payloadBoundary(payloads []*block.BlockRef) []*block.BlockRef {
	// Walk the kept trees from the payloads.
	var out []*block.BlockRef
	walk := dedupRefs(payloads)
	seen := make(map[block.RefKey]struct{}, len(walk))
	for len(walk) != 0 {
		// Visit each block once.
		next := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		if _, ok := seen[next.Key()]; ok || next.GetEmpty() {
			continue
		}
		seen[next.Key()] = struct{}{}

		// Descend through a kept block and stop at any other.
		if kept, ok := a.pages.Unflushed(next); ok {
			walk = append(walk, kept.Refs...)
		} else {
			out = append(out, next)
		}
	}
	return out
}

// copyUnheld copies the tree under each of refs that the store does not hold
// into the store. It copies nothing when the store cannot tell.
func (a *Adapter) copyUnheld(ctx context.Context, refs []*block.BlockRef) error {
	// Leave out the blocks the store holds.
	held, err := block.HeldRoots(ctx, a.pages, refs)
	if errors.Is(err, block.ErrHeldUnknown) {
		return nil
	}
	if err != nil {
		return err
	}

	// Copy each other tree whole under one stage.
	c, err := block.OpenStageCopy(ctx, a.so.GetBlockStore(), false)
	if err != nil {
		return err
	}
	defer c.Release()
	var errs []error
	for i, ref := range refs {
		if !held[i] {
			errs = append(errs, c.Copy(ctx, a.pages, ref, block.GraphCopyOptions{}))
		}
	}
	return errors.Join(append(errs, c.Flush(ctx))...)
}
