package provider_local

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/inproc"
)

// TestRewrapSessionEnvelopeEveryTime checks that each change of the account's
// sign-in keys reseals a mounted Session for the new key, and that a canceled
// rewrap does not report success.
func TestRewrapSessionEnvelopeEveryTime(t *testing.T) {
	// Mount an unlocked Session.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	account, sess, _ := setupMigrationClient(ctx, t, inproc.NewNetwork())

	// Replace the sign-in key and rewrap, often enough to meet a random skip.
	for range 20 {
		entity, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		entityID, err := peer.IDFromPrivateKey(entity)
		if err != nil {
			t.Fatal(err)
		}
		if err := account.RewrapSessionEnvelope(ctx, []*session.EntityKeypair{{PeerId: entityID.String()}}); err != nil {
			t.Fatal(err)
		}
		recovered, err := UnlockSessionFromEnvelope(ctx, sess.objStore, sess.tkr.id, []crypto.PrivKey{entity})
		if err != nil {
			t.Fatal(err)
		}
		if id, err := peer.IDFromPrivateKey(recovered); err != nil || id != sess.GetPeerId() {
			t.Fatalf("recovered Session %s, want %s: %v", id, sess.GetPeerId(), err)
		}
	}

	// Wait for a lock in progress, which wipes the keys in place.
	release, err := sess.lockTransition.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancelWait()
	if err := account.RewrapSessionEnvelope(waitCtx, nil); err == nil {
		t.Fatal("read the keys of a Session while it was locking")
	}
	release()

	// Refuse to report a canceled rewrap as done.
	canceled, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if err := account.RewrapSessionEnvelope(canceled, nil); err == nil {
		t.Fatal("canceled rewrap reported success")
	}
}
