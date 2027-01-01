//go:build !tinygo

package block_store_s3

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"golang.org/x/sync/errgroup"
)

const (
	// indexPackPause is the time the background indexer rests after a pack.
	indexPackPause = 50 * time.Millisecond
	// indexBatchPause is the time it rests after a write transaction, which
	// lets the writers of the same KV store in.
	indexBatchPause = 10 * time.Millisecond
)

// IndexProgress counts the work of indexing packs.
type IndexProgress struct {
	// Packs is the packs indexed.
	Packs uint64
	// Keys is the block keys written.
	Keys uint64
	// Bytes is the pack bytes read.
	Bytes uint64
}

// runIndexer indexes the listed packs that the index has not covered, one at a
// time and slowly, until ctx ends. It holds no lock while it reads or writes,
// so no read waits for it. A restart resumes from the packs whose p/ row is not
// indexed.
func (s *PackStore) runIndexer(ctx context.Context) error {
	// Index at background priority, so a foreground writer takes the
	// index's writer turn ahead of every queued indexer step.
	ctx = block.WithBackground(ctx)
	for {
		var progress IndexProgress
		if err := s.indexPending(ctx, 1, indexPackPause, indexBatchPause, &progress); err != nil {
			return err
		}
		if err := s.index.waitWork(ctx); err != nil {
			return err
		}
	}
}

// indexPending indexes every pack the index lists as unindexed, width packs at
// a time, resting pack after each pack and batch after each write transaction.
// Progress accumulates in progress, which other goroutines may read with
// atomic loads.
func (s *PackStore) indexPending(ctx context.Context, width int, pack, batch time.Duration, progress *IndexProgress) error {
	eg, ctx := errgroup.WithContext(ctx)
	eg.SetLimit(max(width, 1))
	for _, id := range s.index.pendingIDs() {
		eg.Go(func() error {
			// Index the pack unless it was finished or removed meanwhile.
			entry := s.index.pendingEntry(id)
			if entry == nil {
				return nil
			}
			keys, size, err := s.indexPack(ctx, entry, batch)
			if errors.Is(err, ErrNotFound) {
				// The next listing drops the entry.
				return nil
			}
			if err != nil {
				return errors.Wrap(err, "index packfile "+id)
			}

			// Count its progress and rest before the next pack.
			atomic.AddUint64(&progress.Packs, 1)
			atomic.AddUint64(&progress.Keys, keys)
			atomic.AddUint64(&progress.Bytes, size)
			return sleep(ctx, pack)
		})
	}
	return eg.Wait()
}

// indexPack reads the index tail of a pack backwards from the end of the
// object, writes its block keys to the index, and keeps the tail for the
// pack's readers. It returns the keys written and the bytes read.
func (s *PackStore) indexPack(ctx context.Context, entry *packfile.PackfileEntry, batch time.Duration) (uint64, uint64, error) {
	// Read the index tail, counting the bytes fetched.
	id := entry.GetId()
	size := entry.GetSizeBytes()
	tail, read, err := s.fetchTail(ctx, entry)
	if err != nil {
		return 0, read, err
	}

	// Write the tail's block keys to the index in paced batches.
	keys, err := s.index.writeKeys(ctx, id, func(yield func([]byte) error) error {
		return packfile.ScanIndexTail(tail, size, func(ie *kvfile.IndexEntry) error {
			return yield(ie.GetKey())
		})
	}, func(ctx context.Context) error { return sleep(ctx, batch) })
	if err == nil && keys != 0 {
		s.index.cacheTail(ctx, id, tail)
	}
	return keys, read, err
}

// sleep waits d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// BuildIndex lists the packs, reads the entries the index does not hold, and
// indexes every pack, width packs at a time without pausing, for a store
// that is not serving reads. report is called about once a second with the
// progress so far. The store must have been opened with an Index.
func (s *PackStore) BuildIndex(ctx context.Context, width int, report func(IndexProgress)) error {
	// Load the cached entries, and list the packs if nothing has yet.
	if s.index == nil {
		return errors.New("pack store has no index")
	}
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	if s.listings.Load() == 0 {
		if err := s.listEntries(ctx, 0); err != nil {
			return err
		}
	}

	// Report progress once a second while the packs are indexed.
	var progress IndexProgress
	done := make(chan struct{})
	defer close(done)
	if report != nil {
		go func() {
			//gostyle:timer deadline
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
					report(progress.load())
				}
			}
		}()
	}
	if err := s.indexPending(ctx, width, 0, 0, &progress); err != nil {
		return err
	}
	if report != nil {
		report(progress.load())
	}
	return nil
}

// IndexPending indexes the packs the local index lists without block rows,
// width packs at a time without pausing, and returns its work. It reads one
// index tail from the bucket for each of them and never lists the bucket, unlike
// BuildIndex. The store must have been opened with an Index it may write.
func (s *PackStore) IndexPending(ctx context.Context, width int) (IndexProgress, error) {
	// Load the pack table, which queues the packs to index.
	if s.index == nil {
		return IndexProgress{}, errors.New("pack store has no index")
	}
	if err := s.loadEntries(ctx); err != nil {
		return IndexProgress{}, err
	}
	var progress IndexProgress
	err := s.indexPending(ctx, width, 0, 0, &progress)
	return progress.load(), err
}

// LocateBlocks reports, for each ref, whether the local index places it in a
// pack, without reading any pack. Only the keys of indexed packs are placed, so
// after BuildIndex a false result indicates a block no listed pack held, or one
// whose pack a tail merge replaced since. The store must have been opened with
// an Index.
func (s *PackStore) LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Refuse a store without an index.
	if s.index == nil {
		return nil, errors.New("pack store has no index")
	}

	// Load the pack table first: a row identifies its pack by number, and
	// only the loaded table maps the number to a pack.
	if err := s.loadEntries(ctx); err != nil {
		return nil, err
	}

	// Look up each block's row.
	keys := make([][]byte, len(refs))
	for i, ref := range refs {
		keys[i] = packfile.BlockKey(ref.GetHash())
	}
	return s.index.locateAll(ctx, keys)
}

// PlaceBlocks returns the place the local index gives each ref, without reading
// any pack. A block that is not indexed, or whose row holds no extent, has the
// zero place. The store must have been opened with an Index.
func (s *PackStore) PlaceBlocks(ctx context.Context, refs []*block.BlockRef) ([]BlockPlace, error) {
	// Load the pack table first, as LocateBlocks does.
	if s.index == nil {
		return nil, errors.New("pack store has no index")
	}
	if err := s.loadEntries(ctx); err != nil {
		return nil, err
	}

	// Look up each block's extent.
	extents, err := s.index.locateExtents(ctx, refs)
	if err != nil {
		return nil, err
	}
	places := make([]BlockPlace, len(refs))
	for _, e := range extents {
		places[e.i] = BlockPlace{Pack: e.id, Off: e.off}
	}
	return places, nil
}

// UnindexedPacks returns the number of packs the local index lists and has no
// block rows for. While it is not zero, LocateBlocks may miss a block the store
// holds. The store must have been opened with an Index.
func (s *PackStore) UnindexedPacks(ctx context.Context) (int, error) {
	// Load the pack table first, as LocateBlocks does.
	if s.index == nil {
		return 0, errors.New("pack store has no index")
	}
	if err := s.loadEntries(ctx); err != nil {
		return 0, err
	}
	s.index.mtx.RLock()
	defer s.index.mtx.RUnlock()
	return len(s.index.pending), nil
}

// EntriesLoaded reports whether the pack table is loaded, after which
// LocateBlocks reads only the local index and makes no bucket request. The
// table stays loaded once it is.
func (s *PackStore) EntriesLoaded() bool {
	return s.loaded.Load()
}

// ConfirmsDurable reports whether ConfirmDurable can prove durability from
// the local index: the store keeps an index, merges no tail (since a tail
// merge deletes the tail pack), and either keeps its packs or runs continuous
// reclaim. Under keepPacks nothing deletes a pack; under ReclaimContinuous the
// delete-path invariants hold: ConfirmDurable never names a retiring,
// quarantined or purged pack (invariant 3), and no pack is purged until every
// tracked block it holds has an h row naming another registered pack the bucket
// holds (invariant 2).
func (s *PackStore) ConfirmsDurable() bool {
	return s.index != nil && s.mergeTailBytes == 0 && (s.keepPacks || GetReclaimMode() == ReclaimContinuous)
}

// ConfirmDurable reports, for each ref, whether the local index proves a pack
// the bucket holds lists the block: its h row holds the block's extent and
// identifies a pack the table holds. It reads no pack and nothing remote, and
// stores nothing. A false result indicates a block the index cannot vouch
// for, such as one whose row identifies only its pack or is missing. The
// result is not proof of absence. Each call is one read transaction on the
// index. Callers check ConfirmsDurable first.
func (s *PackStore) ConfirmDurable(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Refuse a store without an index.
	if s.index == nil {
		return nil, errors.New("pack store has no index")
	}

	// Load the pack table first: a row identifies its pack by number, and
	// only the loaded table maps the number to a pack.
	if err := s.loadEntries(ctx); err != nil {
		return nil, err
	}

	// Confirm each block from its row.
	keys := make([][]byte, len(refs))
	for i, ref := range refs {
		if h := ref.GetHash(); h.SizeVT() != 0 {
			keys[i] = packfile.BlockKey(h)
		}
	}
	return s.index.confirmAll(ctx, keys)
}

func (p *IndexProgress) load() IndexProgress {
	return IndexProgress{
		Packs: atomic.LoadUint64(&p.Packs),
		Keys:  atomic.LoadUint64(&p.Keys),
		Bytes: atomic.LoadUint64(&p.Bytes),
	}
}
