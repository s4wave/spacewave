package store

import (
	"bytes"
	"context"
	"math"
	"time"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
)

// ensureIndexLoaded loads the kvfile index for this pack if not already loaded.
//
// The raw index-tail cache is consulted first. On a miss, the reader reads the
// tail straight from the transport, outside the span store. The index is a
// runtime-only view over the raw tail: it keeps the validated tail and
// searches it in place, and a dropped index is rebuilt from the cached tail.
// After a successful load any block already fully covered by resident spans is
// handed to writeback.
func (e *PackReader) ensureIndexLoaded(ctx context.Context) error {
	// Reject canceled demand before touching the reader.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Join the loaded index or an in-flight load, or start one.
	var loaded, closed, started bool
	var waitCh chan struct{}
	var cache IndexCache
	var parsed bool
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Reject index loading after the pack reader closes.
		if e.closed {
			closed = true
			return
		}

		// Reuse the validated index already held by the reader.
		if e.indexLoaded {
			loaded = true
			return
		}

		// Join the current index load instead of starting another.
		if e.indexLoadCh != nil {
			waitCh = e.indexLoadCh
			return
		}

		// Register an index load under the reader lifetime.
		e.indexLoadCh = make(chan struct{})
		waitCh = e.indexLoadCh
		cache = e.indexCache
		parsed = e.budget.parsedIndex.Load()
		e.workCount++
		started = true
	})
	if closed {
		return ErrPackReaderClosed
	}
	if loaded {
		return nil
	}
	if started {
		e.startIndexLoad(indexLoadContext(e.ctx, ctx), cache, parsed)
	}

	// Wait for the load to finish, the caller to cancel, or the reader to close.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.ctx.Done():
		return ErrPackReaderClosed
	case <-waitCh:
	}

	// Read the completed index load result under the reader state lock.
	var err error
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		err = e.indexLoadErr
	})
	return err
}

// indexLoadContext returns the context an index load started by a read under
// demand runs in: the reader's lifetime, urgent when the read is. A load
// started by a less urgent read keeps the interactive class of the untagged
// lifetime, since a later interactive reader may join it and no raise reaches
// a load once it started.
func indexLoadContext(lifetime, demand context.Context) context.Context {
	if block.ReadClassOf(demand) == block.ReadUrgent {
		return block.WithReadClass(lifetime, block.ReadUrgent)
	}
	return lifetime
}

// startIndexLoad loads and publishes the pack index under the PackReader
// lifetime, in the read class of ctx, a context derived from that lifetime.
// parsed selects the parsed index layout over the in-place one.
func (e *PackReader) startIndexLoad(ctx context.Context, cache IndexCache, parsed bool) {
	startOwnerWork(func() {
		// Hold the reader open until this job finishes.
		defer e.finishOwnerWork()

		// Read the index from the cache, or from the pack tail on a miss.
		var tail []byte
		var index blockIndex
		var err error
		if cache != nil {
			cached, ok, cacheErr := cache.Get(ctx, e.packID)
			if cacheErr != nil {
				e.recordIndexCacheReadError()
			} else if ok {
				index, cacheErr = e.buildIndex(cached, parsed, false)
				if cacheErr != nil {
					e.recordIndexCacheReadError()
				}
				if cacheErr == nil {
					e.recordIndexCacheHit()
				}
			} else {
				e.recordIndexCacheMiss()
			}
		}

		// Load the remote index tail when cached entries are unavailable.
		if index == nil {
			before := e.snapshotFetchedBytes()
			tail, index, err = e.readIndex(ctx, parsed)
			e.recordRemoteIndexLoad(e.snapshotFetchedBytes() - before)
		}

		// Publish the loaded index unless the reader closed during the load.
		var writeback func()
		var budget *residentBudget
		e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			// Drop the index if the reader is closed.
			// Otherwise publish it.
			loadCh := e.indexLoadCh
			if e.closed {
				err = ErrPackReaderClosed
			}
			if err == nil {
				e.setIndexLocked(index)
				writeback = e.prepareWritebackLocked(0, e.size)
				e.indexLoaded = true
				budget = e.budget
			} else {
				e.indexLoaded = false
			}
			e.indexLoadErr = err
			e.indexLoadCh = nil
			if loadCh != nil {
				close(loadCh)
			}
			broadcast()
		})
		if writeback != nil {
			startOwnerWork(writeback)
		}

		// Cache the remote tail after publishing it, so the readers waiting on
		// the load never wait for the cache's commit. The row only saves a
		// later load its remote read, so a failed write costs nothing else.
		if err == nil && tail != nil && cache != nil {
			if cacheErr := cache.Set(ctx, e.packID, tail); cacheErr != nil {
				e.recordIndexCacheWriteError()
			}
		}

		// Drop cold indexes above the shared byte limit.
		if budget != nil {
			budget.reclaimIndexes()
		}
	})
}

// withIndex loads the pack index and calls fn under the reader state lock
// with the index loaded, so fn reads an index that a drop cannot clear under
// it. A drop between the load and the lock loads the index again.
func (e *PackReader) withIndex(ctx context.Context, fn func()) error {
	for {
		if err := e.ensureIndexLoaded(ctx); err != nil {
			return err
		}
		var ran bool
		e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if !e.indexLoaded {
				return
			}
			e.indexRef.Store(true)
			fn()
			ran = true
		})
		if ran {
			return nil
		}
	}
}

// findResident reports whether the reader's resident index holds key. It
// loads nothing: a reader without a resident index reports false.
func (e *PackReader) findResident(key []byte) bool {
	var found bool
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if e.indexLoaded {
			e.indexRef.Store(true)
			_, found = e.findBlockLocked(key)
		}
	})
	return found
}

// dropIndex drops the index unless a use referenced it since the
// ring's sweep chose it. A referenced index stays and the sweep passes it
// again. The next use loads a dropped index again, from the index cache when
// one is set.
func (e *PackReader) dropIndex() {
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if e.closed || !e.indexLoaded || e.indexRef.Load() {
			return
		}
		e.setIndexLocked(nil)
		e.indexLoaded = false
		e.indexDrops++
	})
}

// snapshotFetchedBytes returns the bytes requested by completed fetches.
func (e *PackReader) snapshotFetchedBytes() int64 {
	var bytes int64
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		bytes = e.fetchBytes
	})
	return bytes
}

// recordIndexCacheHit counts a valid cached tail and notifies stats consumers.
func (e *PackReader) recordIndexCacheHit() {
	// Publish the index cache counter change under the reader state lock.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		e.indexCacheHits++
		notify = e.statsChanged
		broadcast()
	})

	// Notify stats observers after releasing the reader state lock.
	if notify != nil {
		notify()
	}
}

// recordIndexCacheMiss counts an absent cached tail and notifies stats consumers.
func (e *PackReader) recordIndexCacheMiss() {
	// Publish the index cache counter change under the reader state lock.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		e.indexCacheMisses++
		notify = e.statsChanged
		broadcast()
	})

	// Notify stats observers after releasing the reader state lock.
	if notify != nil {
		notify()
	}
}

// recordIndexCacheReadError counts an unreadable or invalid cached tail.
func (e *PackReader) recordIndexCacheReadError() {
	// Publish the index cache counter change under the reader state lock.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		e.indexCacheReadErrors++
		notify = e.statsChanged
		broadcast()
	})

	// Notify stats observers after releasing the reader state lock.
	if notify != nil {
		notify()
	}
}

// recordIndexCacheWriteError counts a failed attempt to cache a validated tail.
func (e *PackReader) recordIndexCacheWriteError() {
	// Publish the index cache counter change under the reader state lock.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		e.indexCacheWriteErrors++
		notify = e.statsChanged
		broadcast()
	})

	// Notify stats observers after releasing the reader state lock.
	if notify != nil {
		notify()
	}
}

// recordRemoteIndexLoad counts one remote index load and its transport bytes.
func (e *PackReader) recordRemoteIndexLoad(bytes int64) {
	// Keep remote index byte accounting nonnegative.
	if bytes < 0 {
		bytes = 0
	}

	// Publish the remote index load totals under the reader state lock.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Account for the completed remote index load and wake stats watchers.
		e.remoteIndexLoads++
		e.remoteIndexBytes += bytes
		e.lastRemoteIndexBytes = bytes
		notify = e.statsChanged
		broadcast()
	})

	// Notify stats observers after releasing the reader state lock.
	if notify != nil {
		notify()
	}
}

// readIndex reads the raw kvfile index tail from the transport and returns it
// with the index built over it.
func (e *PackReader) readIndex(ctx context.Context, parsed bool) ([]byte, blockIndex, error) {
	// Reject a negative pack size before reading its index tail.
	if e.size < 0 {
		return nil, nil, errors.Errorf("negative pack size %d", e.size)
	}
	var blockCount uint64
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		blockCount = e.blockCount
	})
	tail, err := packfile.ReadIndexTail(ctx, uint64(e.size), packfile.IndexTailReadSize(blockCount), e.fetchIndexTail)
	if err != nil {
		return nil, nil, errors.Wrap(err, "read kvfile index tail")
	}
	index, err := e.buildIndex(tail, parsed, true)
	return tail, index, err
}

// fetchIndexTail reads length bytes at off for the index tail as foreground
// demand. The bytes go to the caller alone and never enter the span store.
func (e *PackReader) fetchIndexTail(ctx context.Context, off int64, length int) ([]byte, error) {
	// Fetch through the demand gate so background fetches yield to it.
	var gate *demandGate
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		gate = e.gate
	})
	leave, err := gate.enter(ctx, false, nil)
	if err != nil {
		return nil, err
	}

	// Time the transport call alone for the reader's window sizing.
	var data []byte
	start := time.Now()
	if tails, ok := e.transport.(IndexTransport); ok {
		data, err = tails.FetchIndex(ctx, off, length)
	} else {
		data, err = e.transport.Fetch(ctx, off, length)
	}
	dur := time.Since(start)
	leave()
	if err != nil {
		return nil, err
	}

	// Count the read as index I/O.
	var notify func()
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		notify = e.recordIndexTailFetchLocked(fetchKey{off: off, size: length}, len(data), dur)
		broadcast()
	})
	if notify != nil {
		notify()
	}
	return data, nil
}

// buildIndex validates the tail against the manifest size and block count and
// builds the index over it. The in-place index keeps the tail, so a tail the
// caller still shares, such as a subslice of a larger read, is copied first.
func (e *PackReader) buildIndex(tail []byte, parsed bool, shared bool) (blockIndex, error) {
	// Reject a negative pack size before parsing index bytes.
	if e.size < 0 {
		return nil, errors.Errorf("negative pack size %d", e.size)
	}
	if parsed {
		entries, err := e.parseIndexTail(tail)
		if err != nil {
			return nil, err
		}
		return newParsedIndex(entries), nil
	}
	if shared {
		tail = bytes.Clone(tail)
	}
	index, err := newTailIndex(tail, uint64(e.size), e.blockCount)
	if err != nil {
		return nil, err
	}
	return index, nil
}

// parseIndexTail validates the tail against the manifest size and block count
// and returns its entries in key order. It builds the parsed index layout,
// kept beside the in-place layout until the latter has run in production.
func (e *PackReader) parseIndexTail(tail []byte) ([]*kvfile.IndexEntry, error) {
	// Reject a negative pack size before parsing cached index bytes.
	if e.size < 0 {
		return nil, errors.Errorf("negative pack size %d", e.size)
	}

	// Build the index reader and require the manifest entry count.
	reader, err := kvfile.BuildReaderWithIndexTail(tail, uint64(e.size))
	if err != nil {
		return nil, errors.Wrap(err, "build kvfile reader from index tail")
	}
	if reader.Size() != e.blockCount {
		return nil, errors.Errorf("index entry count %d != manifest block count %d", reader.Size(), e.blockCount)
	}

	// Ensure the index entry count fits the in-memory slice length.
	count := reader.Size()
	if count > uint64(math.MaxInt) {
		return nil, errors.Errorf("index entry count %d overflows int", count)
	}

	// Copy index entries out of the validated tail reader.
	entries := make([]*kvfile.IndexEntry, 0, count)
	err = reader.ScanPrefixEntries(nil, func(ie *kvfile.IndexEntry, _ int) error {
		entries = append(entries, ie.CloneVT())
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "scan index entries")
	}

	// Validate block keys and payload extents against the index-tail boundary.
	tailStart := uint64(e.size) - uint64(len(tail))
	if err := validateIndexEntries(entries, tailStart, e.blockCount); err != nil {
		return nil, err
	}
	return entries, nil
}

// validateIndexEntries checks key order, block references, and payload extents.
func validateIndexEntries(entries []*kvfile.IndexEntry, tailStart uint64, blockCount uint64) error {
	// Require one index entry for each block declared in the manifest.
	if uint64(len(entries)) != blockCount {
		return errors.Errorf("index entry count %d != manifest block count %d", len(entries), blockCount)
	}

	// Validate every index key and block payload extent.
	chk := newIndexChecker(tailStart, blockCount)
	for i, entry := range entries {
		// Require an index record.
		if entry == nil {
			return errors.Errorf("nil index entry at %d", i)
		}
		if err := chk.check(i, entry.GetKey(), entry.GetOffset(), entry.GetSize()); err != nil {
			return err
		}
	}
	return nil
}

// setIndexLocked publishes the index, or clears it when index is nil, and
// charges its bytes to the budget.
func (e *PackReader) setIndexLocked(index blockIndex) {
	// Move the budget charge from the old index to the new one.
	var cost int64
	if index != nil {
		cost = index.cost()
	}
	e.budget.indexUsed.Add(cost - e.indexCost)
	e.index = index
	e.indexCost = cost
	e.budget.indexChanged(e, cost)
}

// findBlockLocked returns the extent of the block stored under key.
func (e *PackReader) findBlockLocked(key []byte) (blockExtent, bool) {
	return e.index.find(key)
}

// semanticWindowLocked returns the byte span covering the target block plus
// every neighbor block fully contained within the configured writeback
// window on each side.
//
// When no writeback target is configured the window shrinks to the
// target bytes.
func (e *PackReader) semanticWindowLocked(target blockExtent) (int64, int64) {
	// Use the target block extent when neighbor writeback is disabled.
	targetOff, targetEnd := target.off, target.end
	start := targetOff
	end := targetEnd
	if e.writebackTarget == nil || e.writebackWindow <= 0 {
		return start, end
	}

	// Compute the desired neighbor window around the target block.
	half := e.writebackWindow / 2
	intendedStart := int64(0)
	if targetOff > half {
		intendedStart = targetOff - half
	}
	intendedEnd := targetEnd + half

	// Expand the payload extent to include complete blocks within the neighbor window.
	for pos := e.index.seekOffset(intendedStart); pos < e.index.len(); pos++ {
		// Skip neighbor blocks that extend beyond the desired window.
		_, ext := e.index.atOffset(pos)
		if ext.off >= intendedEnd {
			break
		}
		if ext.end > intendedEnd {
			continue
		}

		// Include the complete neighbor block in the payload fetch extent.
		start = min(start, ext.off)
		end = max(end, ext.end)
	}
	return start, end
}

// parseBlockRef builds a block ref from a kvfile index entry key.
func parseBlockRef(key []byte) (*block.BlockRef, error) {
	h, err := packfile.ParseBlockKey(key)
	if err != nil {
		return nil, err
	}
	return block.NewBlockRef(h), nil
}
