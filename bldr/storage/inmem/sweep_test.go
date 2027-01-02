package storage_inmem

import (
	"context"
	"errors"
	"testing"
	"time"

	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// TestOpenVolumeCanceledDoesNotLeaveGhostVolume verifies a canceled open on an
// absent volume leaves HasVolume false.
func TestOpenVolumeCanceledDoesNotLeaveGhostVolume(t *testing.T) {
	st := NewInmemStorage("mem")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := st.openVolume(ctx, "ghost")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if st.HasVolume("ghost") {
		t.Fatal("canceled openVolume left a ghost entry in InmemStorage")
	}
}

// TestOpenVolumeRetriesAfterDeleteWhileWaiting verifies a waiter blocked on a
// volume lease does not acquire a detached store after DeleteVolume runs.
func TestOpenVolumeRetriesAfterDeleteWhileWaiting(t *testing.T) {
	// Hold the initial lease on "vol".
	st := NewInmemStorage("mem")
	ctx := t.Context()
	store1, rel1, err := st.openVolume(ctx, "vol")
	if err != nil {
		t.Fatal(err)
	}

	// Start a second opener that blocks on vol1's lease.
	type openRes struct {
		store store_kvtx.Store
		rel   func()
		err   error
	}
	resCh := make(chan openRes, 1)
	go func() {
		s, r, e := st.openVolume(ctx, "vol")
		resCh <- openRes{store: s, rel: r, err: e}
	}()

	// Let the second opener enter vol.lease.Lock, then delete the volume and release lease 1.
	time.Sleep(20 * time.Millisecond)
	if err := st.DeleteVolume(ctx, "vol"); err != nil {
		t.Fatal(err)
	}
	rel1()

	// The waiter must receive a fresh live store, not the deleted store1.
	res := <-resCh
	if res.err != nil {
		t.Fatalf("waiter openVolume failed: %v", res.err)
	}
	defer res.rel()
	if res.store == store1 {
		t.Fatal("waiter returned the deleted store instead of reopening a live volume")
	}
	if !st.HasVolume("vol") {
		t.Fatal("expected reopened volume to be registered in storage")
	}
}
