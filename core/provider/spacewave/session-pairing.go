package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/transport"
)

// GetPairingEngine returns this unlocked Session's account enrollment owner.
func (s *Session) GetPairingEngine() (*pairing.Engine, error) {
	// Serialize engine access and reject locked or closed Sessions.
	s.pairingMu.Lock()
	defer s.pairingMu.Unlock()
	if s.GetPrivKey() == nil || s.lifecycleCtx.Err() != nil {
		return nil, errors.New("Session is locked or closed")
	}

	// Reuse the enrollment engine for this unlocked Session.
	if s.pairingEngine != nil {
		return s.pairingEngine, nil
	}

	// Bind a new enrollment engine to the Session lifetime.
	ctx, cancel := context.WithCancel(s.lifecycleCtx)
	a := s.tkr.a
	engine, err := pairing.NewEngine(ctx, a.le, a.p.b, s, a, s.GetPairingTransport)
	if err != nil {
		cancel()
		return nil, err
	}

	// Publish the engine and its cancellation together under the pairing lock.
	s.pairingEngine, s.pairingCancel = engine, cancel
	return engine, nil
}

// clearPairingEngine stops the pairing engine before discarding its reference.
func (s *Session) clearPairingEngine() {
	// Stop and discard the engine while excluding concurrent engine creation.
	s.pairingMu.Lock()
	defer s.pairingMu.Unlock()
	if s.pairingCancel != nil {
		s.pairingCancel()
	}
	s.pairingEngine, s.pairingCancel = nil, nil
}

// GetSessionTransport returns this Session's running transport, or nil.
func (s *Session) GetSessionTransport() *transport.SessionTransport {
	return s.tkr.a.sessionTransport(s.tkr.id).Get()
}

// GetTransportSnapshotWithWait returns whether this Session's transport runs and
// a channel closed at the next change.
func (s *Session) GetTransportSnapshotWithWait() (bool, <-chan struct{}) {
	st, wait := s.tkr.a.sessionTransport(s.tkr.id).GetWithWait()
	return st != nil, wait
}

// GetPairingTransport uses this Session's ordinary transport composition.
// Starting pairing explicitly enables the connection policy pairing requires.
func (s *Session) GetPairingTransport(ctx context.Context, relay pairing.Relay) (*transport.SessionTransport, error) {
	// Enable the Session transport before waiting for its pairing connection.
	if !s.GetDirectP2PEnabled() {
		if err := s.SetDirectP2PEnabled(ctx, true); err != nil {
			return nil, err
		}
	}

	// Wait until this Session's transport runs.
	slot := s.tkr.a.sessionTransport(s.tkr.id)
	for {
		st, wait := slot.GetWithWait()
		if st != nil {
			return st, st.AwaitReady(ctx)
		}

		// Resume when a transport is published or the pairing request ends.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait:
		}
	}
}
