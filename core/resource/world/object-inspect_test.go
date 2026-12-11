//go:build !js

package resource_world_test

import (
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// TestObjectInspectorRPCs checks InspectObjectStorage and ListObjectChangelog
// through the Resource RPC stack on a read transaction.
func TestObjectInspectorRPCs(t *testing.T) {
	// Start a World over the Resource client. The testbed World keeps no
	// changelog, so History reports it disabled.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()

	// Create an object with an empty root.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Release()
	obj, err := tx.CreateObject(ctx, "inspect/a", nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Open a read transaction for both inspector reads.
	readTx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer readTx.Release()

	// Inspect storage and expect an empty root that needs nothing.
	storage, err := readTx.InspectObjectStorage(ctx, &s4wave_world.InspectObjectStorageRequest{ObjectKey: "inspect/a"})
	if err != nil {
		t.Fatal(err.Error())
	}
	if !storage.GetEmptyRoot() || !storage.GetOfflineComplete() || storage.GetStoredBlocks() != 0 {
		t.Fatalf("expected an empty root, got %v", storage)
	}

	// List the object's changelog and expect it reported disabled.
	history, err := readTx.ListObjectChangelog(ctx, &s4wave_world.ListObjectChangelogRequest{ObjectKey: "inspect/a"})
	if err != nil {
		t.Fatal(err.Error())
	}
	if !history.GetChangelogDisabled() || len(history.GetEntries()) != 0 {
		t.Fatalf("expected a disabled changelog, got %v", history)
	}

	// Inspect an absent object and expect an error.
	if _, err := readTx.InspectObjectStorage(ctx, &s4wave_world.InspectObjectStorageRequest{ObjectKey: "inspect/absent"}); err == nil {
		t.Fatal("expected an error for an absent object")
	}
}
