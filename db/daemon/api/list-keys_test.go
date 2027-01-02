package hydra_api

import (
	"context"
	"slices"
	"testing"

	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// reusedKeyStore passes every scanned key in one buffer, as a store may: a key
// is valid only until the callback returns.
type reusedKeyStore struct {
	object.ObjectStore
	// keys are the keys of the store.
	keys []string
}

// NewTransaction returns a transaction over the keys.
func (s *reusedKeyStore) NewTransaction(context.Context, bool) (kvtx.Tx, error) {
	return &reusedKeyTx{keys: s.keys}, nil
}

// reusedKeyTx is a transaction of a reusedKeyStore.
type reusedKeyTx struct {
	kvtx.Tx
	// keys are the keys to scan.
	keys []string
}

// ScanPrefix passes each key in the same buffer.
func (t *reusedKeyTx) ScanPrefix(_ context.Context, _ []byte, cb func(key, value []byte) error) error {
	var buf []byte
	for _, key := range t.keys {
		buf = append(buf[:0], key...)
		if err := cb(buf, nil); err != nil {
			return err
		}
	}
	return nil
}

// Discard does nothing.
func (t *reusedKeyTx) Discard() {}

// storeHandle is a handle to one object store.
type storeHandle struct {
	volume.ObjectStoreHandle
	// store is the object store.
	store object.ObjectStore
}

// GetObjectStore returns the object store.
func (h *storeHandle) GetObjectStore() object.ObjectStore { return h.store }

// TestListKeysKeepsEachKey checks that a listing copies the keys it returns out
// of the buffer of the scan.
func TestListKeysKeepsEachKey(t *testing.T) {
	// Serve an object store on a bus.
	b, _, err := controllerbus_core.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	store := &reusedKeyStore{keys: []string{"aa", "bb", "cc"}}
	release, err := b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		if _, ok := di.GetDirective().(volume.BuildObjectStoreAPI); !ok {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]volume.BuildObjectStoreAPIValue{&storeHandle{store: store}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// List its keys.
	api := &API{bus: b}
	resp, err := api.ObjectStoreOp(t.Context(), &ObjectStoreOpRequest{
		Op: ObjectStoreOp_ObjectStoreOp_LIST_KEYS, StoreName: "store", VolumeId: "volume",
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, key := range resp.GetKeys() {
		got = append(got, string(key))
	}
	if !slices.Equal(got, store.keys) {
		t.Fatalf("keys = %q, want %q", got, store.keys)
	}
}
