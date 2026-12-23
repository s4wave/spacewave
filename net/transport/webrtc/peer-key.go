package webrtc

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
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

// peerKeyCooldown is the least time between an announcement and one that answers
// a request. A request is a few bytes and an announcement is kilobytes with a
// post-quantum signature, so requests in between share one answer.
const peerKeyCooldown = 5 * time.Second

// peerKeyRetryMin and peerKeyRetryMax bound the pause after a key signal could
// not be sent.
const (
	peerKeyRetryMin = time.Second
	peerKeyRetryMax = 30 * time.Second
)

// encodePeerKey returns the announcement of the local peer's key, or nil when
// the remote peer reads the key from the peer ID. It refuses an identity that
// remote peers could not seal signals to or that could not open them.
func encodePeerKey(privKey crypto.PrivKey) ([]byte, error) {
	// Without a bundle to announce, the peer ID must embed the key.
	bundled, _ := privKey.(peer.BundlePrivKey)
	var bundle *peer.PeerKeyBundle
	if bundled != nil {
		bundle = bundled.GetKeyBundle()
	}
	if bundle == nil {
		id, err := peer.IDFromPrivateKey(privKey)
		if err != nil {
			return nil, err
		}
		if _, err := id.ExtractPublicKey(); err != nil {
			return nil, errors.Wrap(peer.ErrNoKemKey, "local peer ID hashes a key without a bundle")
		}
		return nil, nil
	}

	// Require both halves of the key that signals are sealed to.
	if bundle.GetKemKey().SizeVT() == 0 {
		return nil, errors.Wrap(peer.ErrNoKemKey, "local peer key bundle")
	}
	if bundled.GetKemPrivKey() == nil {
		return nil, errors.Wrap(peer.ErrNoKemKey, "local peer private key")
	}

	// Announce the bundle the peer ID hashes.
	data, err := bundle.MarshalVT()
	if err != nil {
		return nil, err
	}
	return append([]byte(peerKeyMagic), data...), nil
}

// isPeerKey reports whether msg begins as a key announcement does.
func isPeerKey(msg []byte) bool {
	return strings.HasPrefix(string(msg[:min(len(msg), len(peerKeyMagic))]), peerKeyMagic)
}

// decodePeerKey returns the bundle announced in msg. It refuses a bundle that is
// not the one remote's ID hashes, at the cost of one hash. The caller verifies
// the bundle before it uses the keys.
func decodePeerKey(msg []byte, remote peer.ID) (*peer.PeerKeyBundle, error) {
	// Parse the bundle.
	bundle := &peer.PeerKeyBundle{}
	if err := bundle.UnmarshalVT(msg[len(peerKeyMagic):]); err != nil {
		return nil, errors.Wrap(err, "unmarshal peer key")
	}

	// Require the sender's own key.
	id, err := peer.BundleHashID(bundle)
	if err != nil {
		return nil, errors.Wrap(err, "hash peer key")
	}
	if id != remote {
		return nil, errors.Errorf("peer %s announced the key of %s", remote, id)
	}
	return bundle, nil
}

// handleKeySignal handles msg if it is an announcement or a request, and reports
// whether it was one.
func (s *sessionTracker) handleKeySignal(msg []byte) (bool, error) {
	// Owe the remote peer an announcement if it lost the local key.
	if string(msg) == peerKeyRequest {
		s.oweKey()
		return true, nil
	}

	// A peer whose ID embeds its key announces nothing.
	if s.peerPub != nil || !isPeerKey(msg) {
		return false, nil
	}

	// The peer ID fixes the key, so a repeated announcement adds nothing. A
	// signal sealed to a bundled local key never begins with the magic.
	var known bool
	s.w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		known = s.peerKem != nil
	})
	if known && s.w.peerKey != nil {
		return true, nil
	}

	// A signal sealed to an Ed25519 local key begins with arbitrary bytes, so
	// only a bundle that matches the peer ID is an announcement there.
	bundle, err := decodePeerKey(msg, s.peerID)
	if err != nil {
		if s.w.peerKey == nil {
			return false, nil
		}
		return true, err
	}
	if known {
		return true, nil
	}

	// Keep the key once the bundle signature verifies.
	_, kemPub, err := bundle.Verify()
	if err != nil {
		return true, errors.Wrap(err, "verify peer key")
	}
	if kemPub == nil {
		return true, peer.ErrNoKemKey
	}
	s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.peerKem = kemPub
		broadcast()
	})
	return true, nil
}

// oweKey records that the remote peer asked for the local key. Requests that
// arrive before the answer share it.
func (s *sessionTracker) oweKey() {
	// The remote peer reads an embedded key from the local peer ID.
	if s.w.peerKey == nil {
		return
	}

	// Wake the key exchange only for a session that owes nothing yet.
	s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		var changed bool
		for _, sig := range s.signals {
			changed = changed || !sig.keyOwed
			sig.keyOwed = true
		}
		if changed {
			broadcast()
		}
	})
}

// keySignal is an announcement or a request to send over a signaling session.
type keySignal struct {
	// msg is the signal, or nil when none is due.
	msg []byte
	// epoch is the presence epoch the signal is due in.
	epoch uint64
	// announce indicates msg announces the local key.
	announce bool
	// owed indicates the announcement only answers a request.
	owed bool
}

// nextKeySignal takes the next key signal due over sig. When none is due it
// returns the time until one is, or zero, and a channel closed when that may
// have changed.
func (s *sessionTracker) nextKeySignal(sig *attachedSignal) (next keySignal, pause time.Duration, changed <-chan struct{}) {
	s.w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		// Send nothing while the remote peer is absent.
		changed = getWaitCh()
		next.epoch = sig.epoch
		if sig.epoch == 0 {
			return
		}

		// Announce the local key in a new epoch, then ask for an unknown
		// remote key, then answer a request once the cooldown ends.
		switch {
		case s.w.peerKey != nil && sig.announced != sig.epoch:
			next.announce = true
		case s.peerPub == nil && s.peerKem == nil && sig.asked != sig.epoch:
			next.msg = []byte(peerKeyRequest)
		case sig.keyOwed:
			pause = max(0, time.Until(sig.announcedAt.Add(peerKeyCooldown)))
			next.announce = pause == 0
			next.owed = next.announce
		}

		// The announcement answers the requests received so far.
		if next.announce {
			next.msg = s.w.peerKey
			sig.keyOwed = false
		}
	})
	return next, pause, changed
}

// exchangeKeys announces the local key over sig in each presence epoch and when
// the remote peer asks for it, and asks for an unknown remote key once in each
// epoch. It retries a failed send after a growing pause and returns when ctx
// ends.
func (s *sessionTracker) exchangeKeys(ctx context.Context, sig *attachedSignal) {
	var retry time.Duration
	for {
		// Wait for a signal to send.
		next, pause, changed := s.nextKeySignal(sig)
		if next.msg == nil {
			if !waitKeySignal(ctx, changed, pause) {
				return
			}
			continue
		}

		// Send it and record the outcome. An epoch that began meanwhile gets
		// its own signals.
		err := sig.session.Send(ctx, next.msg)
		if ctx.Err() != nil {
			return
		}
		s.w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			switch {
			case err != nil:
				sig.keyOwed = sig.keyOwed || next.owed
			case next.announce:
				sig.announced, sig.announcedAt = next.epoch, time.Now()
			default:
				sig.asked = next.epoch
			}
		})
		if err == nil {
			retry = 0
			continue
		}

		// Pause before trying again: the remote peer cannot answer signals
		// until it holds the key.
		s.le.WithError(err).Warn("failed to send peer key signal")
		retry = min(max(2*retry, peerKeyRetryMin), peerKeyRetryMax)
		if !waitKeySignal(ctx, nil, retry) {
			return
		}
	}
}

// waitKeySignal waits until changed closes or pause ends, and reports false when
// ctx ended first. A zero pause never ends.
func waitKeySignal(ctx context.Context, changed <-chan struct{}, pause time.Duration) bool {
	// Start a timer for a bounded wait only.
	var pauseCh <-chan time.Time
	if pause > 0 {
		timer := time.NewTimer(pause)
		defer timer.Stop()
		pauseCh = timer.C
	}

	// Wait for the first of them.
	select {
	case <-ctx.Done():
		return false
	case <-changed:
	case <-pauseCh:
	}
	return true
}

// awaitPeerKey waits until the key to seal signals to the remote peer with is
// known. It returns nil for a remote peer whose ID embeds its key.
//
// It does not wait for the local announcement. The remote peer opens a sealed
// signal without the local key and holds only its answer until the key arrives.
func (s *sessionTracker) awaitPeerKey(ctx context.Context) (crypto.KemPubKey, error) {
	// The peer ID embeds the key.
	if s.peerPub != nil {
		return nil, nil
	}

	// Wait for the announcement.
	var kemPub crypto.KemPubKey
	err := s.w.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		kemPub = s.peerKem
		return kemPub != nil, nil
	})
	return kemPub, err
}
