package packcopy

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/block"
)

// blockingTarget wraps a Target and pauses its first PutBlockBatch call until
// release closes, so tests can trigger errors or cancellation while a flush is
// in flight.
type blockingTarget struct {
	Target
	// blocks caps a pack's block count.
	blocks int
	// started closes when the first PutBlockBatch enters.
	started chan struct{}
	// release unblocks the first PutBlockBatch when closed.
	release chan struct{}
	// failErr fails the first PutBlockBatch when non-nil.
	failErr error

	// once guards closing started and pausing only the first batch.
	once sync.Once
}

// GetBatchLimits caps the target's packs at blocks.
func (b *blockingTarget) GetBatchLimits() block.BatchLimits {
	limits := b.Target.GetBatchLimits()
	limits.Blocks = b.blocks
	return limits
}

// PutBlockBatch pauses the first batch until release closes, then either
// returns failErr or forwards to the wrapped Target.
func (b *blockingTarget) PutBlockBatch(ctx context.Context, batch []*block.PutBatchEntry) ([]bool, error) {
	// Pause only the first pack upload so the caller can observe backpressure.
	first := false
	b.once.Do(func() {
		first = true
		close(b.started)
		<-b.release
	})
	if first && b.failErr != nil {
		return nil, b.failErr
	}
	return b.Target.PutBlockBatch(ctx, batch)
}
