package block

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
)

// pendingStage is a stage opened through a PendingStore. A keeping stage keeps
// puts in the PendingStore while its bound allows and sends them to the inner
// store's stage past it, so a writer whose tree outgrows memory holds the
// overflow under the stage until its root does. Any other stage sends every put
// to the inner store's stage, with the kept blocks below it.
type pendingStage struct {
	// PendingStore serves reads and keeps puts.
	*PendingStore
	// stage takes the puts past the bound.
	stage StoreOps
	// hold holds the kept blocks this stage put until the stage is released,
	// or is nil for an overflow stage, which holds none.
	hold *pendingHold
	// keep keeps puts while the bound allows instead of storing them.
	keep bool
	// maxStageBytes, when positive, caps the bytes this stage keeps in memory
	// before spilling subsequent puts to the inner stage.
	maxStageBytes int
	// stageBytes counts the data bytes kept through this stage so far.
	stageBytes atomic.Int64
	// spilling records that a capped or holding stage's keeping put found no
	// room under maxStageBytes or sent entries to stage. The build is a large
	// one from then on, so every later put spills, its top included: a kept
	// top over spilled children would land the rest of the build in the
	// adopting writer's turn and leave the stage holding each child it
	// references until release. An overflow stage with no cap never sets it,
	// so a put after a sweep freed memory is kept again.
	spilling atomic.Bool
	// released rejects puts after the stage's release function ran.
	released atomic.Bool
	// stored records that a put went to stage, including one that failed
	// there.
	stored atomic.Bool
	// syncMtx serializes storeUnsynced, so each call reads synced after the
	// one before it recorded its tree and concurrent callers send the inner
	// stage disjoint trees. Overlapping batches would both release a root
	// the stage holds, and the loser's release would lose the stage.
	syncMtx sync.Mutex
	// synced holds the keys of the kept blocks a Sync stored under stage, so
	// a later Sync stores neither them nor the kept trees below them again.
	// Written under syncMtx and the PendingStore's mtx.
	synced map[pendingKey]struct{}
	// putKeys holds the keys of the blocks an overflow stage put while it
	// kept, in place of a hold: Sync stores those still kept, and a sweep may
	// drop any other. Nil for a stage with a hold. Written under the
	// PendingStore's mtx.
	putKeys map[pendingKey]struct{}
}

// PutBlock keeps a block whose refs are known while a keeping stage's bound
// allows, and puts any other to the stage.
func (p *pendingStage) PutBlock(ctx context.Context, data []byte, opts *PutOpts) (*BlockRef, bool, error) {
	// Reject writes once the stage has been released.
	if p.released.Load() {
		return nil, false, ErrStageReleased
	}

	// Hand a block without its child list to the stage.
	if !opts.GetRefsKnown() || opts.GetSync() {
		p.stored.Store(true)
		return p.stage.PutBlock(ctx, data, opts)
	}

	// Keep it while the bound allows, or store it with its kept children.
	ref, err := BuildBlockRef(data, opts)
	if err != nil {
		return nil, false, err
	}
	existed, err := p.putVerified(ctx, []*PutBatchEntry{{Ref: ref, Data: data, Refs: opts.GetRefs(), HeldRefs: opts.GetHeldRefs(), RefsKnown: true}})
	if err != nil {
		return nil, false, err
	}
	return ref, existed[0], nil
}

// PutBlockBatch keeps the entries a keeping stage's bound allows and puts the
// rest to the stage.
func (p *pendingStage) PutBlockBatch(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	if err := verifyKeepable(entries); err != nil {
		return nil, err
	}
	return p.putVerified(ctx, entries)
}

// putVerified keeps or stages entries whose keepable bytes match their refs.
func (p *pendingStage) putVerified(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	// Reject writes once the stage has been released.
	if p.released.Load() {
		return nil, ErrStageReleased
	}

	// Spill to the inner stage from the first put that spills on, or, for a
	// stage OpenStage opened, once SpillStages ran.
	keep := p.keep && (p.hold == nil || !p.spilled.Load()) && !p.spilling.Load()
	if keep && p.maxStageBytes > 0 {
		var batchBytes int64
		for _, e := range entries {
			batchBytes += int64(len(e.Data))
		}
		for {
			cur := p.stageBytes.Load()
			if cur+batchBytes > int64(p.maxStageBytes) {
				p.spilling.Store(true)
				keep = false
				break
			}
			if p.stageBytes.CompareAndSwap(cur, cur+batchBytes) {
				break
			}
		}
	}

	// Keep or store the batch and record if any entry spilled.
	existed, stored, err := p.put(ctx, p.stage, p.hold, keep, entries)
	if stored {
		p.stored.Store(true)
		if keep && (p.hold != nil || p.maxStageBytes > 0) {
			p.spilling.Store(true)
		}
	}
	if err != nil {
		return nil, err
	}
	if keep && p.hold == nil {
		p.notePut(entries)
	}

	// Store what this put kept when SpillStages ran meanwhile, since its walk
	// may have missed it, or when a concurrent put spilled, since a build
	// that spills lands whole under the inner stage.
	if keep && p.hold != nil && (p.spilled.Load() || p.spilling.Load()) {
		if err := p.storeUnsynced(ctx); err != nil {
			return nil, err
		}
	}
	return existed, nil
}

// Sync stores the kept trees this stage holds under the inner stage, then
// fences the inner stage, so the fence covers every block written through the
// stage before the call, kept or stored. A caller that fences a stage relies
// on the inner store holding its writes, as a copy does before it records a
// root's completion proof, so a kept block must not stay in memory past the
// fence. The stored blocks stay kept, and the SetRoots that references them
// puts them again in its own transaction. An overflow stage holds no kept
// block, so it stores the ones it put that are still kept: a block a sweep
// already dropped is one its writer no longer needs.
//
// Cost: one inner put of the kept trees not stored by an earlier Sync, at most
// the stage's keep bound.
func (p *pendingStage) Sync(ctx context.Context) (bool, error) {
	if err := p.storeUnsynced(ctx); err != nil {
		return false, err
	}
	return p.stage.Sync(ctx)
}

// storeUnsynced stores the kept trees this stage holds that no earlier call
// stored under the inner stage, which then holds them until its release. A
// released stage stores nothing: its writer no longer holds what it wrote.
// Calls run one at a time, as syncMtx describes.
func (p *pendingStage) storeUnsynced(ctx context.Context) error {
	// Store the kept trees no earlier call stored.
	p.syncMtx.Lock()
	defer p.syncMtx.Unlock()
	tree := p.unsynced()
	if len(tree) == 0 {
		return nil
	}
	p.stored.Store(true)
	if _, err := p.stage.PutBlockBatch(ctx, tree); err != nil {
		if p.released.Load() && errors.Is(err, ErrStageReleased) {
			return nil
		}
		return err
	}

	// Record them, so a later call stores neither them nor their kept trees.
	p.mtx.Lock()
	if p.synced == nil {
		p.synced = make(map[pendingKey]struct{}, len(tree))
	}
	for _, e := range tree {
		p.synced[pendingKeyOf(e.Ref)] = struct{}{}
	}
	p.mtx.Unlock()
	return nil
}

// unsynced returns the kept trees this stage holds that no Sync stored,
// children before parents. A synced block's kept tree was stored with it, so
// the walk does not descend into it.
func (p *pendingStage) unsynced() []*PutBatchEntry {
	// Walk from the kept blocks this stage holds, or for an overflow stage
	// the ones it put that are still kept, past those a Sync stored.
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	keys := p.putKeys
	if p.hold != nil {
		keys = p.hold.keys
	}
	roots := make([]*BlockRef, 0, len(keys))
	for key := range keys {
		if e := p.kept[key]; e != nil {
			roots = append(roots, e.Ref)
		}
	}

	// Skip the trees a Sync stored.
	seen := maps.Clone(p.synced)
	if seen == nil {
		seen = make(map[pendingKey]struct{})
	}
	return p.reachLocked(roots, seen)
}

// notePut records the keys of entries an overflow stage put while it kept, so
// Sync can store those still kept. It drops the keys no longer kept once the
// set outgrows the kept blocks, so the set stays within a constant factor of
// the kept blocks over a run of puts and sweeps.
func (p *pendingStage) notePut(entries []*PutBatchEntry) {
	// Record each entry's key.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.putKeys == nil {
		p.putKeys = make(map[pendingKey]struct{}, len(entries))
	}
	for _, e := range entries {
		if key := pendingKeyOf(e.Ref); key != (pendingKey{}) {
			p.putKeys[key] = struct{}{}
		}
	}

	// Drop the keys no longer kept once the set outgrows the kept blocks.
	if len(p.putKeys) > 2*len(p.kept)+1024 {
		maps.DeleteFunc(p.putKeys, func(key pendingKey, _ struct{}) bool {
			return p.kept[key] == nil
		})
	}
}

// ReleaseRoots drops the inner stage's holds on roots written through it. A
// kept root is not in the inner stage, which ignores the root. The stage's
// hold keeps the root until release.
func (p *pendingStage) ReleaseRoots(ctx context.Context, refs []*BlockRef) error {
	return ReleaseRoots(ctx, p.stage, refs)
}

// BeginReadOperation returns the stage view itself.
func (p *pendingStage) BeginReadOperation(context.Context) (StoreOps, func(), error) {
	return p, func() {}, nil
}

// HoldCompleteRoots makes the inner stage hold each proved root.
func (p *pendingStage) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HoldCompleteRoots(ctx, p.stage, refs)
}

// lazyStage is a stage of an inner store opened on its first write, so a
// writer whose puts all fit the bound opens none.
//
// Invariant: no block reaches the inner store through a lazyStage unless the
// stage is open, since each write opens it first, under mtx, and writes
// through the stage it opened. The stage then holds the block until end, as
// an eagerly opened one would. A write after end fails with
// ErrStageReleased instead of storing a block nothing holds.
type lazyStage struct {
	// StoreOps is the inner store, which serves the reads.
	StoreOps
	// mtx guards the fields below.
	mtx sync.Mutex
	// stage is the opened stage, or nil before the first write.
	stage StoreOps
	// release ends stage, or is nil before the first write.
	release func()
	// ended records that end ran.
	ended bool
}

// open returns the stage, opening it on the first call.
func (l *lazyStage) open(ctx context.Context) (StoreOps, error) {
	// Refuse a write after end, and open the stage once.
	l.mtx.Lock()
	defer l.mtx.Unlock()
	if l.ended {
		return nil, ErrStageReleased
	}
	if l.stage == nil {
		stage, release, err := OpenStage(ctx, l.StoreOps)
		if err != nil {
			return nil, err
		}
		l.stage, l.release = stage, release
	}
	return l.stage, nil
}

// PutBlock opens the stage and puts the block through it.
func (l *lazyStage) PutBlock(ctx context.Context, data []byte, opts *PutOpts) (*BlockRef, bool, error) {
	stage, err := l.open(ctx)
	if err != nil {
		return nil, false, err
	}
	return stage.PutBlock(ctx, data, opts)
}

// PutBlockBatch opens the stage and puts the entries through it.
func (l *lazyStage) PutBlockBatch(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	stage, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	return stage.PutBlockBatch(ctx, entries)
}

// HoldCompleteRoots opens the stage and makes it hold each proved root.
func (l *lazyStage) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	stage, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	return HoldCompleteRoots(ctx, stage, refs)
}

// ReleaseRoots releases refs on the inner stage if it was opened.
func (l *lazyStage) ReleaseRoots(ctx context.Context, refs []*BlockRef) error {
	// Skip the inner release when no write ever opened the stage.
	l.mtx.Lock()
	stage := l.stage
	l.mtx.Unlock()
	if stage == nil {
		return nil
	}
	return ReleaseRoots(ctx, stage, refs)
}

// end ends the stage if it opened, and fails every later write.
func (l *lazyStage) end() {
	// Fail later writes, then end a stage that opened.
	l.mtx.Lock()
	release := l.release
	l.ended, l.stage, l.release = true, nil, nil
	l.mtx.Unlock()
	if release != nil {
		release()
	}
}

// GetStoredBlockBatch passes the batch read to the inner store, which serves
// the reads.
func (l *lazyStage) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	return GetStoredBlockBatch(ctx, l.StoreOps, refs, fn)
}

// OverflowStage is a stage PendingStore.OpenOverflowStage opened: it takes
// the puts past the bound and holds none of the kept blocks. The inner stage
// opens on the first put past the bound, so a writer that stays within it
// makes no call on the inner store.
type OverflowStage struct {
	// pendingStage keeps puts and stores the overflow.
	*pendingStage
	// lazy is the inner stage.
	lazy *lazyStage
}

// Stored reports whether a put went past the bound to the stage, so ending
// the stage may free a block that only it held.
func (s *OverflowStage) Stored() bool {
	return s.stored.Load()
}

// HoldCompleteRoots opens the inner stage and makes it hold each proved root.
func (s *OverflowStage) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return s.lazy.HoldCompleteRoots(ctx, refs)
}

// Release ends the stage. A block only it held is then freed once the grace
// period passes, and a later put past the bound fails with ErrStageReleased.
// Release of a stage no put went past ends nothing on the inner store.
func (s *OverflowStage) Release() {
	s.lazy.end()
}

// _ is a type assertion
var (
	_ StoreOps   = (*pendingStage)(nil)
	_ RootProofs = (*pendingStage)(nil)
	_ StoreOps   = (*OverflowStage)(nil)
	_ RootProofs = (*OverflowStage)(nil)
)
