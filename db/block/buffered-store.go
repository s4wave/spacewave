package block

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/net/hash"
)

type pendingBlock struct {
	ref       *BlockRef
	data      []byte
	refs      []*BlockRef
	heldRefs  []*BlockRef
	refsKnown bool
	tombstone bool
	kind      BlockKind
	queued    bool
	borrowed  bool
	// superseded marks a borrowed entry that a later write of its key replaced
	// in the pending map. Its bytes stay immutable and accounted for until the
	// borrowing publication completes. Guarded by the store's bcast lock.
	superseded    bool
	metadataBytes int
}

// covers reports whether the queued block already carries refs and heldRefs,
// and carries them as known when the write declares them known, so writing it
// again would change nothing.
func (p *pendingBlock) covers(refs, heldRefs []*BlockRef, refsKnown bool) bool {
	return containsBlockRefs(p.refs, refs) && containsBlockRefs(p.heldRefs, heldRefs) && (p.refsKnown || !refsKnown)
}

type drainBatch struct {
	keys    []string
	entries []*PutBatchEntry
	pending []*pendingBlock
}

// BufferedStore buffers PutBlock calls in memory and drains them explicitly on
// Sync or when a caller must free capacity.
type BufferedStore struct {
	// inner is the store drains write to.
	inner StoreOps

	// bcast guards and signals the fields below.
	bcast broadcast.Broadcast
	// drainMu serializes drain batches against concurrent drainers.
	drainMu csync.Mutex
	// pending holds queued blocks keyed by ref id.
	pending map[string]*pendingBlock
	// pendingBytes is the total size of queued blocks.
	pendingBytes int
	// pendingMetadataBytes includes reference content and fixed entry overhead.
	pendingMetadataBytes    int
	maxPendingMetadataBytes int
	// maxPendingBytes caps pendingBytes before a forced drain.
	maxPendingBytes int
	// maxPendingBlocks caps len(pending) before a forced drain.
	maxPendingBlocks int
	// drainBatchEntries is the number of entries written per batch.
	drainBatchEntries int

	// queue preserves block arrival order across the pending map.
	queue []string

	// inFlight counts borrowed batches, which remain readable and capacity-accounted.
	inFlight int
	// supersededEntries counts borrowed entries a later write of their key
	// replaced in pending. Their bytes remain in pendingBytes and
	// pendingMetadataBytes until their publication completes.
	supersededEntries int

	// drainErr poisons the buffer after a written root's reader pin fails to
	// hold. A failed batch write does not set drainErr, so the batch
	// stays queued and a later drain retries it.
	drainErr error
	// writeFailures counts the batch writes that failed in a row, which sets
	// the drain's back-off. A written batch resets it.
	writeFailures int

	// pins holds the reader pins of pending roots by ref key until the drain
	// writes each root.
	pins map[string][]*bufferedPin

	// written maps the ref key of each block written to inner to its outgoing
	// refs. Nil unless the store records writes.
	written map[string]*writtenBlock
	// wrote records that the store wrote a block to inner.
	wrote bool
}

// writtenBlock is a block the store wrote to its inner store.
type writtenBlock struct {
	ref  *BlockRef
	refs []*BlockRef
}

// NewBufferedStore constructs a buffered store around an inner store.
func NewBufferedStore(ctx context.Context, inner StoreOps) *BufferedStore {
	return NewBufferedStoreWithSettings(ctx, inner, nil)
}

// NewBufferedStoreWithSettings constructs a buffered store with explicit settings.
func NewBufferedStoreWithSettings(
	_ context.Context,
	inner StoreOps,
	settings *BufferedStoreSettings,
) *BufferedStore {
	settings = normalizeBufferedStoreSettings(settings)
	s := &BufferedStore{
		inner:                   inner,
		pending:                 make(map[string]*pendingBlock),
		pins:                    make(map[string][]*bufferedPin),
		maxPendingBytes:         settings.MaxPendingBytes,
		maxPendingMetadataBytes: settings.MaxPendingMetadataBytes,
		maxPendingBlocks:        settings.MaxPendingEntries,
		drainBatchEntries:       settings.DrainBatchEntries,
	}
	if settings.RecordWrites {
		s.written = make(map[string]*writtenBlock)
	}
	return s
}

// GetHashType returns the preferred hash type.
func (s *BufferedStore) GetHashType() hash.HashType {
	return s.inner.GetHashType()
}

// GetSupportedFeatures returns the native feature bitmask for the store.
func (s *BufferedStore) GetSupportedFeatures() StoreFeature {
	return s.inner.GetSupportedFeatures()
}

// BeginReadOperation returns the buffered store for a read scope.
func (s *BufferedStore) BeginReadOperation(context.Context) (StoreOps, func(), error) {
	return s, func() {}, nil
}

// PutBlock buffers a block in memory and drains synchronously only when
// backpressure requires capacity.
func (s *BufferedStore) PutBlock(ctx context.Context, data []byte, opts *PutOpts) (*BlockRef, bool, error) {
	return s.putBlock(ctx, data, opts, 0, true)
}

// putBlock verifies and buffers a block of kind, optionally resolving prior
// existence. Batch callers discard the existence result and let storage
// deduplicate at drain.
func (s *BufferedStore) putBlock(ctx context.Context, data []byte, opts *PutOpts, kind BlockKind, checkExists bool) (*BlockRef, bool, error) {
	// Require a live write context and nonempty block data.
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if len(data) == 0 {
		return nil, false, ErrEmptyBlock
	}

	// Prepare private write options with the destination hash type.
	if opts == nil {
		opts = &PutOpts{}
	} else {
		opts = opts.CloneVT()
	}
	opts.HashType = opts.SelectHashType(s.inner.GetHashType())

	// Verify the block content against its requested reference.
	ref, err := BuildBlockRef(data, opts)
	if err != nil {
		return nil, false, err
	}
	if forceRef := opts.GetForceBlockRef(); !forceRef.GetEmpty() {
		if !ref.EqualsRef(forceRef) {
			return ref, false, ErrBlockRefMismatch
		}
	}

	// Buffer the block, whose bytes stay the caller's.
	return s.enqueue(ctx, ref, data, false, opts, kind, checkExists)
}

// putEncoded buffers a block that its writer encoded and hashed. It keeps an
// owned block's bytes and references, and copies any other's.
func (s *BufferedStore) putEncoded(ctx context.Context, enc *encodedBlock) error {
	// Count the write, and copy the references the writer still shares.
	if err := ctx.Err(); err != nil {
		return err
	}
	RecordWrite(ctx, len(enc.data))
	opts := enc.opts
	if !enc.owned {
		opts = opts.CloneVT()
	}

	// Buffer the block without an existence probe.
	_, _, err := s.enqueue(ctx, enc.opts.GetForceBlockRef(), enc.data, enc.owned, opts, enc.kind, false)
	return err
}

// enqueue buffers a block whose content hashes to ref. It keeps the references
// of opts, and data when owned is set, so nothing may change them afterwards. It
// copies any other data, and ref, which it returns.
func (s *BufferedStore) enqueue(ctx context.Context, ref *BlockRef, data []byte, owned bool, opts *PutOpts, kind BlockKind, checkExists bool) (*BlockRef, bool, error) {
	// Complete buffered writes with the requested durability barrier.
	syncRequested := opts.GetSync()
	opts.Sync = false
	finish := func(ref *BlockRef, existed bool) (*BlockRef, bool, error) {
		if syncRequested {
			if _, err := s.Sync(ctx); err != nil {
				return ref, existed, err
			}
		}
		return ref, existed, nil
	}

	// Encode the block reference for the pending queue.
	key, err := marshalRefKey(ref)
	if err != nil {
		return nil, false, err
	}

	// Reuse pending content that already covers the requested dependencies.
	// A borrowed entry never covers a write: its publication may already have
	// read it, so the write queues its own entry beside it.
	var drainErr error
	var existingPending *pendingBlock
	var covered bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		drainErr = s.drainErr
		existingPending = s.pending[key]
		covered = existingPending != nil && !existingPending.tombstone && !existingPending.borrowed &&
			existingPending.covers(opts.GetRefs(), opts.GetHeldRefs(), opts.GetRefsKnown())
	})
	if drainErr != nil {
		return nil, false, drainErr
	}
	if covered {
		return finish(ref, true)
	}

	// Track prior block existence for the buffered write result.
	var exists bool

	// A pending tombstone means this put must restore the block, even if it drains now.
	if checkExists && existingPending == nil {
		exists, err = s.inner.GetBlockExists(ctx, ref)
		if err != nil {
			return nil, false, err
		}
	}

	// A single entry larger than the buffer cannot make progress by draining an
	// empty queue. Persist it through the existing durable preparation path.
	// This deliberately reports extra I/O rather than exceeding the memory cap.
	metadataBytes := bufferedMetadataSize(key, ref, opts.GetRefs(), s.maxPendingMetadataBytes)
	if (s.maxPendingBytes > 0 && len(data) > s.maxPendingBytes) ||
		metadataBytes > s.maxPendingMetadataBytes {
		// Drain queued blocks before writing an oversized entry directly.
		if err := s.drainAll(ctx); err != nil {
			return nil, false, err
		}

		// Persist the oversized block through the inner store. Its kind is
		// dropped: no kinded block type writes a block this large.
		ref, existed, err := s.inner.PutBlock(ctx, data, opts)
		if err != nil {
			return nil, existed, err
		}

		// Record the direct write in the buffered store history.
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			s.wrote = true
			s.recordWriteLocked(key, ref, opts.GetRefs(), false, false)
		})
		return finish(ref, existed)
	}

	// Retain immutable block content while acquiring buffer capacity.
	_, subtask := trace.NewTask(ctx, "hydra/block/buffered-store/enqueue")
	defer subtask.End()
	if !owned {
		data = bytes.Clone(data)
	}
	pendingClone := &pendingBlock{
		ref:           ref.Clone(),
		data:          data,
		refs:          opts.GetRefs(),
		heldRefs:      opts.GetHeldRefs(),
		refsKnown:     opts.GetRefsKnown(),
		kind:          kind,
		metadataBytes: metadataBytes,
	}
	for {
		// Require a live write context before acquiring queue capacity.
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}

		// Enqueue the block under the buffered store state lock.
		var done bool
		var alreadyExists bool
		var putErr error
		s.bcast.HoldLock(func(broadcastFn func(), getWaitCh func() <-chan struct{}) {
			// Surface a previous drain failure before changing pending content.
			if s.drainErr != nil {
				putErr = s.drainErr
				done = true
				return
			}

			// Merge dependencies into an existing block or enqueue a new block.
			if p := s.pending[key]; p != nil && !p.tombstone {
				alreadyExists = true
				if !p.borrowed && p.covers(pendingClone.refs, pendingClone.heldRefs, pendingClone.refsKnown) {
					done = true
					return
				}

				// An opaque copy may acquire a decoder later. Preserve both
				// sets of dependencies without mutating a borrowed entry. A
				// borrowed entry stays as it is, and the merged successor
				// queues beside it.
				merged := *pendingClone
				merged.refs = CloneBlockRefs(p.refs)
				merged.heldRefs = CloneBlockRefs(p.heldRefs)
				merged.refsKnown = p.refsKnown || pendingClone.refsKnown
				for _, child := range pendingClone.refs {
					if !containsBlockRefs(merged.refs, []*BlockRef{child}) {
						merged.refs = append(merged.refs, child.Clone())
					}
				}
				for _, child := range pendingClone.heldRefs {
					if !containsBlockRefs(merged.heldRefs, []*BlockRef{child}) {
						merged.heldRefs = append(merged.heldRefs, child.Clone())
					}
				}
				merged.metadataBytes = bufferedMetadataSize(key, ref, merged.refs, s.maxPendingMetadataBytes)
				putErr = s.putPendingLocked(broadcastFn, key, &merged)
			} else {
				// Presence does not establish ownership in the destination.
				// Forward the write even when the physical bytes already exist.
				alreadyExists = exists
				putErr = s.putPendingLocked(broadcastFn, key, pendingClone)
			}

			// Complete the enqueue operation unless draining can free capacity.
			if putErr == nil {
				done = true
				return
			}
			if putErr != ErrBufferedStoreFull {
				done = true
				return
			}
		})

		// Return the completed buffered write or its failure.
		if done {
			if putErr != nil {
				return nil, false, putErr
			}
			if alreadyExists {
				return finish(ref, true)
			}
			return finish(ref, false)
		}

		// Drain pending blocks to make room for the requested write.
		_, drainTask := trace.NewTask(ctx, "hydra/block/buffered-store/enqueue/drain-capacity")
		if err := s.drainForCapacity(ctx); err != nil {
			drainTask.End()
			return nil, false, err
		}
		drainTask.End()
	}
}

// containsBlockRefs checks dependency coverage independently of ordering.
// Empty requested refs are ignored. Duplicate requests need only one match.
func containsBlockRefs(have, want []*BlockRef) bool {
	// Keep single-dependency merges allocation-free and ignore empty requests.
	if len(want) == 0 {
		return true
	}
	if len(want) == 1 {
		return want[0].GetEmpty() || slices.ContainsFunc(have, want[0].EqualsRef)
	}

	// Index the smaller input using the buffered store's existing ref identity.
	indexed, scanned := have, want
	if len(want) < len(have) {
		indexed, scanned = want, have
	}
	keys := make(map[string]struct{}, len(indexed))
	for _, ref := range indexed {
		if !ref.GetEmpty() {
			key, _ := marshalRefKey(ref)
			keys[key] = struct{}{}
		}
	}

	// Match every requested ref, or remove requests as the larger input covers them.
	for _, ref := range scanned {
		if ref.GetEmpty() {
			continue
		}
		key, _ := marshalRefKey(ref)
		if len(want) < len(have) {
			delete(keys, key)
			if len(keys) == 0 {
				return true
			}
		} else if _, ok := keys[key]; !ok {
			return false
		}
	}
	return len(want) >= len(have) || len(keys) == 0
}

// PutBlockBatch buffers verified entries without per-block existence probes.
// Pending entries deduplicate locally. Durable duplicates resolve during drain.
// A block is reported as existing only when a pending entry already holds it.
func (s *BufferedStore) PutBlockBatch(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	existed := make([]bool, len(entries))
	for i, entry := range entries {
		if entry.Tombstone {
			if err := s.RmBlock(ctx, entry.Ref); err != nil {
				return nil, err
			}
			continue
		}
		_, pendingExisted, err := s.putBlock(ctx, entry.Data, &PutOpts{
			ForceBlockRef: entry.Ref,
			Refs:          entry.Refs,
			HeldRefs:      entry.HeldRefs,
			RefsKnown:     entry.RefsKnown,
		}, entry.Kind, false)
		if err != nil {
			return nil, err
		}
		existed[i] = pendingExisted
	}
	return existed, nil
}

// GetBlock gets a block by reference.
func (s *BufferedStore) GetBlock(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	// Resolve buffered content and its staged-read status before reading storage.
	pending, written, err := s.getStaged(ref)
	if err != nil {
		return nil, false, err
	}
	if pending != nil {
		if pending.tombstone {
			return nil, false, nil
		}
		MarkStagedRead(ctx)
		return bytes.Clone(pending.data), true, nil
	}
	if written {
		MarkStagedRead(ctx)
	}
	return s.inner.GetBlock(ctx, ref)
}

// GetStoredBlock gets a block and its references, preferring pending writes.
func (s *BufferedStore) GetStoredBlock(ctx context.Context, ref *BlockRef) (*StoredBlock, error) {
	// Resolve buffered content and refs before reading the inner store.
	pending, written, err := s.getStaged(ref)
	if err != nil {
		return nil, err
	}
	if written {
		MarkStagedRead(ctx)
	}
	if pending != nil {
		if pending.tombstone {
			return nil, nil
		}
		MarkStagedRead(ctx)
		return &StoredBlock{
			Data:       bytes.Clone(pending.data),
			Refs:       CloneBlockRefs(pending.refs),
			HeldRefs:   CloneBlockRefs(pending.heldRefs),
			RefsSource: AssertedIf(pending.refsKnown),
		}, nil
	}
	return s.inner.GetStoredBlock(ctx, ref)
}

// GetBlockExists checks if a block exists.
func (s *BufferedStore) GetBlockExists(ctx context.Context, ref *BlockRef) (bool, error) {
	pending, err := s.getPending(ref)
	if err != nil {
		return false, err
	}
	if pending != nil {
		return !pending.tombstone, nil
	}
	return s.inner.GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch checks if blocks exist.
func (s *BufferedStore) GetBlockExistsBatch(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	// Resolve pending block existence and collect refs needing storage lookup.
	out := make([]bool, len(refs))
	var missing []*BlockRef
	var missingIdx []int
	for i, ref := range refs {
		// Read pending existence before consulting the inner block store.
		pending, err := s.getPending(ref)
		if err != nil {
			return nil, err
		}

		// Use buffered tombstone state for refs already queued.
		if pending != nil {
			out[i] = !pending.tombstone
			continue
		}

		// Retain unresolved refs and their result positions.
		missing = append(missing, ref)
		missingIdx = append(missingIdx, i)
	}

	// Return the buffered results when no storage lookup remains.
	if len(missing) == 0 {
		return out, nil
	}

	// Query the inner store for refs absent from the pending queue.
	found, err := s.inner.GetBlockExistsBatch(ctx, missing)
	if err != nil {
		return nil, err
	}

	// Merge stored block existence into the original ref order.
	for i, ok := range found {
		out[missingIdx[i]] = ok
	}
	return out, nil
}

// RmBlock deletes a block by reference.
func (s *BufferedStore) RmBlock(ctx context.Context, ref *BlockRef) error {
	// Encode the reference for the buffered deletion.
	key, err := marshalRefKey(ref)
	if err != nil {
		return err
	}

	// Delete oversized references directly after draining pending content.
	metadataBytes := bufferedMetadataSize(key, ref, nil, s.maxPendingMetadataBytes)
	if metadataBytes > s.maxPendingMetadataBytes {
		if err := s.drainAll(ctx); err != nil {
			return err
		}
		return s.inner.RmBlock(ctx, ref)
	}

	// Retain a tombstone while acquiring capacity for the deletion.
	pendingClone := &pendingBlock{
		ref:           ref.Clone(),
		tombstone:     true,
		metadataBytes: metadataBytes,
	}
	for {
		// Require a live deletion context before acquiring queue capacity.
		if err := ctx.Err(); err != nil {
			return err
		}

		// Enqueue the tombstone under the buffered store state lock.
		var done bool
		var rmErr error
		s.bcast.HoldLock(func(broadcastFn func(), getWaitCh func() <-chan struct{}) {
			// Surface a previous drain failure before changing pending content.
			if s.drainErr != nil {
				rmErr = s.drainErr
				done = true
				return
			}

			// Reuse an existing pending tombstone for the block.
			if p := s.pending[key]; p != nil && p.tombstone {
				done = true
				return
			}

			// Queue the tombstone and distinguish capacity exhaustion from failure.
			err := s.putPendingLocked(broadcastFn, key, pendingClone)
			if err == nil {
				done = true
				return
			}
			if err != ErrBufferedStoreFull {
				rmErr = err
				done = true
				return
			}
		})

		// Return the completed deletion or its failure.
		if done {
			return rmErr
		}

		// Drain pending blocks to make room for the tombstone.
		if err := s.drainForCapacity(ctx); err != nil {
			return err
		}
	}
}

// StatBlock returns metadata about a block without reading its data.
func (s *BufferedStore) StatBlock(ctx context.Context, ref *BlockRef) (*BlockStat, error) {
	pending, err := s.getPending(ref)
	if err != nil {
		return nil, err
	}
	if pending != nil {
		if pending.tombstone {
			return nil, nil
		}
		return &BlockStat{
			Ref:  pending.ref.Clone(),
			Size: int64(len(pending.data)),
		}, nil
	}
	return s.inner.StatBlock(ctx, ref)
}

// Sync drains buffered blocks, then forwards the durability barrier to inner.
// Draining is owned by Sync, Flush, and backpressure inside PutBlock.
func (s *BufferedStore) Sync(ctx context.Context) (bool, error) {
	_, subtask := trace.NewTask(ctx, "hydra/block/buffered-store/sync/wait-durable")
	defer subtask.End()
	if err := s.drainAll(ctx); err != nil {
		return false, err
	}
	return s.inner.Sync(ctx)
}

// Flush drains buffered blocks through every buffered layer into the first
// unbuffered store, without its durability barrier.
func (s *BufferedStore) Flush(ctx context.Context) error {
	// Drain this buffered layer while tracing its flush operation.
	_, subtask := trace.NewTask(ctx, "hydra/block/buffered-store/flush")
	defer subtask.End()
	if err := s.drainAll(ctx); err != nil {
		return err
	}

	// Flush an inner buffered layer after draining this layer.
	if inner, ok := s.inner.(*BufferedStore); ok {
		return inner.Flush(ctx)
	}
	return nil
}

// drainForCapacity drains batches until the pending queue is within its
// configured limits.
func (s *BufferedStore) drainForCapacity(ctx context.Context) error {
	// Serialize capacity drains with other buffered writers.
	release, err := s.drainMu.Lock(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	defer release()

	// Another writer may have drained while the caller waited for drainMu.
	// A missing batch is not terminal, so the caller retries
	// the enqueue path.
	_, err = s.drainNextBatch(ctx)
	return err
}

// drainAll drains every queued block.
func (s *BufferedStore) drainAll(ctx context.Context) error {
	release, err := s.drainMu.Lock(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	defer release()
	return s.drainQueue(ctx)
}

// drainQueue writes batches until the queue is empty. Caller holds drainMu.
func (s *BufferedStore) drainQueue(ctx context.Context) error {
	for {
		drained, err := s.drainNextBatch(ctx)
		if err != nil {
			return err
		}
		if !drained {
			return nil
		}
	}
}

// logPendingShape logs the current queue depth and byte count under the
// given trace category.
func (s *BufferedStore) logPendingShape(ctx context.Context, category string) {
	// Capture the pending queue dimensions under the store state lock.
	var pending int
	var queued int
	var pendingBytes int
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pending = len(s.pending)
		queued = len(s.queue)
		pendingBytes = s.pendingBytes
	})

	// Log the captured queue dimensions in the requested trace category.
	trace.Logf(ctx, category, "pending=%d queued=%d bytes=%d", pending, queued, pendingBytes)
}

// drainNextBatch writes one batch of queued blocks, returning false when
// the queue is empty or the batch was returned for retry.
func (s *BufferedStore) drainNextBatch(ctx context.Context) (bool, error) {
	// Require a live drain context before borrowing pending blocks.
	if err := ctx.Err(); err != nil {
		return false, err
	}

	// Borrow the next queued batch under the store state lock.
	var batch *drainBatch
	var drainErr error
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Surface cancellation or a previous drain failure before borrowing.
		if drainErr = ctx.Err(); drainErr != nil {
			return
		}
		if s.drainErr != nil {
			drainErr = s.drainErr
			return
		}

		// Trace the bounded batch borrow from the pending queue.
		var subtask *trace.Task
		_, subtask = trace.NewTask(ctx, "hydra/block/buffered-store/drain/take-batch")
		batch = s.takeDrainBatchLocked(s.drainBatchEntries)
		subtask.End()
	})

	// Return a failed borrow before writing pending blocks.
	if drainErr != nil {
		return false, drainErr
	}

	// Wait for borrowed content to settle when no queued batch remains.
	if batch == nil {
		// Capture the notification for an outstanding publication.
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			if s.inFlight != 0 {
				wait = getWait()
			}
		})

		// Wait for publication completion or drain cancellation.
		if wait != nil {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-wait:
			}
			return true, nil // Retry after the borrowed publication settles.
		}
		return false, nil
	}

	// Write the borrowed block batch to the inner store.
	writeCtx, writeTask := trace.NewTask(ctx, "hydra/block/buffered-store/drain/write-batch")
	err := s.writeBatch(writeCtx, batch.entries)
	writeTask.End()

	// Complete the batch, which requeues it when the write failed.
	var pins []*bufferedPin
	var backoff time.Duration
	s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		s.completeBatchLocked(batch, err, true)
		if err == nil {
			s.writeFailures = 0
			pins = s.takeWrittenPinsLocked(batch)
		} else if ctx.Err() == nil {
			s.writeFailures++
			if !errors.Is(err, tx.ErrNotWrite) {
				backoff = drainBackoff(s.writeFailures)
			}
		}
		broadcastFn()
	})

	// Back off before returning a failed write, holding drainMu so the next
	// drain retries the batch no sooner. A read-only store refuses every
	// retry, so its refusal returns at once.
	if backoff != 0 {
		trace.Logf(ctx, "hydra/block/buffered-store/drain/write-failed", "backoff=%s err=%v", backoff, err)
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
	}

	// Move the reader pins of written roots to the inner store. A pin that
	// fails to hold poisons the buffer, since its holder relies on it.
	if err == nil {
		if err = s.acquirePins(ctx, pins); err != nil {
			s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
				s.drainErr = err
				broadcastFn()
			})
		}
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return true, ctxErr
		}
		return true, err
	}
	return true, nil
}

// drainBackoff returns the wait after n failed batch writes in a row,
// doubling from 50ms to at most 5s.
func drainBackoff(n int) time.Duration {
	return min(50*time.Millisecond<<min(n-1, 7), 5*time.Second)
}

// takeDrainBatchLocked pops the next batch from the queue, bounded by
// maxEntries when positive. Caller must hold bcast lock.
func (s *BufferedStore) takeDrainBatchLocked(maxEntries int) *drainBatch {
	// Stop borrowing batches when the pending queue is empty.
	if len(s.queue) == 0 {
		return nil
	}

	// Remove a bounded set of keys from the pending queue.
	keys := s.queue
	if maxEntries > 0 && len(keys) > maxEntries {
		keys = slices.Clone(keys[:maxEntries])
		s.queue = s.queue[maxEntries:]
	} else {
		keys = slices.Clone(keys)
		s.queue = nil
	}

	// Borrow immutable pending content for the selected queue keys.
	batch := &drainBatch{
		keys:    keys,
		entries: make([]*PutBatchEntry, 0, len(keys)),
	}
	for _, key := range keys {
		// Select queued blocks that are available for borrowing.
		pending := s.pending[key]
		if pending == nil {
			continue
		}
		if !pending.queued || pending.borrowed {
			continue
		}

		// Retain each selected block as borrowed batch content.
		pending.queued = false
		pending.borrowed = true
		batch.pending = append(batch.pending, pending)

		// Pending content is immutable after enqueue. Replacements
		// allocate a new pendingBlock. The drain borrows the same
		// content as its data bytes.
		batch.entries = append(batch.entries, &PutBatchEntry{
			Ref:       pending.ref,
			Data:      pending.data,
			Refs:      pending.refs,
			HeldRefs:  pending.heldRefs,
			RefsKnown: pending.refsKnown,
			Tombstone: pending.tombstone,
			Kind:      pending.kind,
		})
	}

	// Discard empty batches before accounting for an active borrow.
	if len(batch.entries) == 0 {
		return nil
	}

	// Account for the borrowed batch until its publication completes.
	s.inFlight++
	return batch
}

// completeBatchLocked releases immutable borrowed content after its writer has
// stopped using it. Failure restores it for retry without poisoning the buffer:
// a rejected head CAS is not a block-storage failure. drained marks a capacity
// drain, whose writes reached the inner store. A publication's writes did not,
// so a reused buffer reports only drains it made.
func (s *BufferedStore) completeBatchLocked(batch *drainBatch, err error, drained bool) {
	s.inFlight--
	var retry []string
	for _, p := range batch.pending {
		key, _ := marshalRefKey(p.ref)
		p.borrowed = false
		if err == nil {
			s.wrote = s.wrote || (drained && !p.tombstone)
			s.recordWriteLocked(key, p.ref, p.refs, p.tombstone, p.superseded)
		}

		// Release a superseded entry whether its publication wrote or failed.
		// Its successor holds the key, carries every ref it did and queues for
		// its own publication, so a failed entry is not retried.
		if p.superseded {
			p.superseded = false
			s.supersededEntries--
			s.pendingBytes -= len(p.data)
			s.pendingMetadataBytes -= p.metadataBytes
			continue
		}
		if s.pending[key] != p {
			continue
		}
		if err != nil {
			p.queued = true
			retry = append(retry, key)
		} else {
			s.pendingBytes -= len(p.data)
			s.pendingMetadataBytes -= p.metadataBytes
			delete(s.pending, key)
		}
	}
	s.queue = append(retry, s.queue...)
}

// writeBatch writes the entries to the inner store as one put batch.
func (s *BufferedStore) writeBatch(ctx context.Context, entries []*PutBatchEntry) error {
	// Skip storage writes for an empty block batch.
	if len(entries) == 0 {
		return nil
	}

	// Write the block batch while tracing the inner store operation.
	batchCtx, batchTask := trace.NewTask(ctx, "hydra/block/buffered-store/write-batch/put-block-batch")
	_, err := s.inner.PutBlockBatch(batchCtx, entries)
	batchTask.End()
	return err
}

// marshalRefKey marshals the ref into its queue key.
func marshalRefKey(ref *BlockRef) (string, error) {
	dat, err := ref.MarshalKey()
	if err != nil {
		return "", err
	}
	return string(dat), nil
}

// getPending returns the queued block for the ref, or nil.
func (s *BufferedStore) getPending(ref *BlockRef) (*pendingBlock, error) {
	// Encode the reference for a pending block lookup.
	key, err := marshalRefKey(ref)
	if err != nil {
		return nil, err
	}

	// Read pending content under the buffered store state lock.
	var pending *pendingBlock
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pending = s.pending[key]
	})
	return pending, nil
}

// getStaged returns the pending block for ref, and whether this store wrote
// ref to its inner store. Both are content this store's writer has not
// published: a drained block is stored but may still be released unreached.
func (s *BufferedStore) getStaged(ref *BlockRef) (*pendingBlock, bool, error) {
	// Encode the reference for a pending block lookup.
	key, err := marshalRefKey(ref)
	if err != nil {
		return nil, false, err
	}

	// Read pending content and the write record under the state lock.
	var pending *pendingBlock
	var written bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pending = s.pending[key]
		if pending == nil && s.written != nil {
			_, written = s.written[key]
		}
	})
	return pending, written, nil
}

// putPendingLocked queues or replaces a pending block. Caller must hold
// bcast lock.
func (s *BufferedStore) putPendingLocked(broadcastFn func(), key string, pending *pendingBlock) error {
	// Find the pending entry being replaced by this write.
	prev := s.pending[key]

	// A borrowed entry is immutable while its publication reads it, so a write
	// of the same kind queues as a successor beside it. The borrowed bytes stay
	// accounted until the publication completes. A put and a delete of one key
	// are ordered, and the successor could drain before the borrowed
	// publication wrote, so a write of the other kind waits for it instead.
	supersedes := prev != nil && prev.borrowed
	if supersedes && prev.tombstone != pending.tombstone {
		return ErrBufferedStoreFull
	}

	// Account for the previous entry content being replaced. A superseded
	// borrowed entry is not released here.
	prevBytes := 0
	prevMetadataBytes := 0
	if prev != nil && !supersedes {
		prevBytes = len(prev.data)
		prevMetadataBytes = prev.metadataBytes
	}

	// Account for the new pending block content.
	pendingBytes := 0
	if pending != nil {
		pendingBytes = len(pending.data)
	}

	// Require the replacement to fit the buffered store capacity limits.
	nextBytes := s.pendingBytes - prevBytes + pendingBytes
	nextMetadataBytes := s.pendingMetadataBytes - prevMetadataBytes + pending.metadataBytes
	if nextMetadataBytes > s.maxPendingMetadataBytes {
		return ErrBufferedStoreFull
	}
	if (prev == nil || supersedes) && s.maxPendingBlocks > 0 && len(s.pending)+s.supersededEntries >= s.maxPendingBlocks {
		return ErrBufferedStoreFull
	}
	if s.maxPendingBytes > 0 && nextBytes > s.maxPendingBytes {
		return ErrBufferedStoreFull
	}

	// Publish the replacement entry and notify waiting drainers.
	enqueue := prev == nil || !prev.queued
	if supersedes {
		prev.superseded = true
		s.supersededEntries++
	}
	pending.queued = true
	s.pending[key] = pending
	s.pendingBytes = nextBytes
	s.pendingMetadataBytes = nextMetadataBytes
	if enqueue {
		s.queue = append(s.queue, key)
		broadcastFn()
	}
	return nil
}

// bufferedMetadataSize charges reference bytes and conservative fixed object,
// slice/map, and queue overhead. This size is an admission accounting bound,
// not a claim about allocator RSS. Stop once oversized rather than overflow
// the sum.
func bufferedMetadataSize(key string, ref *BlockRef, refs []*BlockRef, limit int) int {
	size := len(key) + ref.SizeVT() + 256
	if size > limit {
		return limit + 1
	}
	for _, r := range refs {
		charge := r.SizeVT() + 128
		if charge > limit-size {
			return limit + 1
		}
		size += charge
	}
	return size
}

// HoldCompleteRoots holds roots already proved complete in the inner stage.
// It neither drains pending blocks nor creates completion proofs.
func (s *BufferedStore) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HoldCompleteRoots(ctx, s.inner, refs)
}

// _ is a type assertion.
var (
	_ StoreOps   = (*BufferedStore)(nil)
	_ RootProofs = (*BufferedStore)(nil)
)
