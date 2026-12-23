package packcopy

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
)

// SavingTyper is a Typer whose types outlive the process, so a queue of typed
// blocks can be saved.
type SavingTyper interface {
	Typer
	// SaveType returns the saved form of typ, a type the Typer gave. Equal
	// types have equal forms.
	SaveType(typ any) ([]byte, error)
	// LoadType rebuilds a saved type. It returns false for a type this build
	// does not know, which restarts a saved queue.
	LoadType(data []byte) (any, bool, error)
}

// Placer reports where a store keeps blocks. PackStore implements it.
type Placer interface {
	// PlaceBlocks returns the place of each ref, the zero place for a block
	// whose place is unknown.
	PlaceBlocks(ctx context.Context, refs []*block.BlockRef) ([]block_store_s3.BlockPlace, error)
}

// UndecodedBlock is a block a pass went below by its recorded refs alone.
type UndecodedBlock struct {
	// Ref is the block.
	Ref *block.BlockRef
	// Typed is set when the block had a type that did not decode it.
	Typed bool
	// Leaf is set when its source recorded no refs. An old pack recorded a
	// block whose refs it did not know this way.
	Leaf bool
}

// HeldRef is a held-only ref, which a walk does not follow since its block
// belongs to another bucket.
type HeldRef struct {
	// Block is the block that holds the ref.
	Block *block.BlockRef
	// Target is the block it names.
	Target *block.BlockRef
}

// CheckedBlock is a block a pass read, for its Check.
type CheckedBlock struct {
	// Ref is the block.
	Ref *block.BlockRef
	// Stored is the block as its source served it, with its bytes verified.
	Stored *block.StoredBlock
	// Decoded holds the refs its bytes name, nil when it has no type or its
	// type does not decode it.
	Decoded *Decoded
}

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
