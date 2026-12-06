package identity

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

func TestNewKeypairWithBundleValidation(t *testing.T) {
	// Generate a fresh ML-DSA-65 + X-Wing PeerKeyBundle and wrap it in a Keypair.
	_, _, bundle, wantID, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	kp, err := NewKeypairWithBundle(bundle, "", nil)
	if err != nil {
		t.Fatalf("NewKeypairWithBundle: %v", err)
	}
	if kp.GetPeerId() != wantID.String() {
		t.Fatalf("peer_id = %q, want %q", kp.GetPeerId(), wantID.String())
	}
	if err := kp.Validate(); err != nil {
		t.Fatalf("Validate on valid PQ keypair: %v", err)
	}

	// A tampered bundle signature must be rejected by Keypair.Validate.
	tampered := kp.CloneVT()
	tampered.KeyBundle.BundleSignature[0] ^= 0xff
	if err := tampered.Validate(); err == nil {
		t.Fatal("expected Validate to reject tampered PeerKeyBundle signature")
	}
}
