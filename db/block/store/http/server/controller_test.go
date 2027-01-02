package block_store_http_server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_http "github.com/s4wave/spacewave/db/block/store/http"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	bifrost_http "github.com/s4wave/spacewave/net/http"
	"github.com/sirupsen/logrus"
)

// TestControllerFollowsReplacedStore checks that the handler serves the block
// store now on the bus after the store it was built on was removed, while a
// caller holds the handler throughout.
func TestControllerFollowsReplacedStore(t *testing.T) {
	// Run the controller and the first store on a bus.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	const storeID, prefix = "store", "/block"
	firstRef, relFirst := addStore(t, ctx, b, le, storeID, "first")
	relCtrl, err := b.AddController(ctx, NewController(b, NewConfig(storeID, false, prefix, 0)), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relCtrl()

	// Hold the handler, as a server with a request in flight does.
	_, _, held, err := bus.ExecOneOff(ctx, b, bifrost_http.NewLookupHTTPHandler(http.MethodGet, &url.URL{Path: prefix}, "holder"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	// Read the first store's block through the handler.
	srv := httptest.NewServer(bifrost_http.NewBusHandler(b, "client", false))
	defer srv.Close()
	baseURL, err := url.Parse(srv.URL + prefix)
	if err != nil {
		t.Fatal(err)
	}
	client := block_store_http.NewHTTPBlock(le, false, srv.Client(), baseURL, 0, false)
	if found, err := client.GetBlockExists(ctx, firstRef); err != nil || !found {
		t.Fatalf("first block found = %v, %v", found, err)
	}

	// Replace the store and wait for the handler to serve the second one.
	relFirst()
	secondRef, relSecond := addStore(t, ctx, b, le, storeID, "second")
	defer relSecond()
	for {
		found, err := client.GetBlockExists(ctx, secondRef)
		if err == nil && found {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("handler never served the second store: found = %v, %v", found, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// addStore adds an in-memory store holding one block to the bus and returns the
// block's ref and the store's release.
func addStore(t *testing.T, ctx context.Context, b bus.Bus, le *logrus.Entry, id, data string) (*block.BlockRef, func()) {
	t.Helper()

	// Add the store and wait for it on the bus.
	rel, err := b.AddController(ctx, block_store_inmem.NewController(le, &block_store_inmem.Config{BlockStoreId: id}), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, _, storeRef, err := block_store.ExLookupFirstBlockStore(ctx, b, id, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer storeRef.Release()

	// Store the block.
	ref, _, err := store.PutBlock(ctx, []byte(data), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	return ref, rel
}
