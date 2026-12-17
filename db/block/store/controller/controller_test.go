package block_store_controller_test

import (
	"errors"
	"testing"

	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	"github.com/sirupsen/logrus"
)

// TestControllerRejectsEmptyBlockStoreID checks the controller fails to build a
// store with no id instead of publishing a store no bucket can address.
func TestControllerRejectsEmptyBlockStoreID(t *testing.T) {
	// Start an in-memory block store controller configured with no store id.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	ctrl := block_store_inmem.NewController(le, &block_store_inmem.Config{})
	defer ctrl.Close()
	if err := ctrl.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Wait for the store build and verify it fails with the empty-id error.
	store, ref, err := ctrl.WaitBlockStore(ctx)
	if err == nil {
		ref.Release()
		t.Fatalf("built store %q with an empty id, want error", store.GetID())
	}
	if !errors.Is(err, block_store.ErrBlockStoreIDEmpty) {
		t.Fatalf("WaitBlockStore error = %v, want ErrBlockStoreIDEmpty", err)
	}
}

// TestControllerBuildsNamedBlockStore checks a store with an id is built.
func TestControllerBuildsNamedBlockStore(t *testing.T) {
	// Start an in-memory block store controller with a store id.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	ctrl := block_store_inmem.NewController(le, &block_store_inmem.Config{BlockStoreId: "test-store"})
	defer ctrl.Close()
	if err := ctrl.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Wait for the store build and verify the published id.
	store, ref, err := ctrl.WaitBlockStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	if got := store.GetID(); got != "test-store" {
		t.Fatalf("store id = %q, want test-store", got)
	}
}
