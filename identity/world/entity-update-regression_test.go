package identity_world

import (
	"context"
	"crypto/rand"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	uuid "github.com/satori/go.uuid"
)

// buildTestEntity creates a signed Entity with keypairCount Ed25519 keypairs.
func buildTestEntity(tb testing.TB, keypairCount int) (*identity.Entity, peer.ID) {
	// Generate the primary keypair and build the Entity record.
	tb.Helper()
	ent := identity.NewEntity("example.com", "alice", uuid.NewV4().String())
	var sender peer.ID
	for i := range keypairCount {
		priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			tb.Fatal(err)
		}
		ekp, err := identity.EntityKeypairWithPubKey("example.com", "alice", priv.GetPublic(), "", nil)
		if err != nil {
			tb.Fatal(err)
		}
		if err := ent.AppendKeypair(priv, ekp); err != nil {
			tb.Fatal(err)
		}
		if i == 0 {
			sender, err = peer.IDFromPrivateKey(priv)
			if err != nil {
				tb.Fatal(err)
			}
		}
	}
	return ent, sender
}

// TestStoreEntityLinksAllKeypairs verifies StoreEntity persists the Entity and
// links all of its keypairs after deduplicating verification in ApplyWorldOp.
func TestStoreEntityLinksAllKeypairs(t *testing.T) {
	// Start an isolated World testbed and store an Entity with three keypairs.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	ent, sender := buildTestEntity(t, 3)

	// Store the Entity and confirm its object and linked keypairs exist.
	if _, _, err := StoreEntity(ctx, tb.WorldState, sender, ent); err != nil {
		t.Fatalf("StoreEntity: %v", err)
	}
	entKey := NewEntityKey("example.com", "alice")
	got, state, err := LookupEntity(ctx, tb.WorldState, entKey)
	world.ReleaseObjectState(state)
	if err != nil || got == nil {
		t.Fatalf("LookupEntity: got=%v err=%v", got, err)
	}
	kpKeys, err := ListEntityKeypairs(ctx, tb.WorldState, entKey)
	if err != nil {
		t.Fatalf("ListEntityKeypairs: %v", err)
	}
	if len(kpKeys) != 3 {
		t.Fatalf("linked keypairs = %d, want 3", len(kpKeys))
	}
}

// BenchmarkEntityUpdateOp compares ApplyWorldOp at n=10 and 10n=100 keypairs.
func BenchmarkEntityUpdateOp(b *testing.B) {
	for _, n := range []int{10, 100} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			// Prepare a World testbed and a pre-staged Entity with n keypairs.
			ctx := context.Background()
			tb, err := world_testbed.Default(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer tb.Release()
			ent, sender := buildTestEntity(b, n)
			if _, _, err := StoreEntity(ctx, tb.WorldState, sender, ent); err != nil {
				b.Fatal(err)
			}
			entRef, _, err := world.LookupRootRef(ctx, tb.Engine, NewEntityKey("example.com", "alice"))
			if err != nil {
				b.Fatal(err)
			}
			op := NewEntityUpdateOp(entRef)

			// Measure ApplyWorldOp latency over the same staged entity.
			b.ResetTimer()
			for b.Loop() {
				if _, err := op.ApplyWorldOp(ctx, nil, tb.WorldState, sender); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
