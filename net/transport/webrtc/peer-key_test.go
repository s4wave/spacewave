package webrtc

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// keyTestSignal is a signaling session that records the messages sent over it.
type keyTestSignal struct {
	presenceTestSignal
	// mtx guards the fields below.
	mtx sync.Mutex
	// failures is the number of sends left to refuse.
	failures int
	// sent holds the accepted messages.
	sent [][]byte
}

// Send records msg, or refuses it while failures remain.
func (s *keyTestSignal) Send(_ context.Context, msg []byte) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.failures != 0 {
		s.failures--
		return errors.New("send refused")
	}
	s.sent = append(s.sent, bytes.Clone(msg))
	return nil
}

// count returns how many times msg was sent.
func (s *keyTestSignal) count(msg []byte) int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	var n int
	for _, sent := range s.sent {
		if bytes.Equal(sent, msg) {
			n++
		}
	}
	return n
}

// refuse makes the next n sends fail.
func (s *keyTestSignal) refuse(n int) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.failures = n
}

// messages returns the accepted messages.
func (s *keyTestSignal) messages() [][]byte {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return slices.Clone(s.sent)
}

// newHashedKey generates a private key whose peer ID only hashes its key.
func newHashedKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	signing, kemPriv, bundle, id, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	return peer.WrapBundlePrivKey(signing, kemPriv, bundle), id
}

// newEmbeddedKey generates a private key whose peer ID embeds its key.
func newEmbeddedKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := p.GetPrivKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return priv, p.GetPeerID()
}

// announcementOf encodes the announcement of priv.
func announcementOf(t *testing.T, priv crypto.PrivKey) []byte {
	t.Helper()
	msg, err := encodePeerKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// newKeyTestTracker builds a tracker from local to remote, which is present at
// epoch 1 on the returned signaling session.
func newKeyTestTracker(t *testing.T, local crypto.PrivKey, remote peer.ID) (*sessionTracker, *attachedSignal, *keyTestSignal) {
	t.Helper()
	remotePub, _ := remote.ExtractPublicKey()
	le := logrus.NewEntry(logrus.New())
	sess := &keyTestSignal{}
	sig := &attachedSignal{session: sess, cancel: func() {}, epoch: 1}
	return &sessionTracker{
		w:       &WebRTC{le: le, conf: &Config{}, privKey: local, peerKey: announcementOf(t, local)},
		le:      le,
		peerID:  remote,
		peerPub: remotePub,
		signals: []*attachedSignal{sig},
	}, sig, sess
}

// mustHandleKeySignal hands msg to s and requires it to be a key signal.
func mustHandleKeySignal(t *testing.T, s *sessionTracker, msg []byte) {
	t.Helper()
	if handled, err := s.handleKeySignal(msg); !handled || err != nil {
		t.Fatalf("handleKeySignal = %v, %v, want a handled signal", handled, err)
	}
}

// TestPeerKeyAnnouncement checks that an announced key seals signals its sender
// opens, and that a key is refused for any other sender.
func TestPeerKeyAnnouncement(t *testing.T) {
	// Announce the key of a peer whose ID hashes it.
	priv, id := newHashedKey(t)
	msg := announcementOf(t, priv)
	if !isPeerKey(msg) || isPeerKey(msg[:2]) || isPeerKey(nil) {
		t.Fatal("the announcement is not told apart by its magic")
	}

	// Seal a signal with it.
	local, _ := newHashedKey(t)
	s, _, _ := newKeyTestTracker(t, local, id)
	mustHandleKeySignal(t, s, msg)
	kemPub, err := s.awaitPeerKey(t.Context())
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
	_, other := newHashedKey(t)
	s, _, _ = newKeyTestTracker(t, local, other)
	if _, err := s.handleKeySignal(msg); err == nil || s.peerKem != nil {
		t.Fatal("a peer announced the key of another")
	}
	for i := len(peerKeyMagic); i < len(msg); i += 97 {
		changed := bytes.Clone(msg)
		changed[i] ^= 1
		s, _, _ := newKeyTestTracker(t, local, id)
		if _, err := s.handleKeySignal(changed); err == nil || s.peerKem != nil {
			t.Fatalf("a bundle changed at byte %d was accepted", i)
		}
	}

	// Refuse a valid bundle that carries no key to seal with.
	signing, _, _, _, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	signOnly, err := peer.NewPeerKeyBundle(signing, nil)
	if err != nil {
		t.Fatal(err)
	}
	signOnlyID, err := peer.IDFromBundle(signOnly)
	if err != nil {
		t.Fatal(err)
	}
	data, err := signOnly.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ = newKeyTestTracker(t, local, signOnlyID)
	if _, err := s.handleKeySignal(append([]byte(peerKeyMagic), data...)); !errors.Is(err, peer.ErrNoKemKey) || s.peerKem != nil {
		t.Fatalf("refused a bundle without a KEM key with %v, want %v", err, peer.ErrNoKemKey)
	}

	// A peer whose ID embeds its key announces nothing.
	plain, _ := newEmbeddedKey(t)
	if msg := announcementOf(t, plain); msg != nil {
		t.Fatalf("an embedded key was announced: %d bytes", len(msg))
	}
}

// TestEncodePeerKeyRequiresKem checks that an identity that cannot receive
// sealed signals is refused before the transport starts.
func TestEncodePeerKeyRequiresKem(t *testing.T) {
	// Split an identity into its halves.
	signing, kemPriv, bundle, _, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	signOnly, err := peer.NewPeerKeyBundle(signing, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Give one bundle an empty key.
	empty := signOnly.CloneVT()
	empty.KemKey = &crypto.EncapsulationKey{}

	// Refuse an identity that lacks either half, or a bundle for a hashed ID.
	for name, priv := range map[string]crypto.PrivKey{
		"public":  peer.WrapBundlePrivKey(signing, kemPriv, signOnly),
		"empty":   peer.WrapBundlePrivKey(signing, kemPriv, empty),
		"private": peer.WrapBundlePrivKey(signing, nil, bundle),
		"bundled": signing,
	} {
		if _, err := encodePeerKey(priv); !errors.Is(err, peer.ErrNoKemKey) {
			t.Errorf("without the %s half: %v, want %v", name, err, peer.ErrNoKemKey)
		}
	}
}

// TestPeerKeyHashedBeforeVerify checks that a bundle of another peer is refused
// by its hash, before its signature costs a verification.
func TestPeerKeyHashedBeforeVerify(t *testing.T) {
	// Break the signature, which the hash does not cover.
	signing, kemPriv, bundle, id, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle.BundleSignature[0] ^= 1
	msg := announcementOf(t, peer.WrapBundlePrivKey(signing, kemPriv, bundle))

	// Another peer is refused before the signature is read.
	_, other := newHashedKey(t)
	if _, err := decodePeerKey(msg, other); err == nil || errors.Is(err, peer.ErrSignatureInvalid) {
		t.Fatalf("refused with %v, want a peer ID mismatch", err)
	}

	// The peer itself is refused for the signature.
	local, _ := newHashedKey(t)
	s, _, _ := newKeyTestTracker(t, local, id)
	if _, err := s.handleKeySignal(msg); !errors.Is(err, peer.ErrSignatureInvalid) {
		t.Fatalf("refused with %v, want %v", err, peer.ErrSignatureInvalid)
	}
}

// TestRepeatedPeerKeyIgnored checks that an announcement of a known key wakes no
// waiter and is not read again.
func TestRepeatedPeerKeyIgnored(t *testing.T) {
	// Learn the key once.
	remote, id := newHashedKey(t)
	msg := announcementOf(t, remote)
	local, _ := newHashedKey(t)
	s, _, _ := newKeyTestTracker(t, local, id)
	mustHandleKeySignal(t, s, msg)

	// Repeat it, and send one that could not be read.
	_, _, changed := s.snapshot()
	mustHandleKeySignal(t, s, msg)
	mustHandleKeySignal(t, s, []byte(peerKeyMagic+"\xff"))
	select {
	case <-changed:
		t.Fatal("a repeated announcement woke the tracker")
	default:
	}
}

// TestSealedSignalWithKeyMagic checks that a sealed signal whose first bytes
// happen to be the magic is left to the signal decoder.
func TestSealedSignalWithKeyMagic(t *testing.T) {
	sealed := []byte(peerKeyMagic + "the rest of a legacy ciphertext")
	embedded, embeddedID := newEmbeddedKey(t)
	hashed, hashedID := newHashedKey(t)

	// A remote peer with an embedded key announces nothing.
	s, _, _ := newKeyTestTracker(t, hashed, embeddedID)
	if handled, err := s.handleKeySignal(sealed); handled || err != nil {
		t.Fatalf("from an embedded peer: %v, %v, want a sealed signal", handled, err)
	}

	// A remote peer with a hashed key seals to a local Ed25519 key, before and
	// after it announced its own.
	s, _, _ = newKeyTestTracker(t, embedded, hashedID)
	for range 2 {
		if handled, err := s.handleKeySignal(sealed); handled || err != nil {
			t.Fatalf("to an embedded peer: %v, %v, want a sealed signal", handled, err)
		}
		mustHandleKeySignal(t, s, announcementOf(t, hashed))
	}
}

// TestKeyRequestsBounded checks that a flood of requests gets one announcement
// for each cooldown and holds up no signal.
func TestKeyRequestsBounded(t *testing.T) {
	local, _ := newHashedKey(t)
	remote, remoteID := newHashedKey(t)
	announcement := announcementOf(t, remote)
	synctest.Test(t, func(t *testing.T) {
		// Announce the key once for the epoch.
		s, sig, sess := newKeyTestTracker(t, local, remoteID)
		mustHandleKeySignal(t, s, announcement)
		go s.exchangeKeys(t.Context(), sig)
		synctest.Wait()
		if n := sess.count(s.w.peerKey); n != 1 {
			t.Fatalf("announced %d times in a new epoch, want 1", n)
		}

		// Flood the tracker with requests for several cooldowns.
		const cooldowns = 4
		step := peerKeyCooldown / 100
		for range cooldowns * 100 {
			mustHandleKeySignal(t, s, []byte(peerKeyRequest))
			if err := s.sendSignal(t.Context(), sess, &WebRtcSignal{Body: &WebRtcSignal_RequestOffer{RequestOffer: 1}}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(step)
		}
		synctest.Wait()
		if n := sess.count(s.w.peerKey); n != 1+cooldowns {
			t.Fatalf("announced %d times, want 1 and %d answers", n, cooldowns)
		}

		// The last request is answered, and then nothing more is sent.
		time.Sleep(10 * peerKeyCooldown)
		synctest.Wait()
		if n := sess.count(s.w.peerKey); n > 2+cooldowns {
			t.Fatalf("announced %d times after the requests ended", n)
		}
	})
}

// TestKeyRequestIgnoredByEmbeddedPeer checks that a request to a peer that has
// nothing to announce changes no state and wakes no waiter.
func TestKeyRequestIgnoredByEmbeddedPeer(t *testing.T) {
	local, _ := newEmbeddedKey(t)
	_, remoteID := newHashedKey(t)
	s, sig, _ := newKeyTestTracker(t, local, remoteID)
	_, _, changed := s.snapshot()
	mustHandleKeySignal(t, s, []byte(peerKeyRequest))
	select {
	case <-changed:
		t.Fatal("the request woke the tracker")
	default:
	}
	if sig.keyOwed {
		t.Fatal("the request left an announcement owed")
	}
}

// TestKeyExchangeRetriesFailedSend checks that a refused send delays the key
// exchange and does not end it.
func TestKeyExchangeRetriesFailedSend(t *testing.T) {
	local, _ := newHashedKey(t)
	_, remoteID := newHashedKey(t)
	synctest.Test(t, func(t *testing.T) {
		// Refuse the first sends.
		s, sig, sess := newKeyTestTracker(t, local, remoteID)
		sess.refuse(3)
		go s.exchangeKeys(t.Context(), sig)
		synctest.Wait()
		if n := len(sess.messages()); n != 0 {
			t.Fatalf("%d sends passed, want none yet", n)
		}

		// The announcement and then the request follow after the pauses.
		time.Sleep(3 * peerKeyRetryMax)
		synctest.Wait()
		want := [][]byte{s.w.peerKey, []byte(peerKeyRequest)}
		if sent := sess.messages(); !slices.EqualFunc(sent, want, bytes.Equal) {
			t.Fatalf("sent %d key signals, want an announcement and a request", len(sent))
		}

		// An answer whose send is refused stays owed.
		sess.refuse(1)
		mustHandleKeySignal(t, s, []byte(peerKeyRequest))
		time.Sleep(peerKeyRetryMax)
		synctest.Wait()
		if n := sess.count(s.w.peerKey); n != 2 {
			t.Fatalf("announced %d times, want the request answered", n)
		}
	})
}
