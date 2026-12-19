//go:build !js && !wasip1

package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// TestFenceRefusesSharedObjectCreate checks that a fence refuses creates
// until it is released, and that release is idempotent.
func TestFenceRefusesSharedObjectCreate(t *testing.T) {
	// Open an account and fence it.
	ctx := context.Background()
	a, _, release := openRehearsalAccount(ctx, t, t.TempDir(), nil)
	defer release()
	before := len(a.soListCtr.GetValue().GetSharedObjects())
	unfence, err := a.FenceSharedObjects(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// A create under the fence is refused and lists nothing.
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	if _, err := a.CreateSharedObject(ctx, ulid.NewULID(), meta, "", ""); !errors.Is(err, ErrSharedObjectsFenced) {
		unfence()
		t.Fatalf("expected ErrSharedObjectsFenced, got %v", err)
	}
	if n := len(a.soListCtr.GetValue().GetSharedObjects()); n != before {
		unfence()
		t.Fatalf("the fenced create listed a shared object: %d, was %d", n, before)
	}

	// Released twice, as the transfer's exit and stop paths may, the fence
	// lets creates through.
	unfence()
	unfence()
	if _, err := a.CreateSharedObject(ctx, ulid.NewULID(), meta, "", ""); err != nil {
		t.Fatal(err)
	}
}

// TestFenceWaitsForCreateInFlight checks that the fence returns only after a
// create that passed the check has finished its list write, that a canceled
// wait holds no fence, and that the stored list read after the fence holds
// the create.
func TestFenceWaitsForCreateInFlight(t *testing.T) {
	// Open an account and start a list write, as a create past its fence
	// check does.
	ctx := context.Background()
	a, _, release := openRehearsalAccount(ctx, t, t.TempDir(), nil)
	defer release()
	writeDone, err := a.beginListWrite()
	if err != nil {
		t.Fatal(err)
	}
	defer writeDone()

	// A fence whose wait is canceled fails and holds nothing.
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := a.FenceSharedObjects(cctx); err == nil {
		t.Fatal("expected the canceled fence wait to fail")
	}
	if err := a.refuseFenced(); err != nil {
		t.Fatalf("a canceled fence is still held: %v", err)
	}

	// A fence waits while the write is counted.
	type fenced struct {
		release func()
		err     error
	}
	fencing := make(chan fenced, 1)
	go func() {
		rel, err := a.FenceSharedObjects(ctx)
		fencing <- fenced{rel, err}
	}()
	select {
	case <-fencing:
		t.Fatal("the fence returned while a create was writing")
	case <-time.After(100 * time.Millisecond):
	}

	// The waiting fence already refuses new creates.
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	if _, err := a.CreateSharedObject(ctx, ulid.NewULID(), meta, "", ""); !errors.Is(err, ErrSharedObjectsFenced) {
		t.Fatalf("expected ErrSharedObjectsFenced, got %v", err)
	}

	// The fence returns once the write ends.
	writeDone()
	var f fenced
	select {
	case f = <-fencing:
	case <-time.After(10 * time.Second):
		t.Fatal("the fence did not return after the create ended")
	}
	if f.err != nil {
		t.Fatal(f.err)
	}
	f.release()

	// The stored list holds a committed create.
	id := ulid.NewULID()
	if _, err := a.CreateSharedObject(ctx, id, meta, "", ""); err != nil {
		t.Fatal(err)
	}
	list, err := a.ReadSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !listsSharedObject(list, id) {
		t.Fatalf("the stored list lacks the created shared object %s", id)
	}
}
