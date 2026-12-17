package world_block

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
)

// startSnapshotWait opens a read snapshot and starts a WaitObjectRev on a key
// that does not exist, returning when the wait holds its wake. It returns the
// snapshot and the channel the wait's result arrives on.
func startSnapshotWait(t *testing.T, ctx context.Context, engine *Engine) (*EngineTx, <-chan error) {
	t.Helper()

	// Open the snapshot and wait on a key no change will reach.
	reader, err := engine.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Discard)
	result := make(chan error, 1)
	go func() {
		_, err := reader.WaitObjectRev(ctx, "wait/absent", 1, true)
		result <- err
	}()

	// Wait until the wait holds its wake in the snapshot's World state.
	for RevWatchKeys(reader) != 1 {
		select {
		case err := <-result:
			t.Fatalf("wait ended before it waited: %v", err)
		default:
		}
		runtime.Gosched()
	}
	return reader, result
}

// TestEngineTxWaitObjectRevSnapshotEnds lists how a read snapshot's wait ends
// besides its context: the snapshot's discard reports tx.ErrDiscarded, and a
// retired engine reports world.ErrEngineRetired. Both are final, so neither
// retries on a refreshed reader.
func TestEngineTxWaitObjectRevSnapshotEnds(t *testing.T) {
	// The snapshot's own discard ends the wait with tx.ErrDiscarded.
	ctx := t.Context()
	engine := newRetirementTestEngine(t, ctx, nil)
	reader, result := startSnapshotWait(t, ctx, engine)
	reader.Discard()
	if err := <-result; !errors.Is(err, tx.ErrDiscarded) {
		t.Fatalf("wait after discard = %v, want tx.ErrDiscarded", err)
	}

	// The engine's retirement ends the wait with its own error, which is not
	// a discard to retry.
	_, result = startSnapshotWait(t, ctx, engine)
	if err := engine.Retire(); err != nil {
		t.Fatal(err)
	}
	err := <-result
	if !errors.Is(err, world.ErrEngineRetired) || errors.Is(err, tx.ErrDiscarded) {
		t.Fatalf("wait after retirement = %v, want world.ErrEngineRetired alone", err)
	}
}

// TestEngineTxWaitObjectRevSurvivesRefresh checks a wait on a read snapshot
// keeps waiting on the replacement when a storage invalidation refreshes the
// snapshot's reader, instead of ending with the replaced reader's discard.
func TestEngineTxWaitObjectRevSurvivesRefresh(t *testing.T) {
	// Start a wait, then replace the snapshot's reader beneath it.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine := newRetirementTestEngine(t, ctx, nil)
	reader, result := startSnapshotWait(t, ctx, engine)
	previous := reader.readTx.Load()
	if err := reader.refreshReadSnapshot(ctx, previous); err != nil {
		t.Fatal(err)
	}
	if reader.readTx.Load() == previous {
		t.Fatal("refresh kept the replaced reader")
	}

	// The wait moves to the replacement: it holds a wake there, and only the
	// context ends it.
	for RevWatchKeys(reader) != 1 {
		select {
		case err := <-result:
			t.Fatalf("wait ended by the refresh: %v", err)
		default:
		}
		runtime.Gosched()
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("wait after refresh = %v, want cancellation", err)
	}
}
