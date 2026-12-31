package bstore_world_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/core/bstore"
	bstore_world "github.com/s4wave/spacewave/core/bstore/world"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/db/block"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
)

// stateKeys maps each block store state object in a World to the block store
// ID in its body.
type stateKeys map[string]string

// TestStagedStatePrivateUntilCommit stages block store states in a World
// transaction, abandons it, and checks that other readers and an isolated copy
// of the database keep the old states with their blocks. One commit must then
// show exactly the staged states.
func TestStagedStatePrivateUntilCommit(t *testing.T) {
	// Commit two states.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "world")
	tb := openStateWorld(t, path)
	old := make(stateKeys)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		return errors.Join(applyState(ctx, tb, ws, old, "a"), applyState(ctx, tb, ws, old, "b"))
	}); err != nil {
		t.Fatal(err)
	}
	oldSeqno := expectWorldStates(t, tb, old)

	// Keep a reader open and stage two more beside it.
	reader := openWorldTx(t, tb, false)
	defer reader.Discard()
	stage := func() (world.Tx, stateKeys) {
		tx, next := openWorldTx(t, tb, true), maps.Clone(old)
		if err := errors.Join(applyState(ctx, tb, tx, next, "c"), applyState(ctx, tb, tx, next, "d")); err != nil {
			t.Fatal(err)
		}
		if got := readStates(t, tx); !maps.Equal(got, next) {
			t.Fatalf("the writer reads %v, want %v", got, next)
		}
		return tx, next
	}
	abandoned, _ := stage()
	if seqno := expectWorldStates(t, tb, old); seqno != oldSeqno {
		t.Fatalf("staging moved the World from revision %d to %d", oldSeqno, seqno)
	}
	staged := copyWorld(t, path)

	// Abandoning the transaction leaves the old revision. The copy taken in
	// the middle opens only now: it has the World's identity, so its engine
	// waits for the same writer.
	abandoned.Discard()
	if seqno := expectWorldStates(t, tb, old); seqno != oldSeqno {
		t.Fatalf("an abandoned transaction moved the World from revision %d to %d", oldSeqno, seqno)
	}
	expectWorldCopy(t, staged, old, oldSeqno)
	expectWorldCopy(t, copyWorld(t, path), old, oldSeqno)

	// One commit shows the staged states, here and in a new copy.
	committed, next := stage()
	defer committed.Discard()
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	newSeqno := expectWorldStates(t, tb, next)
	if newSeqno <= oldSeqno {
		t.Fatalf("the commit left the World at revision %d, was %d", newSeqno, oldSeqno)
	}
	expectWorldCopy(t, copyWorld(t, path), next, newSeqno)
	if got := readStates(t, reader); !maps.Equal(got, old) {
		t.Fatalf("the open reader moved to %v, want %v", got, old)
	}
}

// openStateWorld opens the World in the database at path.
func openStateWorld(t *testing.T, path string) *testbed.Testbed {
	t.Helper()
	tb, err := testbed.WithTestbedOptions(
		t.Context(),
		[]db_testbed.Option{db_testbed.WithVolumeConfig(&volume_s4db.Config{Path: path})},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	return tb
}

// openWorldTx opens a transaction on the World.
func openWorldTx(t *testing.T, tb *testbed.Testbed, write bool) world.Tx {
	t.Helper()
	tx, err := tb.Engine.NewTransaction(t.Context(), write)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// applyState applies the operation that records a block store and adds its
// object to states.
func applyState(ctx context.Context, tb *testbed.Testbed, ws world.WorldState, states stateKeys, id string) error {
	states[bstore_world.NewBlockStoreStateKey("local", "account", id)] = id
	_, err := bstore_world.NewUpdateBlockStoreStateOp(&bstore_world.BlockStoreState{
		Ref: &bstore.BlockStoreRef{ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                id,
			ProviderId:        "local",
			ProviderAccountId: "account",
		}},
	}, true).ApplyWorldOp(ctx, tb.Logger, ws, tb.Volume.GetPeerID())
	return err
}

// readStates reads every block store state and its body.
func readStates(t *testing.T, ws world.WorldState) stateKeys {
	// List the objects.
	t.Helper()
	states := make(stateKeys)
	it := ws.IterateObjects(t.Context(), bstore_world.BlockStoreStatePrefix, false)
	defer it.Close()
	for it.Next() {
		states[it.Key()] = ""
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}

	// Read the block each one refers to.
	for key := range states {
		if _, _, err := world.AccessWorldObject(t.Context(), ws, key, false, func(bcs *block.Cursor) error {
			state, err := bstore_world.UnmarshalBlockStoreState(t.Context(), bcs)
			states[key] = state.GetRef().GetProviderResourceRef().GetId()
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return states
}

// expectWorldStates checks the states a new reader sees and returns the World's
// sequence number.
func expectWorldStates(t *testing.T, tb *testbed.Testbed, want stateKeys) uint64 {
	// Compare the states.
	t.Helper()
	tx := openWorldTx(t, tb, false)
	defer tx.Discard()
	if got := readStates(t, tx); !maps.Equal(got, want) {
		t.Fatalf("states = %v, want %v", got, want)
	}

	// Read the revision they belong to.
	seqno, err := tx.GetSeqno(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return seqno
}

// copyWorld copies the database file as it stands beside its open owner.
func copyWorld(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

// expectWorldCopy checks the World in a copy of the database, which reads its
// blocks from the copy alone.
func expectWorldCopy(t *testing.T, path string, want stateKeys, seqno uint64) {
	t.Helper()
	tb := openStateWorld(t, path)
	defer tb.Release()
	if got := expectWorldStates(t, tb, want); got != seqno {
		t.Fatalf("the copy is at revision %d, want %d", got, seqno)
	}
}
