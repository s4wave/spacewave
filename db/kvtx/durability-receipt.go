package kvtx

import "context"

// DurabilityReceipt collects the positions of physical commits made through a
// composed transaction. The caller serializes access, and uses Position only
// after the transaction succeeds. A failed commit never supplies a success receipt.
type DurabilityReceipt struct {
	// positions are the bounded physical commit prefixes this operation published.
	positions []DurabilityPosition
}

// durabilityReceiptKey selects the process-local physical commit observer.
type durabilityReceiptKey struct{}

// WithDurabilityReceipt observes physical commits through wrappers that forward
// ctx. Remote adapters commit durably before returning and need no local receipt.
func WithDurabilityReceipt(ctx context.Context) (context.Context, *DurabilityReceipt) {
	receipt := &DurabilityReceipt{}
	return context.WithValue(ctx, durabilityReceiptKey{}, receipt), receipt
}

// RecordDurability attaches the exact accepted commit prefix to its caller.
// Storage owners call it only after a successful ordered commit.
func RecordDurability(ctx context.Context, position DurabilityPosition) {
	if receipt, ok := ctx.Value(durabilityReceiptKey{}).(*DurabilityReceipt); ok {
		receipt.positions = append(receipt.positions, position)
	}
}

// Position freezes the receipt for retention with an accepted snapshot.
func (r *DurabilityReceipt) Position() DurabilityPosition {
	positions := append([]DurabilityPosition(nil), r.positions...)
	return NewDurabilityPosition(func(ctx context.Context) error {
		for _, position := range positions {
			if err := position.Wait(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}
