package webrtc

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

// TestPeerKeyAnnouncement checks that an announced key seals signals its sender
// opens, and that a key is refused for any other sender.
func TestPeerKeyAnnouncement(t *testing.T) {
	// Announce the key of a peer whose ID hashes it.
	signing, kemPriv, bundle, id, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	priv := peer.WrapBundlePrivKey(signing, kemPriv, bundle)
	msg, err := encodePeerKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if !isPeerKey(msg) || isPeerKey(msg[:2]) || isPeerKey(nil) {
		t.Fatal("the announcement is not told apart by its magic")
	}

	// Seal a signal with it.
	kemPub, err := decodePeerKey(msg, id)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := EncodeWebRtcSignalWithKem(&WebRtcSignal{Body: &WebRtcSignal_RequestOffer{RequestOffer: 7}}, kemPub)
	if err != nil {
		t.Fatal(err)
	}
	if isPeerKey(sealed) {
		t.Fatal("a sealed signal reads as an announcement")
	}
	if sig, err := DecodeWebRtcSignal(sealed, priv); err != nil || sig.GetRequestOffer() != 7 {
		t.Fatalf("the sender opened %v, %v", sig, err)
	}

	// Refuse it from another peer, and any changed byte of it.
	_, _, _, other, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodePeerKey(msg, other); err == nil {
		t.Fatal("a peer announced the key of another")
	}
	for i := len(peerKeyMagic); i < len(msg); i += 97 {
		changed := bytes.Clone(msg)
		changed[i] ^= 1
		if _, err := decodePeerKey(changed, id); err == nil {
			t.Fatalf("a bundle changed at byte %d was accepted", i)
		}
	}

	// A peer whose ID embeds its key announces nothing.
	plain, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	plainPriv, err := plain.GetPrivKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := encodePeerKey(plainPriv); err != nil || msg != nil {
		t.Fatalf("an embedded key was announced: %d bytes, %v", len(msg), err)
	}
}
