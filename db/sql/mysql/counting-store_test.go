package mysql

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
)

// countingStore counts the new blocks written to a store.
type countingStore struct {
	block.StoreOps
	// puts counts the blocks the store did not have before.
	puts atomic.Int64
}

// PutBlock stores a block and counts it when it is new.
func (s *countingStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, had, err := s.StoreOps.PutBlock(ctx, data, opts)
	if err == nil && !had {
		s.puts.Add(1)
	}
	return ref, had, err
}

// PutBlockBatch stores blocks and counts the new ones.
func (s *countingStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	existed, err := s.StoreOps.PutBlockBatch(ctx, entries)
	for _, had := range existed {
		if !had {
			s.puts.Add(1)
		}
	}
	return existed, err
}

// insertScattered returns a statement that inserts count rows from index first,
// with keys spread over every column of table a.
func insertScattered(first, count int) string {
	values := make([]string, count)
	for i := range values {
		n := uint32(first+i) * 2654435761 //nolint:gosec
		values[i] = fmt.Sprintf("(%d, %d, 'value-%08x')", n, n%997, n^0x5bd1e995)
	}
	return "INSERT INTO a VALUES " + strings.Join(values, ",")
}
