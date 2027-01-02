package packcopy

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
)

// countingReadSource serves blocks from memory, counts GetStoredBlock calls,
// and closes reached once the count reaches threshold.
type countingReadSource struct {
	// blocks holds the stored blocks keyed by ref identity.
	blocks map[block.RefKey]*block.StoredBlock
	// threshold is the read count that closes reached.
	threshold int64
	// reads counts GetStoredBlock calls.
	reads atomic.Int64
	// reached closes once reads hits threshold.
	reached chan struct{}
	// once guards closing reached.
	once sync.Once
}

// newCountingReadSource constructs an in-memory Source that signals reached
// once threshold reads have occurred.
func newCountingReadSource(blocks []*testBlock, threshold int64) *countingReadSource {
	byKey := make(map[block.RefKey]*block.StoredBlock, len(blocks))
	for _, b := range blocks {
		byKey[b.ref.Key()] = &block.StoredBlock{
			Data:       b.data,
			Refs:       b.refs,
			RefsSource: block.RefsAsserted,
		}
	}
	return &countingReadSource{
		blocks:    byKey,
		threshold: threshold,
		reached:   make(chan struct{}),
	}
}

// GetStoredBlock returns the matching block and signals reached at threshold.
func (s *countingReadSource) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	if s.reads.Add(1) >= s.threshold {
		s.once.Do(func() { close(s.reached) })
	}
	return s.blocks[ref.Key()], nil
}
