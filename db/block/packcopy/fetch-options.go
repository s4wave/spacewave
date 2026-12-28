package packcopy

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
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
