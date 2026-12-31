package s4wave_kv_world_test

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/testbed"
)

// TestCloseDuringCommit checks that a store closed while a commit waits for its
// World operation, as when the committing client disconnects, lets the commit
// finish on the stage and then releases the stage once.
func TestCloseDuringCommit(t *testing.T) {
	// Open a store whose World operation closes it.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const objectKey = "kv/close-commit"
	createEmptyKvStoreObject(t, ctx, tb.WorldState, objectKey)
	stages := &retiringWorld{WorldState: tb.WorldState}
	ws := &gatedWorld{WorldState: stages}
	store, closeStore := openWorldBackedStore(t, ctx, ws, objectKey)
	ws.before = func() error {
		closeStore()
		if n := stages.first.released.Load(); n != 0 {
			t.Errorf("released the stage %d times under an open commit", n)
		}
		return nil
	}

	// The commit lands although its store closed under it.
	commitKvSet(t, ctx, store, "a", "kept")
	if n := stages.first.released.Load(); n != 1 {
		t.Fatalf("released the stage %d times after the commit, want one", n)
	}
	reopened, closeReopened := openWorldBackedStore(t, ctx, tb.WorldState, objectKey)
	defer closeReopened()
	expectKv(t, ctx, reopened, "after the commit", map[string]string{"a": "kept"})

	// The closed store refuses transactions instead of using its old stage.
	for _, write := range []bool{false, true} {
		if tx, err := store.NewTransaction(ctx, write); !errors.Is(err, kvtx.ErrInvalidSnapshot) {
			if err == nil {
				tx.Discard()
			}
			t.Fatalf("NewTransaction(write=%v) on a closed store = %v, want ErrInvalidSnapshot", write, err)
		}
	}
}
