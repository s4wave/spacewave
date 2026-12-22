package webrtc

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/signaling"
)

// peerKeyMagic begins a key announcement. A PeerKeyBundle message follows it.
//
// Announcements and requests for one are the only signals that are not sealed.
// An announcement carries public keys only, and the peer ID the receiver already
// knows is their hash.
const peerKeyMagic = "SWP\x01"

// peerKeyRequest asks the remote peer to announce its key again. A transport
// that restarts on a running signaling client loses the key, and the remote
// peer sees no presence change to announce it for.
const peerKeyRequest = "SWP\x02"

// encodePeerKey returns the announcement of the local peer's key, or nil when
// the remote peer reads the key from the peer ID.
func encodePeerKey(privKey crypto.PrivKey) ([]byte, error) {
	// An Ed25519 peer ID embeds its key.
	bundled, ok := privKey.(peer.BundlePrivKey)
	if !ok || bundled.GetKeyBundle() == nil {
		return nil, nil
	}

	// Announce the bundle the peer ID hashes.
	data, err := bundled.GetKeyBundle().MarshalVT()
	if err != nil {
		return nil, err
	}
	return append([]byte(peerKeyMagic), data...), nil
}

// isPeerKey reports whether msg is a key announcement.
func isPeerKey(msg []byte) bool {
	return strings.HasPrefix(string(msg[:min(len(msg), len(peerKeyMagic))]), peerKeyMagic)
}

// decodePeerKey returns the key announced in msg to seal signals to remote with.
// It refuses a bundle that is not the one remote's ID hashes.
func decodePeerKey(msg []byte, remote peer.ID) (crypto.KemPubKey, error) {
	// Parse and verify the bundle.
	bundle := &peer.PeerKeyBundle{}
	if err := bundle.UnmarshalVT(msg[len(peerKeyMagic):]); err != nil {
		return nil, errors.Wrap(err, "unmarshal peer key")
	}
	_, kemPub, err := bundle.Verify()
	if err != nil {
		return nil, errors.Wrap(err, "verify peer key")
	}
	if kemPub == nil {
		return nil, peer.ErrNoKemKey
	}

	// Require the sender's own key.
	id, err := peer.IDFromBundle(bundle)
	if err != nil {
		return nil, err
	}
	if id != remote {
		return nil, errors.Errorf("peer %s announced the key of %s", remote, id)
	}
	return kemPub, nil
}

// exchangeKeys announces the local key over sig in each presence epoch and each
// time the remote peer asks for it, and asks for an unknown remote key once in
// each epoch. It returns when ctx ends or a send fails, which ends the signaling
// session too.
func (s *sessionTracker) exchangeKeys(ctx context.Context, sig *attachedSignal) {
	for {
		// Wait for an announcement or a request to send.
		var epoch, requests uint64
		var announce bool
		err := s.w.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			epoch, requests = sig.epoch, s.keyRequests
			announce = !s.keyAnnounced(sig)
			ask := s.peerPub == nil && s.peerKem == nil && sig.asked != epoch
			return epoch != 0 && (announce || ask), nil
		})
		if err != nil {
			return
		}

		// Send it, the announcement first.
		msg := []byte(peerKeyRequest)
		if announce {
			msg = s.w.peerKey
		}
		if err := sig.session.Send(ctx, msg); err != nil {
			if ctx.Err() == nil {
				s.le.WithError(err).Warn("failed to exchange peer keys")
			}
			return
		}

		// Record what was sent. An epoch or a request that arrived meanwhile
		// gets its own announcement.
		s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if announce {
				sig.announced, sig.answered = epoch, requests
			} else {
				sig.asked = epoch
			}
			broadcast()
		})
	}
}

// keyAnnounced reports whether the remote peer holds the local key: its ID
// embeds the key, or sig announced it in this epoch and after the last request.
// The caller holds w.bcast.
func (s *sessionTracker) keyAnnounced(sig *attachedSignal) bool {
	return s.w.peerKey == nil ||
		(sig.epoch != 0 && sig.announced == sig.epoch && sig.answered == s.keyRequests)
}

// requestedKey records that the remote peer asked for the local key.
func (s *sessionTracker) requestedKey() {
	s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.keyRequests++
		broadcast()
	})
}

// setPeerKey records the key the remote peer announced.
func (s *sessionTracker) setPeerKey(kemPub crypto.KemPubKey) {
	s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.peerKem = kemPub
		broadcast()
	})
}

// awaitPeerKeys waits until each peer can read the other's signals over sess:
// the local key was announced in this epoch and after any request for it, so it
// arrives before the next signal, and the remote key is known. It returns the remote key, or nil for a
// remote peer whose ID embeds its key.
func (s *sessionTracker) awaitPeerKeys(ctx context.Context, sess signaling.SignalPeerSession) (crypto.KemPubKey, error) {
	var kemPub crypto.KemPubKey
	err := s.w.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		// Require the local announcement, if the local peer makes any.
		announced := s.w.peerKey == nil
		for _, sig := range s.signals {
			if sig.session == sess && s.keyAnnounced(sig) {
				announced = true
			}
		}

		// Require the remote key.
		kemPub = s.peerKem
		return announced && (s.peerPub != nil || kemPub != nil), nil
	})
	return kemPub, err
}
