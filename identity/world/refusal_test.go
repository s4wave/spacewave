package identity_world

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
)

// TestFollowRefusals pins that the Follow helpers refuse a reference that is
// empty or names a record that is not the one asked for as a
// *world.OpRefusedError, and keep a failed read untyped.
func TestFollowRefusals(t *testing.T) {
	// Start a World testbed.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Store one keypair in the World.
	w := tb.WorldState
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(p.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := StoreKeypair(ctx, w, p.GetPeerID(), kp, false); err != nil {
		t.Fatal(err)
	}

	// Store a block that is not an identity record.
	created, _, err := world.CreateWorldObject(ctx, w, "example/not-identity", func(bcs *block.Cursor) error {
		bcs.SetBlock(block_mock.NewExample("not an identity record"), true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatal(err)
	}
	notIdentity, _, err := world.LookupRootRef(ctx, tb.Engine, "example/not-identity")
	if err != nil {
		t.Fatal(err)
	}

	// An empty reference is refused by each helper.
	empty := &bucket.ObjectRef{}
	if _, err := FollowKeypair(ctx, w.AccessWorldState, empty); !world.IsOpRefusedError(err) {
		t.Fatalf("empty keypair ref: %v, want a refusal", err)
	}
	if _, err := FollowEntity(ctx, w.AccessWorldState, empty); !world.IsOpRefusedError(err) {
		t.Fatalf("empty entity ref: %v, want a refusal", err)
	}
	if _, err := FollowDomainInfo(ctx, w.AccessWorldState, empty); !world.IsOpRefusedError(err) {
		t.Fatalf("empty domain info ref: %v, want a refusal", err)
	}

	// A block that is not the record asked for is refused.
	if _, err := FollowKeypair(ctx, w.AccessWorldState, notIdentity); !world.IsOpRefusedError(err) {
		t.Fatalf("keypair ref to another block: %v, want a refusal", err)
	}

	// Linking an object that is not in the World is refused.
	_, _, err = LinkObjectToKeypair(ctx, w, p.GetPeerID(), "missing/object", p.GetPeerID(), "", nil)
	if !world.IsOpRefusedError(err) || !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("link a missing object: %v, want a refusal wrapping ErrObjectNotFound", err)
	}

	// A canceled read is not a refusal.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	keypairRef, _, err := world.LookupRootRef(ctx, tb.Engine, NewKeypairKey(p.GetPeerID().String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FollowKeypair(canceled, w.AccessWorldState, keypairRef); err != nil && world.IsOpRefusedError(err) {
		t.Fatalf("canceled read: %v, want no refusal", err)
	}
}
