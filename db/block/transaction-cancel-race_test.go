package block

import (
	"context"
	"sync/atomic"
	"testing"
)

// TestWriteAtRootSkipsParentEncodeAfterCancel verifies that no encoder starts
// after the write is canceled. A canceled encoder closes its done channel
// without waiting for its own children, so a parent that took that channel as
// a finished child would marshal blocks those children still mutate.
func TestWriteAtRootSkipsParentEncodeAfterCancel(t *testing.T) {
	for range 64 {
		// Chain root -> mid -> leaf, where the leaf encode cancels the write.
		ctx, cancel := context.WithCancel(t.Context())
		var canceled, lateEncodes atomic.Bool
		late := func() ([]byte, error) {
			if canceled.Load() {
				lateEncodes.Store(true)
			}
			return nil, nil
		}
		tx, root := NewTransaction(NopStoreOps{}, nil, nil, nil)
		root.SetBlock(&transactionWorkerBlock{marshal: late}, true)
		mid := root.FollowRef(1, nil)
		mid.SetBlock(&transactionWorkerBlock{marshal: late}, true)
		mid.FollowRef(1, nil).SetBlock(&transactionWorkerBlock{marshal: func() ([]byte, error) {
			canceled.Store(true)
			cancel()
			return nil, nil
		}}, true)

		// The write fails, and neither ancestor encodes after the cancel.
		_, _, err := tx.Write(ctx, true)
		cancel()
		if err == nil {
			t.Fatal("canceled write returned no error")
		}
		if lateEncodes.Load() {
			t.Fatal("ancestor encoded after the write was canceled")
		}
	}
}
