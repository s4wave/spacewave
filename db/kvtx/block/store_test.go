package kvtx_block

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/sirupsen/logrus"
)

// TestStore tests the kvtx block store.
func TestStore(t *testing.T) {
	// Create a logger for the KV Store testbed.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start a testbed for KV Store operations.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the KV Store.
	bls, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Construct the KV Store with a root commit callback.
	st, err := NewStore(ctx, le, bls, func(nref *bucket.ObjectRef) error {
		le.Infof("root ref committed: %v", nref.MarshalString())
		return nil
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Exercise the KV Store transaction contract.
	if err := kvtx_kvtest.TestAll(ctx, st); err != nil {
		t.Fatal(err.Error())
	}
}

// TestFailedCursorSwap keeps the previous generation live when the next root
// cannot be read, and releases it once after the last reader finishes.
func TestFailedCursorSwap(t *testing.T) {
	// Keep a reader on the initial empty store.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	root, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	store, err := NewStore(ctx, le, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Discard()

	// A missing block must not replace the store's snapshot or take its release.
	missing, err := block.BuildBlockRef([]byte("absent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	bad := root.Clone()
	defer bad.Release()
	bad.SetRootRef(missing)
	if err := store.SetRootCursor(ctx, bad, func() { t.Error("released after failed replacement") }); err == nil {
		t.Fatal("accepted missing root")
	}
	if !store.GetRootRef().EqualsRef(root.GetRef()) {
		t.Fatal("failed replacement changed the root")
	}

	// Closing a store with an open reader defers the release until Discard.
	releases := 0
	store.ReleaseRoot(func() { releases++ })
	if releases != 0 {
		t.Fatal("released before reader finished")
	}
	reader.Discard()
	reader.Discard()
	if releases != 1 {
		t.Fatalf("released %d times, want one", releases)
	}
}
