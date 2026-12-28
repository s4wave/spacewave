package packcopy

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// FetchOptions configures Fetch.
type FetchOptions struct {
	// Roots are the blocks to fetch with everything they reach.
	Roots []*block.BlockRef
	// Sources serve the blocks, in order. The leading local sources are asked
	// first and cost no request. Every other source must write what it serves
	// to Cache, as a WriteThroughSource does.
	Sources []Source
	// Placer places the blocks no local source holds, in the source that
	// serves most of them, nil when no source is remote.
	Placer Placer
	// Holder reports the blocks of the store being copied, so that the pass can
	// tell a held-only ref that names one of them. Nil skips that check.
	Holder Locator
	// Cache receives the fetched blocks, nil when no source is remote.
	Cache BlockPutter
	// Queue holds the pass's position. A pass over it resumes where the last
	// one stopped, and one with other roots reads only what they add.
	Queue kvtx.Store
	// Proofs are the copy's proofs, nil for none. The pass does not go below a
	// proven block.
	Proofs kvtx.Store
	// Typer types the blocks, nil for none.
	Typer SavingTyper
	// Stranded is called once the pass ends, with each ref FetchResult counts
	// as stranded, nil for none.
	Stranded func(HeldRef)
	// Dropped is called with each block no source served and its hole reason,
	// nil for none.
	Dropped func(ref *block.BlockRef, reason string)
	// Undecoded is called once the pass ends, with each block it went below by
	// its recorded refs alone. Nil for none.
	Undecoded func(UndecodedBlock)
	// Check is called with the blocks of each batch the pass goes below,
	// before the batch leaves the queue, nil for none. An error stops the
	// pass, and the batch is read again by the next one.
	Check func(ctx context.Context, blocks []CheckedBlock) error
	// Progress is called after each batch, nil for none.
	Progress func(FetchResult)

	// localBatch and remoteBatch replace the batch sizes when set.
	localBatch, remoteBatch int
}
