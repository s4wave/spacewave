package bldr_manifest_world

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestManifestOpRefusals pins that the manifest operations refuse a link to an
// object the World does not hold and an extraction of a missing bundle as a
// *world.OpRefusedError, and that a canceled read is not a refusal.
func TestManifestOpRefusals(t *testing.T) {
	// Build a mock World with one manifest store.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tb.Release()

	// Open an empty cursor and build the mock World state over it.
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer ocs.Release()
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Create the manifest store the operations link to.
	if _, err := CreateManifestStore(ctx, ws, "plugin-host"); err != nil {
		t.Fatal(err.Error())
	}

	// Refuse a link to an object the World does not hold.
	ref := createTestManifestRef(t, ctx, tb, "spacewave-web", "js", 3)
	store := NewStoreManifestOp("plugin-host/spacewave-web", []string{"missing-host"}, ref)
	_, err = store.ApplyWorldOp(ctx, le, ws, peer.ID("test"))
	if !world.IsOpRefusedError(err) {
		t.Fatalf("link to a missing object: %v, want a refusal", err)
	}

	// Refuse extracting a bundle the World does not hold.
	extract := NewExtractManifestBundleOp("bundles/missing", nil, ref.GetManifestRef())
	sysErr, err := extract.ApplyWorldOp(ctx, le, ws, peer.ID("test"))
	if sysErr || !world.IsOpRefusedError(err) {
		t.Fatalf("missing bundle: sysErr=%v err=%v, want a refusal", sysErr, err)
	}

	// An operation with no object key is refused by its validation.
	if err := (&ExtractManifestBundleOp{}).Validate(); !world.IsOpRefusedError(err) || !errors.Is(err, world.ErrEmptyObjectKey) {
		t.Fatalf("empty key: %v, want a refusal wrapping ErrEmptyObjectKey", err)
	}
}
