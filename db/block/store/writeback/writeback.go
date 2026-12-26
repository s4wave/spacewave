// Package block_store_writeback keeps every block write in a local store and
// uploads it to a remote store in the background.
//
// A write is acknowledged once the local store holds the block and a durable
// marker records it. Atomic local stores commit the marker in the same
// transaction (see kvtx.BlockMarker). Other stores, including RPC proxies,
// persist the block before its marker. A marker failure leaves an
// unacknowledged block that a repeated write queues again. Upload drains the
// markers to the remote store and clears each marker only after the remote
// store holds its block, so writes made while the remote is unreachable
// upload after it returns, across restarts. Backfill queues the blocks stored
// before a remote was chosen.
//
// A marker waits a settle age before it uploads, so a block the garbage
// collector sweeps meanwhile never reaches the remote: the upload finds the
// block gone and drops its marker.
package block_store_writeback

import (
	"bytes"
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// backfillKey is the key for the remote whose backfill completed.
const backfillKey = "backfill"

// formerPrefixes match the keys of the marker layout before the queue,
// dropped at open so the next backfill queues their blocks again.
var formerPrefixes = []string{"pending/", "target"}

// backfillBatchSize bounds the blocks one backfill marker transaction queues.
const backfillBatchSize = 256

// errScanDone stops a queue scan.
var errScanDone = errors.New("queue scan done")

// Store is a local block store whose writes queue for upload.
type Store struct {
	*MarkingStore

	// local holds every block and serves the uploads.
	local block.StoreOps
	// values holds the local block values below any ownership tracking, so
	// eviction and refill change values alone.
	values block.StoreOps
	// markers holds one marker per block awaiting upload, in the key-value
	// store that holds the blocks.
	markers kvtx.Store
	// markersID is the ID of the object store that markers views.
	markersID string
	// mtx orders upload clears, backfill queueing and enablement changes with
	// their projection into status. Block writes mark without it, inside their
	// own transactions.
	mtx csync.Mutex
	// fillMtx excludes a pass's epoch advance from a queue-before-value
	// fill window. Evict describes why the advance is the only exclusion
	// needed. Passes acquire it before evictMtx, so waiting for a fill
	// never holds the mutex that disabling uploads waits on. Foreground
	// writes do not acquire it.
	fillMtx csync.Mutex
	// evictLimit is the block limit of the next eviction batch, guarded by
	// evictMtx, as nextEvictLimit sets it. On open, the limit is
	// evictBatchStartBlocks.
	evictLimit int
	// evictMtx runs one eviction pass at a time, and disabling uploads waits
	// for the pass to end.
	evictMtx csync.Mutex
	// evictFrom is the eviction queue key the next eviction batch walks
	// from, guarded by evictMtx: where the last committed batch stopped,
	// with every entry before it walked. Entries before it are deleted, and
	// their tombstones stay in the store until it compacts them, so a walk
	// from the start of the queue would step over them again on every batch.
	// Every entry queues in a write transaction at the epoch it reads there,
	// and a pass advances the epoch before it walks, so a later entry sorts
	// at or past it. Nil walks from the start, as after an open.
	evictFrom []byte
	// bcast guards status, and wakes Upload and status watchers.
	bcast broadcast.Broadcast
	// status projects the committed markers and the upload policy.
	status Status
	// held is the queue entries the upload read corrupt, keyed by queue key,
	// guarded by bcast. The map is replaced, never changed; status.Held is
	// derived from it by setHeldLocked alone.
	held map[string]heldEntry
	// marks counts the marking transactions projected into status, guarded
	// by bcast, so an upload waiting while every entry is held reads the
	// queue again after a write, including a write of a held block.
	marks uint64
	// heldGen counts the rechecks that put held entries back, guarded by
	// bcast, so a waiting upload reads the queue again after one.
	heldGen uint64
	// heldArmed reports that the recheck timer runs, and heldDelay is its
	// last delay; both guarded by bcast.
	heldArmed bool
	heldDelay time.Duration
	// heldTimer is the running recheck timer, and heldTimerGen counts the
	// timers armed or stopped, so a callback of a stopped timer is ignored;
	// both guarded by bcast.
	heldTimer    *time.Timer
	heldTimerGen uint64
	// gen counts enablement changes, guarded by bcast. A transaction that
	// marked blocks projects them into status only if no change followed it.
	gen uint64
	// floor is a key at or before every queue entry a write transaction
	// committed or holds in flight, or nil for the queue's start. Guarded
	// by bcast. Queue scans start from it. A transaction lowers it before
	// it commits, and clear raises it to the queue's new head.
	floor []byte
	// lowered counts the transactions that lowered floor, guarded by bcast,
	// so clear raises it only when none lowered it since clear read it.
	lowered uint64
	// readsStamp is the save stamp of the last chunk of reads SaveReads
	// wrote, in Unix nanoseconds, so the next one stamps strictly after it.
	readsStamp atomic.Int64
	// indexDone closes when the context-owned index repair loop exits.
	indexDone chan struct{}
	// counted closes once the status counts the whole queue, as countRest
	// describes.
	counted chan struct{}
	// locate is the switch that skips uploading the blocks the remote already
	// holds, nil while none was set.
	locate atomic.Pointer[atomic.Bool]
	// reads bounds the upload's local reads in flight by the disk's load.
	reads *readGate
	// fills queues blocks read from the remote for their local writes.
	fills fillQueue
}

// GetStoreParts returns the local store that holds every block.
func (s *Store) GetStoreParts() []block.StorePart {
	return []block.StorePart{{Label: "local", Store: s.local}}
}

// NewStore builds a Store over local, counting the markers left by a previous
// run. Queued blocks upload at once until SetPolicy sets a settle age. values
// holds the same blocks as local without its ownership tracking.
//
// markers is the object store with ID markersID in the key-value store that
// holds the blocks of local. Atomic local stores must support kvtx.BlockMarker
// in their writing transactions. Other stores queue markers after their block
// writes succeed, before acknowledging the write.
//
// When enabled is false, writes are not queued until SetEnabled enables them.
func NewStore(
	ctx context.Context,
	local, values block.StoreOps,
	markers kvtx.Store,
	markersID string,
	enabled bool,
) (*Store, error) {
	return newStore(ctx, local, values, markers, markersID, enabled, false)
}

// NewStoreWithPacks builds a Store as NewStore does over packed, which reads
// its packahead Log before its local store. While packed diverts, its new
// values go to the Log: they get no marker, since a finalized pack is their
// upload queue entry, uploaded by a packahead Drain, and the Volume holds only
// their child lists and roots. The blocks local held before, and the cache
// fills, keep the marker path, as every write does while packed does not divert.
func NewStoreWithPacks(
	ctx context.Context,
	packed *PackedStore,
	values block.StoreOps,
	markers kvtx.Store,
	markersID string,
	enabled bool,
) (*Store, error) {
	return newStore(ctx, packed, values, markers, markersID, enabled, packed.divert)
}

// newStore builds the Store over writes, which marks only cache fills when
// divert is set.
func newStore(
	ctx context.Context,
	writes, values block.StoreOps,
	markers kvtx.Store,
	markersID string,
	enabled bool,
	divert bool,
) (*Store, error) {
	// Connect local block writes to the durable upload markers. Diverted
	// values go to their packs, which need none, so a diverting store marks
	// only its cache fills.
	s := &Store{
		local:      writes,
		values:     values,
		markers:    markers,
		markersID:  markersID,
		evictLimit: evictBatchStartBlocks,
		reads:      newReadGate(),
		counted:    make(chan struct{}),
		indexDone:  make(chan struct{}),
	}
	if block.HoldsRoots(writes) {
		s.MarkingStore = NewTxMarkingStore(writes, s, s.queue)
	} else {
		s.MarkingStore = NewMarkingStore(writes, s.queue)
	}
	if divert {
		s.MarkingStore = NewFillMarkingStore(s.MarkingStore)
	}

	// Restore the pending upload counts, eviction queue size and completed
	// backfill target.
	var pending int
	var pendingBytes, evictableBytes int64
	var target, resume []byte
	var oldest time.Time

	// A read-only open reads the same state and writes none of it.
	readOnly := readOnlyOpen.Load()
	openTx := s.writeTx
	if readOnly {
		openTx = func(ctx context.Context) (kvtx.Tx, error) { return s.markers.NewTransaction(ctx, false) }
	}
	err := kvtx.RunTransaction(ctx, !readOnly, openTx, func(ctx context.Context, tx kvtx.Tx) error {
		// Drop the former marker layout before reading the queue.
		for _, prefix := range formerPrefixes {
			if readOnly {
				break
			}
			if err := deletePrefix(ctx, tx, prefix); err != nil {
				return err
			}
		}

		// Read the completed backfill target and the eviction queue size, then
		// count the upload queue.
		pending, pendingBytes, oldest = 0, 0, time.Time{}
		var err error
		target, _, err = tx.Get(ctx, []byte(backfillKey))
		if err != nil {
			return err
		}
		evictableBytes, err = readEvictableBytes(ctx, tx)
		if err != nil {
			return err
		}

		// Count only the initial upload chunk before serving the store.
		resume = nil
		err = scanQueue(ctx, tx, nil, func(item queueItem) error {
			// Record the oldest write represented by the initial count.
			if pending == 0 {
				at, err := item.at()
				if err != nil {
					return err
				}
				oldest = at
			}

			// Leave the next entry for the bounded background count.
			if pending == openCountLimit {
				resume = bytes.Clone(item.key)
				return errScanDone
			}
			pending++
			pendingBytes += item.size()
			return nil
		})
		if errors.Is(err, errScanDone) {
			err = nil
		}
		return err
	})
	if err != nil {
		return nil, errors.Wrap(err, "count pending uploads")
	}

	// Initialize upload status from the committed marker records.
	s.status = Status{
		Enabled:        enabled,
		Pending:        pending,
		PendingBytes:   pendingBytes,
		Oldest:         oldest,
		Target:         string(target),
		EvictableBytes: evictableBytes,
	}
	if !readOnly {
		go s.rebuildEvictIndex(ctx)
	} else {
		close(s.indexDone)
	}
	if resume == nil {
		close(s.counted)
		return s, nil
	}
	go s.countRest(ctx, resume)
	return s, nil
}

// readOnlyOpen makes an open read its markers without writing them.
var readOnlyOpen atomic.Bool

// SetReadOnlyOpen makes stores opened while on is set read their markers in a
// read transaction and drop no former marker layout, so the open writes
// nothing. It is for a store that only serves reads and never uploads.
func SetReadOnlyOpen(on bool) {
	readOnlyOpen.Store(on)
}

// openCountLimit bounds the upload queue entries NewStore counts before it
// returns. A store that restarts with a long backlog, such as millions of
// blocks from an import, would otherwise count them all under its first
// write transaction and hold up every mount waiting for it. countRest counts
// the rest in the background.
const openCountLimit = 10_000

// countRetry is how long countRest waits to read a failed chunk again.
const countRetry = time.Second

// waitCounted returns once the status counts the whole queue, as countRest
// describes, or with ctx's error.
func (s *Store) waitCounted(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.counted:
		return nil
	}
}

// countRest counts the upload queue from resume, the first entry NewStore did
// not count, and adds each chunk's count to the status as it goes.
//
// Each chunk of openCountLimit entries reads in a snapshot of its own. One
// snapshot over a backlog of millions would stay open for the whole scan, and
// an open snapshot keeps a WAL store from checkpointing past it, so the log
// would grow with every write until the scan ended. The count stops at the
// queue key of its own start time: later writes sort after it, and the
// status counts them as they commit. An entry cleared before its chunk reads
// leaves the total low by one. The count feeds only the status and the
// eviction budget, which a backlog this size keeps over its bound either way.
// Every clear waits for counted: one ahead of the count would come off the
// status without the count ever adding it, leaving Pending low enough that
// Upload sleeps with entries queued. A failed read tries its chunk again, since
// a count that stops short leaves Pending low in the same way.
func (s *Store) countRest(ctx context.Context, resume []byte) {
	defer close(s.counted)
	end := queueFloor(queueTime(time.Now()))
	for resume != nil {
		// Count one chunk from resume.
		var pending int
		var pendingBytes int64
		var next []byte
		err := kvtx.RunTransaction(ctx, false, s.readTx, func(ctx context.Context, tx kvtx.Tx) error {
			pending, pendingBytes, next = 0, 0, nil
			err := scanQueue(ctx, tx, resume, func(item queueItem) error {
				// Stop at the writes whose status is already projected.
				if bytes.Compare(item.key, end) >= 0 {
					return errScanDone
				}

				// Resume the next chunk at its first uncounted entry.
				if pending == openCountLimit {
					next = bytes.Clone(item.key)
					return errScanDone
				}
				pending++
				pendingBytes += item.size()
				return nil
			})
			if errors.Is(err, errScanDone) {
				err = nil
			}
			return err
		})
		if err != nil {
			select {
			case <-ctx.Done():
				return
			//gostyle:timer backoff
			case <-time.After(countRetry):
			}
			continue
		}

		// Add the chunk to the status.
		s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			s.status.Pending += pending
			s.status.PendingBytes += pendingBytes
			broadcast()
		})
		resume = next
	}
}

// SetPolicy sets when queued blocks upload and the resident budget, waking
// Upload and budget watchers to apply it.
func (s *Store) SetPolicy(policy Policy) {
	s.reads.setPolicy(policy.MaxUploadReads, policy.UploadReadSlow)
	s.fills.setLimit(policy.FillQueueBytes)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.status.Policy != policy {
			s.status.Policy = policy
			broadcast()
		}
	})
}

// GetStatus returns the upload status and a channel closed when it changes.
func (s *Store) GetStatus() (Status, <-chan struct{}) {
	// Copy the status and its change channel.
	var status Status
	var changed <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		status, changed = s.status, getWaitCh()
	})

	// Add the read bound, which moves without a broadcast.
	status.UploadReads = s.reads.getLimit()
	return status, changed
}

// SetEnabled starts or stops queueing writes for upload.
//
// Enabling returns once every write transaction that began while queueing was
// off has ended, so a Backfill that follows lists their blocks. Disabling
// drops the queued markers, the eviction queue and the backfill target: the
// remote store no longer needs the markers, and the local store must keep the
// blocks it holds.
func (s *Store) SetEnabled(ctx context.Context, enabled bool) error {
	// Serialize upload enablement with marker mutations.
	release, err := s.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Drop pending markers and the backfill target after any eviction pass,
	// whose commits would count entries dropped here.
	if !enabled {
		releaseEvict, err := s.evictMtx.Lock(ctx)
		if err != nil {
			return err
		}
		defer releaseEvict()
	}

	// Publish upload enablement first, so a write that starts after this point
	// queues or skips by the new setting, and one in flight projects nothing.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.gen++
		s.status.Enabled = enabled
		if !enabled {
			s.status.Pending, s.status.PendingBytes = 0, 0
			s.status.EvictableBytes = 0
			s.status.Oldest = time.Time{}
			s.status.Err, s.status.Target = nil, ""
			s.setHeldLocked(nil)
		}
		broadcast()
	})

	// A write transaction ahead of this one in the store's order either marked
	// by the old setting or ends before the write below returns. Dropping the
	// markers also removes those a disabled-to-enabled race left behind.
	err = kvtx.RunTransaction(ctx, true, s.writeTx, func(ctx context.Context, tx kvtx.Tx) error {
		if enabled {
			return nil
		}
		for _, prefix := range []string{markedPrefix, queuePrefix, evictPrefix, evictIndexPrefix} {
			if err := deletePrefix(ctx, tx, prefix); err != nil {
				return err
			}
		}
		if err := tx.Delete(ctx, []byte(evictableBytesKey)); err != nil {
			return err
		}
		return tx.Delete(ctx, []byte(backfillKey))
	})
	if err != nil {
		return errors.Wrap(err, "change upload enablement")
	}
	return nil
}

// Backfill queues every block list returns for upload to target, unless a
// backfill for target already completed. Call it after enabling uploads for
// target, so the backfill and new writes together cover every block.
//
// A block the local store does not hold is skipped. The completed target is
// recorded durably, so an interrupted backfill runs again on the next call.
func (s *Store) Backfill(
	ctx context.Context,
	target string,
	list func(ctx context.Context) ([]*block.BlockRef, error),
) error {
	// Skip backfill when the selected remote target is already complete.
	status, _ := s.GetStatus()
	if status.Target == target {
		return nil
	}

	// Queue existing local blocks for the selected upload target.
	refs, err := list(ctx)
	if err != nil {
		return errors.Wrap(err, "list blocks to upload")
	}
	for batch := range slices.Chunk(refs, backfillBatchSize) {
		marks := make([]Mark, 0, len(batch))
		for _, ref := range batch {
			stat, err := s.local.StatBlock(ctx, ref)
			if err != nil {
				return errors.Wrap(err, "stat block to upload")
			}
			if stat != nil {
				marks = append(marks, Mark{Hash: ref.GetHash(), Size: max(stat.Size, 0)})
			}
		}
		if err := s.queue(ctx, marks); err != nil {
			return err
		}
	}

	// Record and publish the completed upload backfill target.
	release, err := s.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	err = kvtx.RunTransaction(ctx, true, s.writeTx, func(ctx context.Context, tx kvtx.Tx) error {
		return tx.Set(ctx, []byte(backfillKey), []byte(target))
	})
	if err != nil {
		return errors.Wrap(err, "record upload backfill")
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.status.Target = target
		broadcast()
	})
	return nil
}

// GetUploadReads returns how many local reads the upload keeps in
// flight at most.
func (s *Store) GetUploadReads() int {
	return s.reads.getLimit()
}

// UploadedBefore reports whether the remote holds every block written before
// at. A block the upload holds back as corrupt keeps its queue entry, so it
// keeps this false for every time after its write until it is repaired:
// nothing that relies on this publishes past a held block. It reads the queue's first entry from the committed markers rather than
// the status, which follows a commit, so a head read at at can be named durable
// the moment UploadedBefore returns true. A disabled store uploads nothing and
// reports false.
func (s *Store) UploadedBefore(ctx context.Context, at time.Time) (bool, error) {
	// A store that does not queue proves nothing about its blocks.
	if status, _ := s.GetStatus(); !status.Enabled {
		return false, nil
	}

	// Read the floor after the transaction opens: a clear that raised it past
	// an entry this view holds removed that entry after uploading it.
	tx, err := s.markers.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()
	floor, _ := s.readFloor()

	// Compare the first entry, which is the oldest block awaiting upload.
	uploaded := true
	err = scanQueue(ctx, tx, floor, func(item queueItem) error {
		first, err := item.at()
		if err != nil {
			return err
		}
		uploaded = !first.Before(at)
		return errScanDone
	})
	if err != nil && !errors.Is(err, errScanDone) {
		return false, err
	}
	return uploaded, nil
}

// MarkerStoreID returns the ID of the object store that holds the markers.
func (s *Store) MarkerStoreID() string {
	return s.markersID
}

// MarkBlocks queues the blocks a write stores, in the transaction that stores
// them. The queue status follows once the transaction commits.
//
// A disabled store queues nothing. SetEnabled orders itself against the
// transactions in flight, so a block stored while disabled is listed by the
// Backfill that follows enabling.
func (s *Store) MarkBlocks(ctx context.Context, tx kvtx.Tx, blocks []kvtx.BlockMark) (func(), error) {
	// Skip upload markers while queueing is disabled.
	gen, enabled := s.getEnabledGen()
	if !enabled {
		return nil, nil
	}

	// Queue the blocks at one write time.
	now := time.Now()
	marks := make([]Mark, len(blocks))
	for i, b := range blocks {
		marks[i] = Mark{Hash: b.Hash, Size: b.Size, At: now}
	}
	delta, err := queueMarks(ctx, tx, marks)
	if err != nil {
		return nil, errors.Wrap(err, "queue block upload")
	}
	if delta.added != 0 {
		s.lowerFloor(delta.oldest)
	}

	// Project the delta once the transaction committed, when its evictable
	// bytes are final. A delta of nothing wakes no watcher.
	return func() {
		if delta.added != 0 || delta.evictable != 0 {
			s.applyQueued(gen, *delta)
		}
	}, nil
}

// queue queues blocks for upload in one transaction of their own, as a
// backfill does for blocks that are stored already.
//
// A disabled store skips the lock. The check repeats under the lock so a call
// racing SetEnabled(false) cannot queue after the queue is dropped.
func (s *Store) queue(ctx context.Context, marks []Mark) error {
	// Skip upload markers while queueing is disabled.
	if !s.isEnabled() {
		return nil
	}

	// Serialize marker writes and recheck upload enablement.
	release, err := s.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	gen, enabled := s.getEnabledGen()
	if !enabled {
		return nil
	}

	// Queue the markers in one write transaction.
	var delta *queueDelta
	err = kvtx.RunTransaction(ctx, true, s.writeTx, func(ctx context.Context, tx kvtx.Tx) error {
		var err error
		delta, err = queueMarks(ctx, tx, marks)
		if err == nil && delta.added != 0 {
			s.lowerFloor(delta.oldest)
		}
		return err
	})
	if err != nil {
		return errors.Wrap(err, "queue block upload")
	}
	s.applyQueued(gen, *delta)
	return nil
}

// lowerFloor lowers the queue floor to the entries written at oldest, inside
// the transaction that queues them, so no scan that starts after the commit
// passes them.
func (s *Store) lowerFloor(oldest time.Time) {
	key := queueFloor(oldest)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.floor != nil && bytes.Compare(key, s.floor) < 0 {
			s.floor = key
		}
		s.lowered++
	})
}

// readFloor returns the queue floor and the count of transactions that
// lowered it.
func (s *Store) readFloor() ([]byte, uint64) {
	var floor []byte
	var lowered uint64
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		floor, lowered = s.floor, s.lowered
	})
	return floor, lowered
}

// applyQueued projects blocks queued by a committed transaction into the
// status and wakes Upload, unless queueing was enabled or disabled since the
// transaction marked them: the change dropped or rebuilt the status.
func (s *Store) applyQueued(gen uint64, delta queueDelta) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore a transaction that predates the latest enable or disable.
		if s.gen != gen || !s.status.Enabled {
			return
		}
		if delta.added != 0 && (s.status.Pending <= 0 || delta.oldest.Before(s.status.Oldest)) {
			s.status.Oldest = delta.oldest
		}
		s.status.Pending += delta.added
		s.status.PendingBytes += delta.addedBytes
		s.status.EvictableBytes += delta.evictable
		s.marks++
		broadcast()
	})
}

// clear removes the markers of uploaded blocks and queues them for eviction at
// the current epoch.
//
// A dropped block written again since the batch read it keeps its marker: the
// write changed the queue entry's value, and the block is on the local store
// alone.
//
// The batch clears in transactions of at most ClearBatch.MaxBlocks entries,
// each holding the writer for about ClearBatch.Hold at most, as SetClearBatch
// sets them: a change of the hold applies from the next transaction, and one
// of the block bound from the next prefetch window. A transaction the store
// reports busy is retried in place after a backoff, as kvtx.RetryBusy
// describes, since the blocks are already on the remote. Another failure leaves
// the entries after the last commit queued, so they upload again, which the
// remote keeps as another copy.
func (s *Store) clear(ctx context.Context, batch []pendingBlock) error {
	for len(batch) != 0 {
		// Read what the clears read before taking any lock, so the reads
		// under the writer find their pages cached.
		window := batch[:min(len(batch), loadClearBatch().MaxBlocks)]
		batch = batch[len(window):]
		s.prefetchClear(ctx, window)

		// Clear the window in transactions that each hold the writer briefly,
		// waiting out a store that reports itself busy.
		for len(window) != 0 {
			var n int
			err := kvtx.RetryBusy(ctx, func() error {
				var err error
				n, err = s.clearSome(ctx, window)
				return err
			})
			if err != nil {
				return err
			}
			window = window[n:]
		}
	}
	return nil
}

// clearSome clears the batch's leading entries in one transaction, as many as
// the hold in force admits and at least one, and returns how many it cleared.
func (s *Store) clearSome(ctx context.Context, batch []pendingBlock) (int, error) {
	// Read whether refused entries are retried once for the transaction.
	retryRefused := evictRefusedRetry.Load()

	// Clear with background admission: the upload is deferrable work. The
	// writers that block on mtx while a clear waits are a backfill, a
	// change of enabled and the marking store of a store that cannot mark
	// in its own transaction. A store that marks in the write's transaction
	// takes no mtx.
	ctx = block.WithBackground(ctx)

	// Serialize uploaded marker removal with queue status updates.
	release, err := s.mtx.Lock(ctx)
	if err != nil {
		return 0, err
	}
	defer release()

	// Remove uploaded block markers, count their cleared bytes, and read the
	// write time of the queue's new head.
	var taken, cleared, uploaded int
	var clearedBytes, uploadedBytes, queuedBytes int64
	var oldest time.Time
	var head []byte
	var lowered uint64

	// Read the hold in force for this transaction.
	hold := loadClearBatch().Hold
	err = kvtx.RunTransaction(ctx, true, s.writeTx, func(ctx context.Context, tx kvtx.Tx) error {
		// The writer is held from here.
		held := time.Now()

		// Delete the markers still queued, counting what they held, and queue
		// the uploaded blocks for eviction.
		epoch, err := readEpoch(ctx, tx)
		if err != nil {
			return err
		}
		taken, cleared, uploaded, clearedBytes, uploadedBytes, queuedBytes = 0, 0, 0, 0, 0, 0
		for _, pending := range batch {
			// Commit once the writer was held for the hold, leaving the rest
			// to the next transaction.
			if taken != 0 && time.Since(held) >= hold {
				break
			}
			taken++
			value, found, err := tx.Get(ctx, pending.queueKey)
			if err != nil {
				return err
			}
			if !found || (pending.dropped && !bytes.Equal(value, pending.value)) {
				continue
			}
			if err := tx.Delete(ctx, pending.queueKey); err != nil {
				return err
			}
			if err := tx.Delete(ctx, pending.markedKey); err != nil {
				return err
			}
			// A reservation made while refusal retry was on, or by a refusal,
			// survives a later disable. A marker without one still uses the
			// off policy, which leaves an absent block unqueued.
			var reserved bool
			if pending.dropped && !retryRefused {
				reserved, err = tx.Exists(ctx, evictIndexKey(pending.ref.GetHash()))
				if err != nil {
					return err
				}
			}
			if !pending.dropped || retryRefused || reserved {
				added, err := queueEvict(ctx, tx, epoch, pending.ref.GetHash(), pending.size, false)
				if err != nil {
					return err
				}
				queuedBytes += added
			}
			if !pending.dropped {
				uploaded++
				uploadedBytes += pending.size
			}
			cleared++
			clearedBytes += pending.size
		}
		if err := addEvictableBytes(ctx, tx, queuedBytes); err != nil {
			return err
		}

		// Read the new queue head's write time from the floor. The store
		// orders write transactions, so every transaction that lowered the
		// floor before this read committed or discarded already.
		var floor []byte
		floor, lowered = s.readFloor()
		oldest, head = time.Time{}, []byte(queueEnd)
		err = scanQueue(ctx, tx, floor, func(item queueItem) error {
			at, err := item.at()
			if err != nil {
				return err
			}
			oldest, head = at, queueFloor(at)
			return errScanDone
		})
		if errors.Is(err, errScanDone) {
			return nil
		}
		return err
	})
	if err != nil {
		return 0, errors.Wrap(err, "clear uploaded blocks")
	}

	// Publish the remaining upload queue and clear its last failure.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Apply the cleared counts and the new head, then wake watchers.
		s.status.Pending -= cleared
		s.status.PendingBytes -= clearedBytes
		s.status.Uploaded += int64(uploaded)
		s.status.UploadedBytes += uploadedBytes
		s.status.EvictableBytes += queuedBytes
		s.status.Oldest = oldest

		// Retain a floor lowered by a writer since this clear read it.
		if s.lowered == lowered || (s.floor != nil && bytes.Compare(head, s.floor) < 0) {
			s.floor = head
		}
		broadcast()
	})
	return taken, nil
}

// prefetchClear reads the keys clear reads, in a read transaction that holds
// no lock. It only warms the store's cache, so a failure is ignored and leaves
// clear to read the pages itself.
func (s *Store) prefetchClear(ctx context.Context, batch []pendingBlock) {
	_ = kvtx.RunTransaction(ctx, false, s.readTx, func(ctx context.Context, tx kvtx.Tx) error {
		// Read the epoch and each pending block's queue, marked and evict
		// keys: the leaves clear reads, deletes and inserts into.
		epoch, err := readEpoch(ctx, tx)
		if err != nil {
			return err
		}
		for _, pending := range batch {
			if _, _, err := tx.Get(ctx, pending.queueKey); err != nil {
				return err
			}
			if _, err := tx.Exists(ctx, pending.markedKey); err != nil {
				return err
			}
			if _, err := tx.Exists(ctx, evictKey(epoch, pending.ref.GetHash())); err != nil {
				return err
			}
		}

		// Read the resident count and the head of the queue.
		if _, err := readEvictableBytes(ctx, tx); err != nil {
			return err
		}
		floor, _ := s.readFloor()
		return scanQueue(ctx, tx, floor, func(queueItem) error { return errScanDone })
	})
}

// SetError records an upload failure in the status, such as a remote store
// that cannot be opened. The next successful batch clears it.
func (s *Store) SetError(err error) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.status.Err = err
		broadcast()
	})
}

// isEnabled reports whether writes are queued for upload.
func (s *Store) isEnabled() bool {
	var enabled bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		enabled = s.status.Enabled
	})
	return enabled
}

// getEnabledGen reports whether writes are queued for upload, and the count of
// enablement changes that setting follows.
func (s *Store) getEnabledGen() (uint64, bool) {
	var gen uint64
	var enabled bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		gen, enabled = s.gen, s.status.Enabled
	})
	return gen, enabled
}

// readTx opens a read transaction on the marker store.
func (s *Store) readTx(ctx context.Context) (kvtx.Tx, error) {
	return s.markers.NewTransaction(ctx, false)
}

// writeTx opens a write transaction on the marker store.
func (s *Store) writeTx(ctx context.Context) (kvtx.Tx, error) {
	return s.markers.NewTransaction(ctx, true)
}

// _ is a type assertion
var (
	_ block.StoreOps   = (*Store)(nil)
	_ block.StoreParts = (*Store)(nil)
	_ kvtx.BlockMarker = (*Store)(nil)
)
