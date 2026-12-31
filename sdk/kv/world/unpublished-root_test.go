package s4wave_kv_world_test

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
	"github.com/s4wave/spacewave/testbed"
)

// gatedWorld runs a hook before each World operation reaches the World.
type gatedWorld struct {
	world.WorldState
	// before runs before each operation. An error refuses the operation.
	before func() error
}

// ApplyWorldOp runs the hook, then applies or refuses the operation.
func (w *gatedWorld) ApplyWorldOp(ctx context.Context, op world.Operation, sender peer.ID) (uint64, bool, error) {
	if w.before != nil {
		if err := w.before(); err != nil {
			return 0, false, err
		}
	}
	return w.WorldState.ApplyWorldOp(ctx, op, sender)
}

// scanKv reads every key of the store in a new read transaction.
func scanKv(t *testing.T, ctx context.Context, store kvtx.Store) map[string]string {
	// Open a reader as another client does.
	t.Helper()
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read the whole range.
	got := make(map[string]string)
	if err := tx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		got[string(key)] = string(value)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// expectKv requires the store's readers to see exactly want.
func expectKv(t *testing.T, ctx context.Context, store kvtx.Store, when string, want map[string]string) {
	t.Helper()
	got := scanKv(t, ctx, store)
	if len(got) != len(want) {
		t.Fatalf("%s: readers see %v, want %v", when, got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s: readers see %v, want %v", when, got, want)
		}
	}
}

// TestUnpublishedRootStaysPrivate checks that a write is visible to the store's
// other readers only once the World holds it: not while the World operation
// runs, not after the World refused it, and exactly once after a commit.
func TestUnpublishedRootStaysPrivate(t *testing.T) {
	// Open a store on a typed World object with one committed key.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const objectKey = "kv/private"
	createEmptyKvStoreObject(t, ctx, tb.WorldState, objectKey)
	ws := &gatedWorld{WorldState: tb.WorldState}
	store, closeStore := openWorldBackedStore(t, ctx, ws, objectKey)
	defer closeStore()
	commitKvSet(t, ctx, store, "a", "old")
	committed := map[string]string{"a": "old"}
	root := getObjectRoot(t, ctx, tb.WorldState, objectKey)

	// Refuse the next write, reading the range while its operation runs.
	errRefused := errors.New("refused by the test World")
	ws.before = func() error {
		expectKv(t, ctx, store, "during a refused operation", committed)
		return errRefused
	}
	write := func() error {
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := tx.Set(ctx, []byte("a"), []byte("new")); err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, []byte("b"), []byte("new")); err != nil {
			t.Fatal(err)
		}
		return tx.Commit(ctx)
	}
	if err := write(); !errors.Is(err, errRefused) || !errors.Is(err, s4wave_kv_world.ErrCommitPersisted) {
		t.Fatalf("Commit = %v, want the World's refusal", err)
	}

	// The refused write is invisible here and in a store opened anew.
	expectKv(t, ctx, store, "after a refused operation", committed)
	reopened, closeReopened := openWorldBackedStore(t, ctx, tb.WorldState, objectKey)
	defer closeReopened()
	expectKv(t, ctx, reopened, "in a reopened store", committed)
	if !getObjectRoot(t, ctx, tb.WorldState, objectKey).EqualsRef(root) {
		t.Fatal("a refused operation moved the World root")
	}

	// Commit once and see exactly that revision in both places.
	ws.before = func() error {
		expectKv(t, ctx, store, "during the operation", committed)
		return nil
	}
	if err := write(); err != nil {
		t.Fatal(err)
	}
	committed = map[string]string{"a": "new", "b": "new"}
	expectKv(t, ctx, store, "after the commit", committed)
	again, closeAgain := openWorldBackedStore(t, ctx, tb.WorldState, objectKey)
	defer closeAgain()
	expectKv(t, ctx, again, "in a store opened after the commit", committed)
}
