package packcopy

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	"golang.org/x/sync/errgroup"
)

const (
	// localRuns is the most runs of one local batch read at once. A lookup in
	// a file larger than memory waits for a few small disk reads, so one at a
	// time leaves the disk idle: 180 blocks a second on one SSD.
	localRuns = 32
	// localRunMin is the fewest blocks of a run, so that opening a run's read
	// transaction stays cheap beside its lookups.
	localRunMin = 16
)

// eachRun splits n items into runs of neighbors and calls fn with the bounds
// of each run, several at once. The first error ends ctx for the others.
func eachRun(ctx context.Context, n int, fn func(ctx context.Context, start, end int) error) error {
	size := max((n+localRuns-1)/localRuns, localRunMin)
	eg, ctx := errgroup.WithContext(ctx)
	for start := 0; start < n; start += size {
		eg.Go(func() error {
			return fn(ctx, start, min(start+size, n))
		})
	}
	return eg.Wait()
}

// readLocalBatch reads refs from the local source src in several batches at
// once. Calls of fn never overlap, as StoredBlockBatcher promises.
func readLocalBatch(ctx context.Context, src BatchSource, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	var mtx sync.Mutex
	return eachRun(ctx, len(refs), func(ctx context.Context, start, end int) error {
		return src.GetStoredBlockBatch(ctx, refs[start:end], func(i int, stored *block.StoredBlock, err error) error {
			mtx.Lock()
			defer mtx.Unlock()
			return fn(start+i, stored, err)
		})
	})
}
