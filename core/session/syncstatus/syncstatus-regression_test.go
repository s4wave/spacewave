package session_syncstatus

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/sirupsen/logrus"
)

// failedPairingSession exposes a pairing.Engine in StatusFailed for testing.
type failedPairingSession struct {
	testSyncStatusSession
	// engine is the pairing engine in error state.
	engine *pairing.Engine
	// priv is the dummy unlocked private key for NewEngine.
	priv crypto.PrivKey
}

// GetPrivKey returns the dummy session private key.
func (s *failedPairingSession) GetPrivKey() crypto.PrivKey { return s.priv }

// GetPairingEngine returns the failed pairing engine.
func (s *failedPairingSession) GetPairingEngine() (*pairing.Engine, error) { return s.engine, nil }

// GetPairingTransport is unused in this snapshot test.
func (s *failedPairingSession) GetPairingTransport(context.Context, pairing.Relay) (*transport.SessionTransport, error) {
	return nil, nil
}

// TestBuildLocalSyncStatusPreservesPairingErrorWithZeroPeers verifies that a
// local pairing failure stays reported as SyncP2PState_ERROR even when zero
// peers are connected.
func TestBuildLocalSyncStatusPreservesPairingErrorWithZeroPeers(t *testing.T) {
	// Build a local session whose pairing engine is in StatusFailed.
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sess := &failedPairingSession{
		testSyncStatusSession: testSyncStatusSession{acc: openLocalAccount{}},
		priv:                  priv,
	}
	engine, err := pairing.NewEngine(t.Context(), logrus.NewEntry(logrus.New()), nil, sess, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine.SetFailed("pairing failed")
	sess.engine = engine

	// Build the local snapshot with 0 active peers and confirm ERROR survives.
	resp, _ := buildLocalSyncStatusSnapshot(sess, openLocalAccount{}, nil, time.Now())
	if got := resp.GetPeer().GetState(); got != s4wave_session.SyncP2PState_SyncP2PState_ERROR {
		t.Fatalf("peer state = %v, want SyncP2PState_ERROR", got)
	}
}
