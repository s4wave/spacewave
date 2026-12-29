package provider_spacewave

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"math"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
)

// pendingUploadMutationLimit bounds two records per block plus the summary.
// This limit fits the OPFS engine's 4096-record transaction contract.
const pendingUploadMutationLimit = 1024

// pendingUploadStateKey is the key for the summary committed with every queue
// mutation.
const pendingUploadStateKey = "sync/pending"

// pendingUploadOrderPrefix is the key prefix for complete blocks stored by
// insertion sequence.
const pendingUploadOrderPrefix = "dirty-order/"

// readPendingUploadState reads committed accounting, or a new empty queue.
// An unaccounted existing queue is left intact and reported as an error.
func readPendingUploadState(ctx context.Context, tx kvtx.Tx) (*PendingUploadState, error) {
	// Read the durable summary without scanning the pending records.
	data, found, err := tx.Get(ctx, []byte(pendingUploadStateKey))
	if err != nil {
		return nil, err
	}
	state := &PendingUploadState{}
	if found {
		if err := state.UnmarshalVT(data); err != nil {
			return nil, errors.Wrap(err, "decode pending upload state")
		}
		return state, nil
	}

	// Refuse to silently discard pending bytes from an incompatible saved store.
	iter := tx.Iterate(ctx, []byte("dirty/"), true, false)
	defer iter.Close()
	if iter.Next() {
		return nil, errors.New("pending upload records have no queue summary")
	}
	return state, iter.Err()
}

// uploadWatermark is the upload queue's positions at one read.
type uploadWatermark struct {
	// epoch identifies the queue the positions belong to.
	epoch uint64
	// last is the highest insertion sequence assigned.
	last uint64
	// low is the lowest queued insertion sequence, or last+1 when the queue
	// is empty. Every insertion below low has been uploaded.
	low uint64
}

// readUploadWatermark reads the queue's last sequence and its lowest queued
// insertion: one summary read and one ordered-index seek.
func readUploadWatermark(ctx context.Context, tx kvtx.Tx) (uploadWatermark, error) {
	// Read the last assigned position from the summary.
	state, err := readPendingUploadState(ctx, tx)
	if err != nil {
		return uploadWatermark{}, err
	}
	mark := uploadWatermark{epoch: state.GetEpoch(), last: state.GetLastSequence(), low: state.GetLastSequence() + 1}

	// Read the first queued position from the ordered index.
	iter := tx.Iterate(ctx, []byte(pendingUploadOrderPrefix), true, false)
	defer iter.Close()
	if iter.Next() {
		key := iter.Key()
		if len(key) != len(pendingUploadOrderPrefix)+8 {
			return uploadWatermark{}, errors.New("invalid pending upload sequence key")
		}
		mark.low = binary.BigEndian.Uint64(key[len(pendingUploadOrderPrefix):])
	}
	return mark, iter.Err()
}

// markCache wraps the local cache with the upload queue's markers. writes
// marks every write, for the overlay; fills marks only cache fills, for the
// Session fills of blocks a peer served, which the cloud may lack. Every
// block either one stores joins the queue, so uploadsSettled reports the
// cache settled only once the cloud holds all of them. A marked block the
// cloud already holds is dropped at flush by one catalog probe, with no
// upload.
//
// With a queueID, the Volume that stores a block queues it in the same
// transaction (MarkBlocks), so no read of the queue sees the block stored and
// unqueued. A write that reaches no such Volume, and every write without a
// queueID, is queued after it by MarkDirty.
func (s *syncController) markCache(upper block.StoreOps) (writes, fills *block_store_writeback.MarkingStore) {
	writes = block_store_writeback.NewMarkingStore(upper, s.MarkDirty)
	if s.queueID != "" {
		writes = block_store_writeback.NewTxMarkingStore(upper, s, s.MarkDirty)
	}
	return writes, block_store_writeback.NewFillMarkingStore(writes)
}

// MarkerStoreID returns the ID of the object store that holds the upload
// queue.
func (s *syncController) MarkerStoreID() string {
	return s.queueID
}

// MarkBlocks queues the blocks a cache write stores, in the Volume
// transaction that stores them. It must not commit or discard tx. The
// projection follows once the transaction committed.
func (s *syncController) MarkBlocks(ctx context.Context, tx kvtx.Tx, blocks []kvtx.BlockMark) (func(), error) {
	// Queue the blocks at one write time.
	now := time.Now()
	marks := make([]block_store_writeback.Mark, len(blocks))
	for i, b := range blocks {
		marks[i] = block_store_writeback.Mark{Hash: b.Hash, Size: b.Size, At: now}
	}
	state, err := markPendingUploads(ctx, tx, marks)
	if err != nil {
		return nil, errors.Wrap(err, "retain pending block")
	}
	return func() { s.projectMarked(state, marks) }, nil
}

// uploadsSettled reports whether the cloud holds every block written to the
// local cache: the upload queue and the linked lane hold nothing. It gates
// attested roots (block.NewWriteCacheOverlay): a root attested on a
// cloud block holds nothing locally, so a block of its tree only the cache
// has would be lost to the collector. A cache fill is queued too, so the gate
// stays closed until the queue drains.
//
// A closed gate first acknowledges the queued blocks the catalog already
// holds (settleDuplicates), then reads the gate again. A root move writes its
// entry blocks and queues them again, also when the cloud holds them, so
// without that the queue the gate waits on would refill before every retry.
// Cost: one summary read and one ordered index seek per root move the cache
// refused, and settleDuplicates when the queue holds blocks.
func (s *syncController) uploadsSettled(ctx context.Context) (bool, error) {
	// Read the gate, and settle the duplicates when it is closed.
	settled, err := s.readUploadsSettled(ctx)
	if err != nil || settled {
		return settled, err
	}
	if ok, err := s.settleDuplicates(ctx); err != nil || !ok {
		return false, err
	}
	return s.readUploadsSettled(ctx)
}

// settleDuplicatesLimit bounds the queued blocks settleDuplicates reads. A
// refused root move queues its own entries again, a few blocks; a longer queue
// holds new blocks that wait on an upload anyway.
const settleDuplicatesLimit = 64

// settleDuplicates acknowledges the queued blocks a resident pack index of the
// catalog holds, as a flush acknowledges the duplicates it finds, and reports
// whether it acknowledged every queued block. It runs on the root move path,
// under the caller's root locks, so it waits on no flush and no network: it
// gives up while a flush runs (that flush drains the queue), when more than
// settleDuplicatesLimit blocks are queued (they are new and need an upload),
// and leaves queued each block no resident index holds. A block the catalog
// lacks is therefore never acknowledged.
//
// Cost: one queue read of at most settleDuplicatesLimit+1 records, one filter
// test per catalog pack and queued block, an index search per open matching
// reader, and one queue write when any block is held. The write waits on
// dirtyMtx, held only for one marking transaction.
func (s *syncController) settleDuplicates(ctx context.Context) (bool, error) {
	// Give up while a flush runs.
	if !s.flushMtx.TryLock() {
		return false, nil
	}
	defer s.flushMtx.Unlock()

	// Read the queue, giving up when it holds more than the limit.
	page, err := s.scanDirtyPage(ctx, 0, math.MaxUint64, settleDuplicatesLimit+1)
	if err != nil || len(page) == 0 || len(page) > settleDuplicatesLimit {
		return false, err
	}

	// Probe the queued blocks against a dedup view held until the queue
	// drops the duplicates.
	refs := make([]*block.BlockRef, len(page))
	for i, b := range page {
		refs[i] = block.NewBlockRef(b.hash)
	}
	view, release := s.probes.acquire(s.lower)
	defer release()
	held := view.GetBlockExistsResident(refs)

	// Acknowledge the blocks a resident index holds.
	var acked []dirtyCandidate
	for i, b := range page {
		if held[i] {
			acked = append(acked, b)
		}
	}
	if len(acked) == 0 {
		return false, nil
	}
	if err := s.cleanupDirtyCandidates(ctx, acked); err != nil {
		return false, err
	}
	return len(acked) == len(page), nil
}

// readUploadsSettled reads AttestSettled in a transaction of its own.
func (s *syncController) readUploadsSettled(ctx context.Context) (bool, error) {
	tx, err := s.store.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()
	return s.AttestSettled(ctx, tx)
}

// AttestSettled reports uploadsSettled from tx, a view of the queue's object
// store. The Volume calls it inside the transaction that lands an attested
// root, so no cache write commits between the read and the root. The linked
// lane is read from memory: its chunks live in their files, which the cache's
// collector never frees.
//
// It also refuses while a cache write other than the caller's is in flight. A
// write that reaches no Volume transaction stores its block unqueued and is
// queued by MarkDirty after it, so the queue alone would read settled in
// between. Cost: one atomic load; a write in flight refuses an attest that
// the queue it is about to fill would refuse a moment later.
func (s *syncController) AttestSettled(ctx context.Context, tx kvtx.Tx) (bool, error) {
	// Refuse while another cache write is in flight. The Land's own write
	// carries this gate's request, and its count is its own.
	writing := s.writing.Load()
	if req := kvtx.GetBlockMarkRequest(ctx); req != nil && req.GetMarker() == kvtx.BlockMarker(s) {
		writing--
	}
	if writing != 0 {
		return false, nil
	}

	// Refuse while the linked lane holds chunks.
	if s.linked != nil && !s.linked.settled() {
		return false, nil
	}

	// Read the queue's positions: it is empty when no insertion is queued.
	mark, err := readUploadWatermark(ctx, tx)
	if err != nil {
		return false, err
	}
	return mark.low > mark.last, nil
}

// BeginWrite counts a cache write as in flight until end, for AttestSettled.
func (s *syncController) BeginWrite() (end func()) {
	s.writing.Add(1)
	return func() {
		if s.writing.Add(-1) == 0 && s.writingWaiters.Load() != 0 {
			s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				broadcast()
			})
		}
	}
}

// writePendingUploadState records the summary in the marker transaction. A
// summary without an epoch, new or written before epochs, draws one.
func writePendingUploadState(ctx context.Context, tx kvtx.Tx, state *PendingUploadState) error {
	// crypto/rand.Read never fails; it aborts the process instead.
	var buf [8]byte
	for state.GetEpoch() == 0 {
		_, _ = rand.Read(buf[:])
		state.Epoch = binary.LittleEndian.Uint64(buf[:])
	}
	data, err := state.MarshalVT()
	if err != nil {
		return err
	}
	return tx.Set(ctx, []byte(pendingUploadStateKey), data)
}

// markPendingUploads inserts absent blocks and their sequence index in tx.
// The returned state becomes visible only after the caller commits tx.
func markPendingUploads(ctx context.Context, tx kvtx.Tx, marks []block_store_writeback.Mark) (*PendingUploadState, error) {
	// Load the summary from the same transaction that enforces hash uniqueness.
	state, err := readPendingUploadState(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, mark := range marks {
		// Skip a block that is already queued.
		id := mark.Hash.MarshalString()
		key := []byte("dirty/" + id)
		found, err := tx.Exists(ctx, key)
		if err != nil {
			return nil, err
		}
		if found {
			continue
		}

		// Assign an immutable position so a flush can capture a finite cutoff.
		state.LastSequence++
		entry := &PendingUploadBlock{Sequence: state.GetLastSequence(), SizeBytes: mark.Size, Hash: id}
		data, err := entry.MarshalVT()
		if err != nil {
			return nil, err
		}
		if err := tx.Set(ctx, key, nil); err != nil {
			return nil, err
		}
		if err := tx.Set(ctx, pendingUploadOrderKey(entry.GetSequence()), data); err != nil {
			return nil, err
		}
		if state.GetCount() == 0 {
			state.PendingSinceNanos = time.Now().UnixNano()
		}
		state.Count++
		state.SizeBytes += mark.Size
	}

	// Keep counters and the original deadline atomic with the indexed records.
	return state, writePendingUploadState(ctx, tx, state)
}

// acknowledgePendingUploads removes only the acquired insertion of each block.
// Repeated acknowledgements cannot remove a later insertion of the same hash.
func acknowledgePendingUploads(ctx context.Context, tx kvtx.Tx, blocks []dirtyCandidate) (*PendingUploadState, error) {
	// Account from the actual durable records, not a caller's cached byte total.
	state, err := readPendingUploadState(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, block := range blocks {
		orderKey := pendingUploadOrderKey(block.sequence)
		data, found, err := tx.Get(ctx, orderKey)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		entry := &PendingUploadBlock{}
		if err := entry.UnmarshalVT(data); err != nil {
			return nil, err
		}
		if entry.GetSequence() != block.sequence || entry.GetHash() != block.hash.MarshalString() {
			return nil, errors.New("pending upload record does not match acquired block")
		}
		if err := tx.Delete(ctx, block.key); err != nil {
			return nil, err
		}
		if err := tx.Delete(ctx, orderKey); err != nil {
			return nil, err
		}
		state.Count--
		state.SizeBytes -= entry.GetSizeBytes()
	}

	// Emptying a queue clears its deadline but never reuses sequence positions.
	if state.GetCount() == 0 {
		state.PendingSinceNanos = 0
	}
	return state, writePendingUploadState(ctx, tx, state)
}

// pendingUploadOrderKey encodes the queue's monotonically ordered position.
func pendingUploadOrderKey(sequence uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte(pendingUploadOrderPrefix), sequence)
}

// _ is a type assertion: the Volume finds the gate by this interface, so a
// mismatch would only refuse every attest.
var _ kvtx.AttestGate = (*syncController)(nil)
