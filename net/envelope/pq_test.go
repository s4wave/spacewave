package envelope

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestEnvelopeWithXWingBundles(t *testing.T) {
	// Generate two ML-DSA-65 + X-Wing recipient bundles for a 2-of-2 threshold envelope.
	sig1, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kem1Priv, kem1Pub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundle1, err := peer.NewPeerKeyBundle(sig1, kem1Pub)
	if err != nil {
		t.Fatal(err)
	}

	sig2, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kem2Priv, kem2Pub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundle2, err := peer.NewPeerKeyBundle(sig2, kem2Pub)
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte("post-quantum shamir secret envelope payload")
	env, err := BuildEnvelopeWithBundles(rand.Reader, "test pq envelope v1", payload, []*peer.PeerKeyBundle{bundle1, bundle2}, &EnvelopeConfig{
		Threshold: 1, // 2 shares required
		GrantConfigs: []*EnvelopeGrantConfig{
			{ShareCount: 1, KeypairIndexes: []uint32{0}},
			{ShareCount: 1, KeypairIndexes: []uint32{1}},
		},
	})
	if err != nil {
		t.Fatalf("BuildEnvelopeWithBundles failed: %v", err)
	}

	// Confirm every grant ciphertext uses the self-describing X-Wing KEM header.
	for i, g := range env.GetGrants() {
		if !peer.IsSealedKem(g.GetCiphertexts()[0]) {
			t.Fatalf("grant[%d] is not KEM-sealed", i)
		}
	}

	// Single KEM key recovers 1 of 2 shares and does not unlock.
	gotPartial, resPartial, err := UnlockEnvelopeWithKem("test pq envelope v1", env, nil, []crypto.KemPrivKey{kem1Priv})
	if err != nil || gotPartial != nil || resPartial.GetSuccess() || resPartial.GetSharesAvailable() != 1 {
		t.Fatalf("expected 1/2 partial unlock, got payload=%v res=%v err=%v", gotPartial, resPartial, err)
	}

	// Both KEM keys recover 2 of 2 shares and decrypt the payload.
	got, res, err := UnlockEnvelopeWithKem("test pq envelope v1", env, nil, []crypto.KemPrivKey{kem1Priv, kem2Priv})
	if err != nil || !res.GetSuccess() || !bytes.Equal(got, payload) {
		t.Fatalf("full PQ unlock failed: res=%v err=%v", res, err)
	}
}
