package node_controller

import (
	"testing"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/sirupsen/logrus"
)

// TestBlockStoreRefHandlerTracksStores checks the handler registers a published
// block store under its id and forgets it when the value is removed.
func TestBlockStoreRefHandlerTracksStores(t *testing.T) {
	// Build a controller with no loaded buckets and its block store handler.
	c := NewController(&Config{}, logrus.NewEntry(logrus.New()), nil)
	h := newBlockStoreRefHandler(c)
	store := block_store.NewStore("test-store", block.StoreOps(nil))
	av := directive.NewAttachedValue(1, store)

	// Publish the store and verify it is registered under its id.
	h.HandleValueAdded(nil, av)
	if got := c.blockStores["test-store"]; got != store {
		t.Fatalf("registered store = %v, want the published store", got)
	}

	// Remove the store and verify it is forgotten.
	h.HandleValueRemoved(nil, av)
	if _, ok := c.blockStores["test-store"]; ok {
		t.Fatal("store still registered after its value was removed")
	}
}
