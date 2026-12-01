package kvtx

import (
	"context"

	"github.com/s4wave/spacewave/net/hash"
)

// BlockMark identifies one block a write stores.
type BlockMark struct {
	// Hash is the block hash.
	Hash *hash.Hash
	// Size is the block size in bytes.
	Size int64
}

// BlockMarker records the blocks a write stores in the transaction that stores
// them, so the blocks and their records commit or discard together.
type BlockMarker interface {
	// MarkerStoreID returns the ID of the object store of the volume that
	// holds the records. The writing transaction opens it.
	MarkerStoreID() string
	// MarkBlocks writes the records of blocks into tx, a view of the marker
	// store inside the transaction that stores the blocks.
	//
	// It must not commit or discard tx. The transaction may commit a block it
	// marked before, so MarkBlocks must accept a block that already has a
	// record.
	//
	// Returns a function to call once the transaction committed, nil for
	// none. A discarded transaction never calls it.
	MarkBlocks(ctx context.Context, tx Tx, blocks []BlockMark) (func(), error)
}

// AttestGate is a BlockMarker whose records also tell whether the store
// layered below the Volume holds every block the Volume was written. A write
// that carries one may land a named root attested on a block the Volume lacks
// (block.NamedRoot.Attested) only when AttestSettled reports true inside the
// transaction that lands the root.
type AttestGate interface {
	BlockMarker
	// AttestSettled reports whether the store below holds every block the
	// marker store records, read from tx, a view of the marker store inside
	// the landing transaction before it writes anything. It sees every write
	// committed before the Land and none of the Land's own.
	//
	// It must not commit or discard tx.
	//
	// It reports false while a write other than the Land's own is between
	// BeginWrite and its end: a write the store below stored without applying
	// the marker is queued only after it, and must not attest in between.
	AttestSettled(ctx context.Context, tx Tx) (bool, error)
	// BeginWrite counts a write that carries the gate as in flight until the
	// returned function is called. The writer calls it before the write
	// reaches the store, and ends it after the write and any marking that
	// follows it.
	BeginWrite() (end func())
}
