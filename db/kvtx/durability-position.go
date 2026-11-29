package kvtx

import "context"

// DurabilityPosition is a process-local prefix of one store's accepted writes.
// Its zero value is already durable. It never captures additional writes while
// waiting, and must never be encoded into storage or a peer packet.
type DurabilityPosition struct {
	// wait waits for the fixed prefix the storage owner captured.
	wait func(context.Context) error
}

// NewDurabilityPosition binds a wait to a fixed storage-owner position.
func NewDurabilityPosition(wait func(context.Context) error) DurabilityPosition {
	return DurabilityPosition{wait: wait}
}

// Wait waits for this position without extending it to newer commits.
func (p DurabilityPosition) Wait(ctx context.Context) error {
	if p.wait == nil {
		return nil
	}
	return p.wait(ctx)
}
