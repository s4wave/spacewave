package packcopy_world

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// WalkConfig is what a walk reads through and what it does with each block.
type WalkConfig struct {
	// Source is what the walk reads each block from.
	Source WalkSource
	// Store is what the walk lists the pinned head's object types through.
	Store block.StoreOps
	// RootTypes types the root of each listed object by its type.
	RootTypes RootTypes
	// Concurrency is the number of reads kept in flight. Zero uses
	// WalkConcurrency, or the saved walk's concurrency when resuming.
	Concurrency int
	// Keep stores each block read without its refs with the refs its type
	// decodes when set, since the read path serves such a block without
	// keeping it.
	Keep DecodedStore
	// KeepAll passes Keep every block read, also those whose store knows
	// their refs, which the walk otherwise does not keep.
	KeepAll bool
	// KeepSlots bounds the keeps running at once when above zero. A keep
	// that finds every slot busy is counted deferred and not stored. The
	// next walk reads the block again.
	KeepSlots int32
	// Locate reports which blocks the World's own packs hold when set. The
	// walk does not keep a block they hold: the World's local store serves
	// every block without its refs, so a read alone cannot tell a block the
	// World holds from one only the read fallback holds.
	Locate func(ctx context.Context, refs []*block.BlockRef) ([]bool, error)
	// Gate is waited on before reads, every walkAdmitEvery reads of each
	// worker, when set, and returns an error that stops the walk.
	Gate func(ctx context.Context) error
	// Holes receives each hole when set. A resumed walk may report a hole
	// its earlier run reported after its last saved position.
	Holes func(h WalkHole)
	// ReadTimeout bounds one read. Zero uses 20 seconds.
	ReadTimeout time.Duration
	// StatePath is the file the walk saves its position in when set, and
	// the file ResumeWalk reads.
	StatePath string
	// PersistEvery is how often the walk saves its position. Zero uses 30
	// seconds.
	PersistEvery time.Duration
}
