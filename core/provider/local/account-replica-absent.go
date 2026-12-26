package provider_local

import (
	"context"
	"errors"
	"sync"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/block"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
)

// knownAbsent is the set of World blocks the replica copy found that no source
// serves, carried from one head to the next so each walk records them as holes
// again without asking the peers for each.
//
// Invariant: a ref is in the set only if a read through every tier, peers
// included, found it absent after the last peer session start and under the
// current authority config. A peer read that stalled (errPeerStalled) found
// nothing: the peer may hold the block on a link that dropped with its session
// left open, so a stalled ref never enters the set and is read again on a
// backoff (waitWorldHoles). Only a new peer session or a config change can make
// such a block servable, and each one resets the set, advancing its
// generation. A walk or probe adds refs only under the generation it started
// in, so a ref read before a reset never survives the reset. A local write of
// the same block is not watched: the next reset reads the block again.
//
// The set is an optimization for reads only. It never causes a write, a
// delete, or a decision that a block is gone for good: a ref in the set is
// still reported as a hole on every walk, and is read again after the next
// reset. The ref is retried, never abandoned.
type knownAbsent struct {
	// bcast guards the fields below and wakes waitReset.
	bcast broadcast.Broadcast
	// gen counts the resets.
	gen uint64
	// refs holds the absent refs by their marshaled key.
	refs map[string]struct{}
}

// generation returns the count of resets so far.
func (k *knownAbsent) generation() uint64 {
	var gen uint64
	k.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		gen = k.gen
	})
	return gen
}

// has reports whether ref is known absent.
func (k *knownAbsent) has(ref *block.BlockRef) bool {
	var found bool
	key := ref.MapKey()
	k.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, found = k.refs[key]
	})
	return found
}

// add records ref as absent if no reset happened since gen.
func (k *knownAbsent) add(gen uint64, ref *block.BlockRef) {
	key := ref.MapKey()
	k.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if k.gen != gen {
			return
		}
		if k.refs == nil {
			k.refs = make(map[string]struct{})
		}
		k.refs[key] = struct{}{}
	})
}

// replace makes refs the whole set if no reset happened since gen, dropping the
// refs a newer head no longer reaches.
func (k *knownAbsent) replace(gen uint64, refs []*block.BlockRef) {
	// Index the refs before taking the lock that every read shares.
	next := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		next[ref.MapKey()] = struct{}{}
	}

	// Install them, unless a reset made them stale.
	k.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if k.gen == gen {
			k.refs = next
		}
	})
}

// reset empties the set and wakes waitReset, when a source that may serve its
// blocks appears.
func (k *knownAbsent) reset() {
	k.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		k.gen++
		k.refs = nil
		bcast()
	})
}

// waitReset waits until a reset happens after generation returned gen.
func (k *knownAbsent) waitReset(ctx context.Context, gen uint64) error {
	return k.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return k.gen != gen, nil
	})
}

// resetOnSessionStart resets absent each time a peer session starts on
// exchange after GetSessionStarts returned starts, until ctx ends. The caller
// reads starts before any walk begins, so no session start falls between a
// walk and the watch.
func resetOnSessionStart(ctx context.Context, exchange *dex_solicit.Controller, starts uint64, absent *knownAbsent) {
	for exchange.WaitSessionStart(ctx, starts) == nil {
		starts = exchange.GetSessionStarts()
		absent.reset()
	}
}

// absentSource reads through its store, but answers a known-absent ref as not
// found without asking the store, so the graph copy records it as a hole again
// without a peer read.
type absentSource struct {
	block.StoreOps
	// absent is the set of refs answered as not found.
	absent *knownAbsent
	// stalled collects the refs whose peer read stalled.
	stalled *stalledRefs
}

// GetStoredBlock reads ref unless it is known absent.
func (s *absentSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	if s.absent.has(ref) {
		return nil, block.NotFoundError(ref)
	}
	blk, err := s.StoreOps.GetStoredBlock(ctx, ref)
	s.stalled.note(ref, err)
	return blk, err
}

// GetStoredBlockBatch answers the known-absent refs as not found and reads
// the rest from the store as one batch.
func (s *absentSource) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	var rest []int
	for i, ref := range refs {
		if !s.absent.has(ref) {
			rest = append(rest, i)
			continue
		}
		if err := fn(i, nil, block.NotFoundError(ref)); err != nil {
			return err
		}
	}
	return block.GetStoredBlockBatchAt(ctx, s.StoreOps, refs, rest, func(i int, blk *block.StoredBlock, err error) error {
		s.stalled.note(refs[i], err)
		return fn(i, blk, err)
	})
}

// GetCopySource returns the store's own copy source behind the same set, so a
// copy keeps reading without filling the cache.
func (s *absentSource) GetCopySource() block.StoreOps {
	src := s.StoreOps
	if cs, ok := src.(block.CopySource); ok {
		src = cs.GetCopySource()
	}
	return &absentSource{StoreOps: src, absent: s.absent, stalled: s.stalled}
}

// stalledRefs is the set of refs whose peer read stalled during one walk. The
// walk reads blocks concurrently, so a mutex guards the set.
type stalledRefs struct {
	mtx  sync.Mutex
	refs map[string]struct{}
}

// note records ref when err is a stalled peer read.
func (s *stalledRefs) note(ref *block.BlockRef, err error) {
	// Keep only stalls: any other outcome is a real answer about the block.
	if !errors.Is(err, errPeerStalled) {
		return
	}

	// Record the ref for the walk's split.
	s.mtx.Lock()
	if s.refs == nil {
		s.refs = make(map[string]struct{})
	}
	s.refs[ref.MapKey()] = struct{}{}
	s.mtx.Unlock()
}

// split returns the refs of holes that did not stall, which are known absent,
// and the count that stalled.
func (s *stalledRefs) split(holes []*block.BlockRef) ([]*block.BlockRef, int) {
	// With no stall, every hole is known absent.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if len(s.refs) == 0 {
		return holes, 0
	}

	// Drop the stalled refs from the known-absent list.
	absent := make([]*block.BlockRef, 0, len(holes))
	for _, ref := range holes {
		if _, ok := s.refs[ref.MapKey()]; !ok {
			absent = append(absent, ref)
		}
	}
	return absent, len(holes) - len(absent)
}
