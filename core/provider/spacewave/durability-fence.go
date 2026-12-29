package provider_spacewave

import (
	"context"
	"time"

	"github.com/pkg/errors"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
)

// DurabilityFenceStatus reports whether a Spacewave Cloud block store holds
// every local dirty block, pending SharedObject publication, and linked-file
// chunk durably on its remote storage target.
type DurabilityFenceStatus struct {
	// Settled is true only when every dirty cache block, pending publication,
	// in-flight cache write, and linked-file chunk is durably stored remotely
	// with zero held or failed uploads.
	Settled bool
	// CatalogSequence is the cloud packfile manifest sequence confirmed by the
	// local sync controller, or zero for a BYO writeback placement.
	CatalogSequence uint64
	// DirtyPendingBytes is the number of bytes waiting in the dirty upload
	// queue or BYO writeback store.
	DirtyPendingBytes int64
	// DirtyPendingCount is the number of dirty blocks or BYO writeback blocks
	// waiting to upload.
	DirtyPendingCount int
	// PendingPublications is the number of mounted SharedObject hosts with
	// unpublished checkpoints or operations waiting on the cloud.
	PendingPublications int
	// LinkedPendingCount is the number of linked-file chunks waiting in the
	// linked upload lane.
	LinkedPendingCount int
	// LinkedReconciling is true when the linked lane has a reconcile due or
	// running to verify every indexed linked chunk against the cloud catalog.
	LinkedReconciling bool
	// FlushErr is the last non-cancellation error recorded by the dirty sync
	// controller or BYO writeback store, including *heldError for corrupt
	// dirty blocks.
	FlushErr error
	// LinkedErr is the last non-cancellation error recorded by the linked
	// upload lane.
	LinkedErr error
}

// CheckDurabilityFence inspects whether every local dirty block, pending
// SharedObject publication, and linked-file chunk of this block store is
// durably stored remotely without starting new network uploads. It fails
// closed with ErrDurabilityFenceUnavailable when the store has neither a
// cloud sync controller nor an enabled BYO writeback store.
func (b *BlockStore) CheckDurabilityFence(ctx context.Context) (DurabilityFenceStatus, error) {
	if b == nil {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}
	if b.syncer != nil {
		return b.syncer.CheckDurabilityFence(ctx)
	}
	if b.wb != nil {
		return checkWritebackDurabilityFence(b.wb)
	}
	return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
}

// WaitDurabilityFence flushes dirty blocks and pending SharedObject
// publications, drains and reconciles the linked upload lane, and waits until
// every block is durably stored remotely. It fails closed on any upload error,
// held corrupt block, context cancellation, or unconfigured/disabled store.
func (b *BlockStore) WaitDurabilityFence(ctx context.Context) (DurabilityFenceStatus, error) {
	if b == nil {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}
	if b.syncer != nil {
		return b.syncer.WaitDurabilityFence(ctx)
	}
	if b.wb != nil {
		return waitWritebackDurabilityFence(ctx, b.wb)
	}
	return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
}

// CheckDurabilityFence inspects remote upload durability for a mounted
// SharedObject block store without mounting an unmounted store. It fails
// closed with ErrDurabilityFenceUnavailable when the account is unconfigured
// or the store is not mounted.
func (a *ProviderAccount) CheckDurabilityFence(ctx context.Context, sharedObjectID string) (DurabilityFenceStatus, error) {
	bs, release, err := a.retainMountedBlockStore(sharedObjectID)
	if err != nil {
		return DurabilityFenceStatus{}, err
	}
	defer release()
	return bs.CheckDurabilityFence(ctx)
}

// WaitDurabilityFence flushes and verifies remote upload durability for a
// mounted SharedObject block store without mounting an unmounted store. It
// fails closed with ErrDurabilityFenceUnavailable when the account is
// unconfigured or the store is not mounted.
func (a *ProviderAccount) WaitDurabilityFence(ctx context.Context, sharedObjectID string) (DurabilityFenceStatus, error) {
	bs, release, err := a.retainMountedBlockStore(sharedObjectID)
	if err != nil {
		return DurabilityFenceStatus{}, err
	}
	defer release()
	return bs.WaitDurabilityFence(ctx)
}

// retainMountedBlockStore pins an already-mounted block store for the caller
// without starting a new mount for an unmounted SharedObject.
func (a *ProviderAccount) retainMountedBlockStore(sharedObjectID string) (*BlockStore, func(), error) {
	// Fail closed when the account or SharedObject ID is missing or unmounted.
	if a == nil || a.bstores == nil || sharedObjectID == "" {
		return nil, nil, ErrDurabilityFenceUnavailable
	}
	blockStoreID := SobjectBlockStoreID(sharedObjectID)
	if _, ok := a.bstores.GetKey(blockStoreID); !ok {
		return nil, nil, ErrDurabilityFenceUnavailable
	}

	// Retain a reference so the tracker stays mounted across the fence call,
	// dropping it immediately if the store unmounted between GetKey and AddKeyRef.
	tkrRef, tkr, existed := a.bstores.AddKeyRef(blockStoreID)
	if !existed || tkr == nil {
		tkrRef.Release()
		return nil, nil, ErrDurabilityFenceUnavailable
	}
	bs := tkr.bstoreCtr.GetValue()
	if bs == nil {
		tkrRef.Release()
		return nil, nil, ErrDurabilityFenceUnavailable
	}
	return bs, tkrRef.Release, nil
}

// CheckDurabilityFence inspects whether the dirty upload queue, pending
// SharedObject publications, held corrupt blocks, in-flight cache writes, and
// linked-file upload lane are all settled without running network uploads.
func (s *syncController) CheckDurabilityFence(ctx context.Context) (DurabilityFenceStatus, error) {
	status, _, _, err := s.checkDurabilityFence(ctx)
	return status, err
}

// WaitDurabilityFence flushes dirty cache blocks and pending SharedObject
// publications via FlushNow, drains and reconciles the linked upload lane, and
// confirms both lanes are simultaneously settled before returning. It fails
// closed on any upload error, held corrupt block, or context cancellation.
func (s *syncController) WaitDurabilityFence(ctx context.Context) (DurabilityFenceStatus, error) {
	// Fail closed when the sync controller lacks its durable queue store.
	if s == nil || s.store == nil {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}

	// Flush both lanes and re-verify quiescence until settled or failed.
	for {
		// Record the publication generation before flushing so a stalled
		// closing host waits for change instead of spinning.
		var pubGenBefore uint64
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			pubGenBefore = s.publicationGen
		})

		// Flush dirty blocks and pending SharedObject publications first.
		if err := s.FlushNow(ctx); err != nil {
			status, _, _, _ := s.checkDurabilityFence(context.WithoutCancel(ctx))
			status.Settled = false
			if status.FlushErr == nil && !isCallerContextError(ctx, err) {
				status.FlushErr = err
			}
			return status, err
		}

		// Drain and reconcile the linked-file upload lane next.
		if s.linked != nil {
			if err := s.linked.flush(ctx); err != nil {
				status, _, _, _ := s.checkDurabilityFence(context.WithoutCancel(ctx))
				status.Settled = false
				if status.LinkedErr == nil && !isCallerContextError(ctx, err) {
					status.LinkedErr = err
				}
				return status, err
			}
		}

		// Confirm both lanes and all write guards are simultaneously settled.
		status, pubGenAfter, writeObserved, err := s.checkDurabilityFence(ctx)
		if err != nil {
			return status, err
		}
		if status.Settled {
			return status, nil
		}
		if status.FlushErr != nil {
			return status, status.FlushErr
		}
		if status.LinkedErr != nil {
			return status, status.LinkedErr
		}
		if err := ctx.Err(); err != nil {
			return status, err
		}

		// Wait for an in-flight cache write to finish before retrying.
		if s.writing.Load() != 0 {
			if err := s.waitWritingIdle(ctx); err != nil {
				return status, err
			}
			continue
		}

		// Wait on publication changes when FlushNow already ran against this
		// exact generation, such as a closing SharedObject host.
		if !writeObserved &&
			status.DirtyPendingCount == 0 &&
			status.LinkedPendingCount == 0 &&
			!status.LinkedReconciling &&
			status.PendingPublications > 0 &&
			pubGenAfter == pubGenBefore {
			if err := s.waitPublicationChange(ctx, pubGenAfter); err != nil {
				return status, err
			}
		}
	}
}

// checkDurabilityFence inspects the dirty queue, pending publications,
// in-flight writes, held corrupt blocks, and linked lane without performing
// network uploads. It returns the status, the observed publication generation,
// and whether a concurrent cache write or write-count change was observed.
func (s *syncController) checkDurabilityFence(ctx context.Context) (DurabilityFenceStatus, uint64, bool, error) {
	// Fail closed when the sync controller lacks its durable queue store.
	if s == nil || s.store == nil {
		return DurabilityFenceStatus{}, 0, false, ErrDurabilityFenceUnavailable
	}

	// Capture the write counter before reading the durable queue so a
	// concurrent cache write cannot slip past the snapshot.
	var writesBefore uint64
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		writesBefore = s.writes
	})

	// Read the durable dirty queue summary and lowest queued sequence in one
	// read transaction.
	var (
		dirtyState *PendingUploadState
		watermark  uploadWatermark
	)
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) { return s.store.NewTransaction(ctx, false) },
		func(ctx context.Context, tx kvtx.Tx) error {
			// Load the pending summary and oldest queued sequence together.
			var err error
			dirtyState, err = readPendingUploadState(ctx, tx)
			if err != nil {
				return err
			}
			watermark, err = readUploadWatermark(ctx, tx)
			return err
		},
	)
	if err != nil {
		return DurabilityFenceStatus{}, 0, false, errors.Wrap(err, "read dirty upload queue")
	}

	// Read the confirmed cloud catalog sequence when a manifest is attached.
	var catalogSeq uint64
	if s.mfst != nil {
		catalogSeq, err = s.mfst.GetLastPullSequence(ctx)
		if err != nil {
			return DurabilityFenceStatus{}, 0, false, errors.Wrap(err, "read cloud catalog sequence")
		}
	}

	// Snapshot in-memory flush errors, held blocks, publications, and writes.
	var (
		writesAfter  uint64
		pubCount     int
		pubGen       uint64
		holdCount    int
		holdSince    time.Time
		lastFlushErr error
	)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Copy controller state guarded by bcast in one lock acquisition.
		writesAfter = s.writes
		pubCount = len(s.publications)
		pubGen = s.publicationGen
		holdCount = len(s.hold.blocks)
		holdSince = s.hold.since
		lastFlushErr = s.lastFlushErr
	})

	// Derive the dirty-lane error, preferring an explicit flush error and
	// falling back to a held-block error whenever corrupt blocks remain held.
	flushErr := lastFlushErr
	if flushErr == nil && holdCount != 0 {
		flushErr = &heldError{count: holdCount, since: holdSince}
	}

	// Snapshot the linked lane upload, reconcile, and error state.
	linkedSettled := true
	var linkedStatus linkedLaneStatus
	if s.linked != nil {
		linkedStatus = s.linked.status()
		linkedSettled = linkedStatus.settled
	}

	// Assemble the durability status and report settled only when every lane
	// and write guard is simultaneously clear.
	dirtyEmpty := dirtyState.GetCount() == 0 && watermark.low > watermark.last
	writeObserved := s.writing.Load() != 0 || writesAfter != writesBefore
	status := DurabilityFenceStatus{
		CatalogSequence:     catalogSeq,
		DirtyPendingBytes:   dirtyState.GetSizeBytes(),
		DirtyPendingCount:   int(dirtyState.GetCount()), //nolint:gosec // count is bounded by stored queue records, far below MaxInt.
		PendingPublications: pubCount,
		LinkedPendingCount:  linkedStatus.pending,
		LinkedReconciling:   linkedStatus.reconcile || linkedStatus.reconciling,
		FlushErr:            flushErr,
		LinkedErr:           linkedStatus.lastErr,
	}
	status.Settled = dirtyEmpty &&
		!writeObserved &&
		pubCount == 0 &&
		holdCount == 0 &&
		flushErr == nil &&
		linkedSettled &&
		linkedStatus.lastErr == nil
	return status, pubGen, writeObserved, nil
}

// isCallerContextError reports whether err was caused by ctx itself ending.
func isCallerContextError(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

// recordFlushResult stores the last non-cancellation flush outcome under bcast.
func (s *syncController) recordFlushResult(ctx context.Context, err error) {
	// Ignore cancellation caused by the caller context ending so a bounded
	// flush attempt does not overwrite or clear the controller flush error.
	if isCallerContextError(ctx, err) {
		return
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.lastFlushErr = err
		broadcast()
	})
}

// waitWritingIdle blocks until no cache write is in flight or ctx ends.
func (s *syncController) waitWritingIdle(ctx context.Context) error {
	// Register as a waiter before checking writing so BeginWrite end cannot
	// miss the wake.
	s.writingWaiters.Add(1)
	defer s.writingWaiters.Add(-1)
	for {
		var changed <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			changed = getWait()
		})
		if s.writing.Load() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// waitPublicationChange blocks until s.publicationGen advances past gen,
// s.publications becomes empty, or ctx ends.
func (s *syncController) waitPublicationChange(ctx context.Context, gen uint64) error {
	for {
		var ready bool
		var changed <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			ready = s.publicationGen != gen || len(s.publications) == 0
			changed = getWait()
		})
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// checkWritebackDurabilityFence converts a BYO writeback store status into a
// fail-closed DurabilityFenceStatus.
func checkWritebackDurabilityFence(wb *block_store_writeback.Store) (DurabilityFenceStatus, error) {
	if wb == nil {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}
	status, _ := wb.GetStatus()
	return writebackDurabilityStatus(status)
}

// waitWritebackDurabilityFence waits for a BYO writeback store to upload every
// queued block and fails closed on upload errors, held blocks, disabled
// queueing, or context cancellation.
func waitWritebackDurabilityFence(ctx context.Context, wb *block_store_writeback.Store) (DurabilityFenceStatus, error) {
	// Fail closed when the writeback store is missing.
	if wb == nil {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}

	// Follow status broadcasts until the writeback queue drains or fails.
	for {
		status, changed := wb.GetStatus()
		out, err := writebackDurabilityStatus(status)
		if err != nil {
			return out, err
		}
		if out.Settled {
			return out, nil
		}
		if status.Err != nil {
			return out, status.Err
		}
		if status.Held != nil && status.Pending <= status.Held.Count {
			return out, status.Held
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-changed:
		}
	}
}

// writebackDurabilityStatus translates a writeback Status snapshot into a
// DurabilityFenceStatus, failing closed when queueing is disabled.
func writebackDurabilityStatus(status block_store_writeback.Status) (DurabilityFenceStatus, error) {
	// A disabled writeback store proves nothing about its blocks.
	if !status.Enabled {
		return DurabilityFenceStatus{}, ErrDurabilityFenceUnavailable
	}

	// Report pending counts, held or upload errors, and settled status.
	flushErr := status.Err
	if flushErr == nil && status.Held != nil {
		flushErr = status.Held
	}
	out := DurabilityFenceStatus{
		DirtyPendingBytes: status.PendingBytes,
		DirtyPendingCount: status.Pending,
		FlushErr:          flushErr,
	}
	out.Settled = status.Pending == 0 && status.Err == nil && status.Held == nil
	return out, nil
}
