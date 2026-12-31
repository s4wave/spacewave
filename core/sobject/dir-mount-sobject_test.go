package sobject_test

import (
	"testing"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/sirupsen/logrus"
)

// TestExMountUnserved mounts a SharedObject and a block store that no
// controller serves. Asked to return when idle, each mount must return nothing
// rather than fail on the reference it never got.
func TestExMountUnserved(t *testing.T) {
	// Start a bus without a provider.
	ctx := t.Context()
	b, _, err := cbc.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}

	// Mount both.
	so, soRef, err := sobject.ExMountSharedObject(ctx, b, sobject.NewSharedObjectRef("local", "account", "space", "space"), true, nil)
	if so != nil || soRef != nil || err != nil {
		t.Fatalf("shared object = %v, %v, %v, want nothing", so, soRef, err)
	}
	store, storeRef, err := bstore.ExMountBlockStore(ctx, b, &bstore.BlockStoreRef{ProviderResourceRef: &provider.ProviderResourceRef{
		Id: "space", ProviderId: "local", ProviderAccountId: "account",
	}}, true, nil)
	if store != nil || storeRef != nil || err != nil {
		t.Fatalf("block store = %v, %v, %v, want nothing", store, storeRef, err)
	}
}
