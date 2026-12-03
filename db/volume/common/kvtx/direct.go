package kvtx

import (
	"bytes"
	"context"
	"slices"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/hash"
)

// withDirectAtomic runs fn in one physical transaction of the Volume's store,
// the domain the publication writer commits in, and commits it. It joins
// direct writes on Close, and takes no coordinator lease or publication guard.
//
// Every commit costs a write barrier, so a transaction fn leaves unchanged ends
// without one. A changing transaction also carries the Volume's deferred
// edits, the releases of reader pins and stages and up to rootProofRide
// pending root proofs, which therefore cost no barrier of their own. A nil fn
// applies only the deferred edits.
//
// It commits with write ordering when the store supports it. A direct write is
// safe to lose in a crash as long as no earlier commit is lost: the log pages
// it appends go with it. The head publication that follows, SetBucketRoots,
// commits fully and makes these writes durable, as does Sync.
func (v *Volume) withDirectAtomic(ctx context.Context, fn func(p *physicalTx) error) error {
	return v.withDirect(ctx, false, fn)
}

// withDirectPlain runs fn as withDirectAtomic does, for the plain block
// writes and root moves of the block.StoreOps contract, with a full commit:
// such a write is durable when it returns unless ctx asks for write ordering.
func (v *Volume) withDirectPlain(ctx context.Context, fn func(p *physicalTx) error) error {
	return v.withDirect(ctx, true, fn)
}

// withDirect runs fn as withDirectAtomic describes, committing fully when
// durable is set.
func (v *Volume) withDirect(ctx context.Context, durable bool, fn func(p *physicalTx) error) error {
	// Join direct Volume operations and reject writes after storage closes.
	v.directMu.RLock()
	defer v.directMu.RUnlock()
	if v.directClosed {
		return volume.ErrVolumeClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Open one physical transaction for block bytes and liveness records.
	p, err := v.openPhysical(ctx)
	if err != nil {
		return err
	}
	defer p.discard()

	// Apply the direct operation.
	if fn != nil {
		if err := fn(p); err != nil {
			return err
		}
	}

	// Carry the deferred edits in a changing transaction only, and end an
	// unchanged one without a commit.
	var edits deferredEdits
	if fn == nil || p.wrote() {
		edits, err = v.applyDeferred(ctx, p)
	}
	d := &directTx{v: v, p: p, durable: durable}
	if err == nil {
		err = d.Commit(ctx)
	}

	// Settle the deferred edits, report the committed markers and wake Volume
	// statistics watchers.
	v.settleDeferred(edits, d.committed)
	d.settle()
	return err
}

// optimisticPutsEnv names the environment variable that, set to "off", runs
// block puts holding the store's writer throughout, through withDirectPlain
// and withDirectAtomic, and makes Land append its logs in the body, as
// block_gc.Records.SharedInBody describes: the paths before optimistic puts.
const optimisticPutsEnv = "SPACEWAVE_OPTIMISTIC_PUTS"

// withDirectPut returns the direct runner of block puts and evictions, which
// commits fully when durable is set, as withDirectPlain does, or with write
// ordering, as withDirectAtomic does. It runs fn in a transaction the store
// may open optimistically, as withDirectOptimistic describes, so a put's
// reads of cold counts, lists and old values delay no other writer, and
// Land advances the log heads at the commit, so two puts that only log do
// not conflict. It carries no deferred edits: Collect carries them before
// each pass, and the root moves, leases and stage commits that hold the
// writer carry them otherwise.
//
// Invariant: every record a put's decision rests on, the state, counts,
// lists, queue zeros and markers, is read in the transaction, so a commit
// after the put's snapshot that changed one fails the put's validation and
// the put runs again on the new state; it never commits a birth, a hold or
// an up decided on a stale count. optimisticPutsEnv "off" restores the
// locked runners.
func (v *Volume) withDirectPut(durable bool) func(context.Context, func(*physicalTx) error) error {
	switch {
	case !v.optimisticPuts && durable:
		return v.withDirectPlain
	case !v.optimisticPuts:
		return v.withDirectAtomic
	}
	return func(ctx context.Context, fn func(*physicalTx) error) error {
		return v.withDirectRun(ctx, kvtx.RunOptimisticTransaction[*directTx], durable, fn)
	}
}

// withDirectOptimistic runs fn as withDirectAtomic does, for cache fills, in a
// transaction the store may open optimistically: fn reads without the store's
// writer, so a fill reading cold pages after a restart delays no other writer, and a commit after its snapshot that changed a
// record it read runs it again. After repeated conflicts, or while
// kvtx.OptimisticEnv is "off", it holds the writer throughout as
// withDirectAtomic does.
//
// A fill lands through Volume.landFill: a refill reads only the child lists
// of the blocks it puts, and a new fill lands through Land, which reads and
// advances the log positions, so it conflicts with every commit that logs
// after its snapshot and holds the writer once conflicts repeat.
//
// It carries no deferred edits: they reserve in-memory pins once per
// transaction, and the writers holding the store's writer carry them. fn runs
// once per attempt and must be safe to run again.
func (v *Volume) withDirectOptimistic(ctx context.Context, fn func(p *physicalTx) error) error {
	return v.withDirectRun(ctx, kvtx.RunOptimisticTransaction[*directTx], false, fn)
}

// withDirectUpkeep runs fn as withDirectOptimistic does, for the collector's
// upkeep slices and the obsolete sweep, except that it holds the writer while
// fn reads only for a warm rerun after repeated conflicts: a conflict waits
// and reruns fn optimistically, as kvtx.RunBackgroundTransaction describes,
// so a busy store delays the upkeep rather than a writer, and a slice that
// conflicts with every commit still finishes. It holds the writer only on a
// store whose reads the hold can bound (Volume.boundReads).
func (v *Volume) withDirectUpkeep(ctx context.Context, fn func(p *physicalTx) error) error {
	run := func(ctx context.Context, open func(context.Context) (*directTx, error), body func(context.Context, *directTx) error, retry kvtx.RetryPredicate) error {
		return kvtx.RunBackgroundTransaction(ctx, v.boundReads, open, body, retry)
	}
	return v.withDirectRun(ctx, run, false, fn)
}

// withDirectRun runs fn in the attempts run opens, as withDirectOptimistic
// describes, committing fully when durable is set.
func (v *Volume) withDirectRun(
	ctx context.Context,
	run func(context.Context, func(context.Context) (*directTx, error), func(context.Context, *directTx) error, kvtx.RetryPredicate) error,
	durable bool,
	fn func(p *physicalTx) error,
) error {
	// Join direct Volume operations and reject writes after storage closes.
	v.directMu.RLock()
	defer v.directMu.RUnlock()
	if v.directClosed {
		return volume.ErrVolumeClosed
	}

	// Run fn in each attempt, keeping the last.
	var last *directTx
	open := func(ctx context.Context) (*directTx, error) {
		p, err := v.openPhysical(ctx)
		if err != nil {
			return nil, err
		}
		last = &directTx{v: v, p: p, durable: durable}
		return last, nil
	}
	err := run(ctx, open, func(_ context.Context, d *directTx) error {
		return fn(d.p)
	}, func(error) bool { return false })

	// Report the committed markers and wake Volume statistics watchers.
	if last != nil {
		last.settle()
	}
	return err
}

// directTx commits a physical transaction under the Volume's write-ordering
// contract.
type directTx struct {
	// v is the Volume.
	v *Volume
	// p is the transaction.
	p *physicalTx
	// durable commits p fully, as the store's Commit does for ctx, rather
	// than with write ordering.
	durable bool
	// committed records that Commit committed p.
	committed bool
}

// Commit commits p with write ordering when the Volume orders writes and the
// transaction is not durable, and ends an unchanged transaction without a
// commit.
func (d *directTx) Commit(ctx context.Context) error {
	// Skip the commit of an unchanged transaction.
	if !d.p.wrote() {
		return nil
	}

	// Drop the settled cache before a reopen commits, so no transaction opened
	// after the commit assumes Settled. Then commit using the Volume
	// write-ordering contract.
	if d.p.rec.GenerationMoved() && !d.p.rec.Settled() {
		d.v.settled.clear()
	}
	var err error
	if d.v.ordered != nil && !d.durable {
		err = kvtx.CommitOrdered(ctx, d.p.tx)
	} else {
		err = d.p.tx.Commit(ctx)
	}
	d.committed = err == nil
	return err
}

// Discard ends p.
func (d *directTx) Discard() {
	d.p.discard()
}

// settle reports the committed markers, forgets the pending proofs of the
// blocks p removed and reports them to WatchRemoved's watchers, wakes Volume
// statistics watchers, notes that the Volume is Settled when p saw or wrote
// it so, notes that a reopen with frees off hides no block, wakes the writers
// waiting on a generation p moved, starts the recount when p returned the
// Volume to unadopted, and tells the collector of an unborn block p pushed
// onto the front, once p committed.
func (d *directTx) settle() {
	if d.committed {
		if d.p.rec.Settled() {
			d.v.settled.set(d.p.settled)
		}
		if d.p.rec.GenerationMoved() {
			// A move that left Settled with frees off is a reopen, since
			// only a collector that frees flips: it parked nothing and the
			// Settled Volume held no park, so no read hides a block.
			if !d.p.rec.Settled() && !d.v.collector.Frees() {
				d.v.hidesNone.Store(true)
			}
			d.v.broadcastGeneration()
		}
		d.p.blocks.marks.committed()
		removed := d.p.blocks.removedRefs()
		d.v.forgetFreedProofs(removed)
		d.v.removedWatch.notify(removed)
		d.v.broadcastStorageStatsChanged()
		if d.p.rec.Unadopted() {
			d.v.wakeAdopt()
		}
		if d.p.rec.PushedUnborn() {
			d.v.collector.NoteUnbornPush()
		}
	}
}

// land stores entries and moves roots of bucketID in p, as block_gc.Land
// describes, at the Volume's clock.
func (v *Volume) land(ctx context.Context, p *physicalTx, bucketID string, entries []*block.PutBatchEntry, roots []block.NamedRoot) ([]bool, error) {
	stageHeld := func(ctx context.Context, ref *block.BlockRef) (bool, error) {
		return v.heldByStage(ctx, p.rec, ref)
	}
	return v.landMoves(ctx, p, entries, block_gc.BucketRoots{
		BucketID:      bucketID,
		Roots:         roots,
		Mode:          v.heldMode,
		StageHeld:     stageHeld,
		AttestSettled: p.blocks.marks.attestSettled,
		Observed:      v.observeNotHeld,
	})
}

// observeNotHeld counts the blocks not held, by reason, that a root move
// requiring its blocks held landed over while observing, or the error that
// stopped the check with no counts, and logs either at Debug: an ordinary admit
// over a released stage counts a child. The health snapshot reports the counts.
// The reason identifies the block that failed, the root or a child outside the
// batch. The reason does not tell whether a repeat cures the failure.
func (v *Volume) observeNotHeld(notHeld [block_gc.NotHeldPut + 1]uint64, err error) {
	for reason, n := range notHeld {
		v.notHeld[reason].Add(n)
	}
	if v.le != nil {
		le := v.le.
			WithField("root-blocks", notHeld[block_gc.NotHeldRoot]).
			WithField("child-blocks", notHeld[block_gc.NotHeldChild]).
			WithField("put-blocks", notHeld[block_gc.NotHeldPut])
		if err != nil {
			le = le.WithError(err)
		}
		le.Debug("land stored or named blocks not held, or left them unchecked")
	}
}

// heldByStage reports whether an open, unreleased stage of this process holds
// ref by a root rec still holds. Land and HeldRoots ask it for a root that
// requires its blocks held, when ref's netted holders read zero. Any open stage
// serves as proof: a stage put lands each block's children before the block,
// in the same transactions as its stage roots, so a block a stage root holds is
// stored whole. An open stage is proof only at the instant of the Land. From
// that transaction on the move's own holders keep ref, so a later release of
// the stage changes nothing.
//
// It takes rootPinMu inside rec's transaction, as applyDeferred does. No
// caller of land holds rootPinMu: it is never held while a Volume transaction
// opens or runs.
func (v *Volume) heldByStage(ctx context.Context, rec *block_gc.Records, ref *block.BlockRef) (bool, error) {
	// Find the open stages whose record holds ref, under the pin lock.
	unlock, err := v.rootPinMu.Lock(ctx)
	if err != nil {
		return false, err
	}
	var names []string
	for stage, st := range v.stages {
		if st.released || st.lost {
			continue
		}
		name := refRootName(stage, ref)
		st.mu.Lock()
		held := st.roots[name]
		st.mu.Unlock()
		if !held.GetEmpty() && held.EqualsRef(ref) {
			names = append(names, name)
		}
	}
	unlock()

	// Confirm a root in the transaction: a collector releases a lapsed one.
	key := block_gc.BlockKey(ref)
	for _, name := range names {
		entry, err := rec.GetRoot(ctx, "", name)
		if err != nil {
			return false, err
		}
		if entry != nil && bytes.Equal(entry.GetHeld(), key) {
			return true, nil
		}
	}
	return false, nil
}

// landMoves stores entries and moves the roots of each bucket in p in one
// Land, as block_gc.Land describes, at the Volume's clock.
func (v *Volume) landMoves(ctx context.Context, p *physicalTx, entries []*block.PutBatchEntry, moves ...block_gc.BucketRoots) ([]bool, error) {
	puts := block_gc.PutHold{Mode: v.heldMode, Observed: v.observeNotHeld}
	return block_gc.Land(ctx, p.rec, p.blocks, v.now(), entries, puts, moves...)
}

// now returns the Volume's clock.
func (v *Volume) now() time.Time {
	if v.clock != nil {
		return v.clock()
	}
	return time.Now()
}

// PrepareOwnedBlock durably stores a potentially oversized block in one
// physical transaction. Unlike queue admission this call retains no caller data
// after return. bucketID identifies the bucket the write came through. A put
// holds nothing in the bucket, so a block no root reaches stays until the audit
// finds it.
func (v *Volume) PrepareOwnedBlock(ctx context.Context, bucketID string, data []byte, opts *block.PutOpts) (ref *block.BlockRef, existed bool, err error) {
	// Send a cache fill to the fill writer, which counts it.
	ctx = block.WithPutOpts(ctx, opts)
	putOpts, _ := block.PutOptsWithoutSync(opts)
	if putOpts.GetCacheFill() {
		v.noteUnknownRefs(putFill, data, putOpts)
		return v.prepareCacheFill(ctx, bucketID, data, putOpts)
	}
	v.noteUnknownRefs(putOwned, data, putOpts)

	// Store the block and count it.
	entry, err := putEntry(data, putOpts, v.GetHashType())
	if err == nil {
		var found []bool
		found, err = v.putEntries(ctx, v.withDirectPut(false), []*block.PutBatchEntry{entry})
		if err == nil {
			ref, existed = entry.Ref, found[0]
			v.countPut(putOwned, len(data), existed)
		}
	}
	v.countRefused(putOwned, err)
	return ref, existed, err
}

// PrepareOwnedBlockBatch stores a batch in one physical transaction, as
// PrepareOwnedBlock does for one block.
func (v *Volume) PrepareOwnedBlockBatch(ctx context.Context, bucketID string, entries []*block.PutBatchEntry) (existed []bool, err error) {
	// An empty batch writes nothing.
	if len(entries) == 0 && v.HoldsRoots() {
		return nil, nil
	}

	// Send a batch of cache fills to the fill writer, which counts it.
	if len(entries) != 0 && !slices.ContainsFunc(entries, notCacheFill) {
		return v.prepareFillBatch(ctx, bucketID, entries)
	}

	// Store the entries and count them.
	v.noteUnknownRefsBatch(putOwned, entries)
	existed, err = v.putEntries(ctx, v.withDirectPut(false), entries)
	if err == nil {
		v.countPutBatch(putOwned, entries, existed)
	}
	v.countRefused(putOwned, err)
	return existed, err
}

// putEntries stores entries through direct, as withDirectPut returns it, after refusing new data below the disk reserve. Land
// decides what a block without its child list does.
func (v *Volume) putEntries(
	ctx context.Context,
	direct func(context.Context, func(*physicalTx) error) error,
	entries []*block.PutBatchEntry,
) ([]bool, error) {
	// Require atomic publication and refuse new data below the disk reserve.
	// Land decides what a block without its child list does.
	if !v.HoldsRoots() {
		return nil, block.ErrAtomicCommitUnsupported
	}
	if !onlyTombstones(entries) {
		if err := v.checkReserve(ctx, batchBytes(entries)); err != nil {
			return nil, err
		}
	}

	// Store them in one transaction; a background copied put waits out a
	// sweep, as retrySwept describes.
	var existed []bool
	err := v.retrySwept(ctx, func() error {
		return direct(ctx, func(p *physicalTx) error {
			var err error
			existed, err = v.land(ctx, p, "", entries, nil)
			return err
		})
	})
	return existed, err
}

// putEntry returns the batch entry of a PutBlock, with the ref the store
// assigns to the block. A forced ref is taken as given, unhashed: this Volume
// trusts the bytes it is handed, so every caller that forces a ref must have
// hashed the bytes, built them in this process, or read them from a store that
// verified them. Bytes from another process are hashed at the edge that
// receives them: the block RPC server's PutBlock and PutBlockBatch, the HTTP
// block server's PUT, the daemon API's bucket put, and the bucket lookup
// Resource's puts.
func putEntry(data []byte, opts *block.PutOpts, hashType hash.HashType) (*block.PutBatchEntry, error) {
	ref := opts.GetForceBlockRef()
	if ref.GetEmpty() {
		var err error
		ref, err = block.BuildBlockRef(data, &block.PutOpts{HashType: opts.SelectHashType(hashType)})
		if err != nil {
			return nil, err
		}
	}
	return &block.PutBatchEntry{Ref: ref, Data: data, Refs: opts.GetRefs(), RefsKnown: opts.GetRefsKnown()}, nil
}
