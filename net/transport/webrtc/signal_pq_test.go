package webrtc

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestWebRtcSignalWithXWingKem(t *testing.T) {
	// Generate an X-Wing KEM keypair and seal a WebRtcSignal.
	decKey, encKey, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	orig := &WebRtcSignal{
		Body: &WebRtcSignal_RequestOffer{RequestOffer: 42},
	}
	sealed, err := EncodeWebRtcSignalWithKem(orig, encKey)
	if err != nil {
		t.Fatalf("EncodeWebRtcSignalWithKem failed: %v", err)
	}
	if !peer.IsSealedKem(sealed) {
		t.Fatal("expected WebRtcSignal ciphertext to carry KEM header")
	}

	// Decode with the matching KEM private key.
	got, err := DecodeWebRtcSignalWithKem(sealed, nil, decKey)
	if err != nil {
		t.Fatalf("DecodeWebRtcSignalWithKem failed: %v", err)
	}
	if got.GetRequestOffer() != 42 {
		t.Fatalf("decoded WebRtcSignal body mismatch: got %d want 42", got.GetRequestOffer())
	}
}
