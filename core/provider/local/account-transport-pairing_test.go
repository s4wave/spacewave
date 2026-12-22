package provider_local

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

func newPairingTransportAccount(ctx context.Context, t *testing.T) (*ProviderAccount, crypto.PrivKey, func()) {
	// Open a testbed and a pairing account with a fresh key.
	t.Helper()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	privKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}
	acc := &ProviderAccount{
		t:            &providerAccountTracker{p: &Provider{b: tb.Bus}},
		le:           logrus.New().WithField("test", t.Name()),
		vol:          tb.Volume,
		lifecycleCtx: ctx,
		soListCtr:    ccontainer.NewCContainer[*sobject.SharedObjectList](nil),
	}
	acc.initSessionTransport()
	release := func() {
		acc.StopSessionTransport()
		tb.Release()
	}
	return acc, privKey, release
}

func pairingEngineForTest(t *testing.T, sess session.Session) *pairing.Engine {
	t.Helper()
	engine, err := sess.(pairing.Session).GetPairingEngine()
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func waitForPairingStatus(ctx context.Context, t *testing.T, engine *pairing.Engine, status pairing.Status) pairing.Snapshot {
	t.Helper()
	for {
		snapshot, wait := engine.Snapshot()
		if snapshot.Status == status {
			return snapshot
		}
		if snapshot.Status == pairing.StatusFailed {
			t.Fatalf("pairing failed: %s", snapshot.ErrMsg)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("pairing did not reach %v: %s", status, snapshot.ErrMsg)
		case <-wait:
		}
	}
}

// TestUnauthorizedSignalingStopsSessionTransport checks that a rejected
// session identity ends the transport and removes it from the account.
func TestUnauthorizedSignalingStopsSessionTransport(t *testing.T) {
	// Bound the unauthorized-signaling test.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Start a pairing account and release it on return.
	acc, sessionKey, release := newPairingTransportAccount(ctx, t)
	defer release()

	// Serve a signaling endpoint that rejects the ticket.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unknown session", http.StatusUnauthorized)
	}))
	defer server.Close()

	// Start the transport and require it to stop after rejection, whether that
	// comes before or after it is ready.
	st, err := acc.ensureSessionTransport(ctx, ctx, sessionKey, signalingEndpoint{url: server.URL}, transport_slot.PolicyMatch)
	if err == nil {
		for running, wait := acc.GetTransportSnapshotWithWait(); running; running, wait = acc.GetTransportSnapshotWithWait() {
			select {
			case <-wait:
			case <-ctx.Done():
				t.Fatalf("transport did not exit after the ticket was rejected: %v", ctx.Err())
			}
		}
		err = st.Err()
	}
	var statusErr interface{ StatusCode() int }
	if !errors.As(err, &statusErr) || statusErr.StatusCode() != http.StatusUnauthorized {
		t.Fatalf("transport exited with %v, want the unauthorized ticket error", err)
	}
	if acc.GetSessionTransport() != nil {
		t.Fatal("failed transport remained current")
	}
}

func TestSessionTransportCancellationAfterReadyRecreatesCurrent(t *testing.T) {
	// Start a pairing account under a cancelable context.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	acc, sessionKey, release := newPairingTransportAccount(ctx, t)
	defer release()

	// Create a transport and subscribe to its end.
	first, err := acc.ensureSessionTransport(ctx, ctx, sessionKey, signalingEndpoint{}, transport_slot.PolicyMatch)
	if err != nil {
		t.Fatalf("ensureSessionTransport: %v", err)
	}
	_, wait := acc.GetTransportSnapshotWithWait()

	// Cancel its owner and wait until it is gone.
	cancel()
	select {
	case <-wait:
	case <-time.After(time.Second):
		t.Fatal("ready transport was not removed after owner cancellation")
	}

	// Require a later ensure to build a fresh transport.
	newCtx, newCancel := context.WithTimeout(context.Background(), time.Second)
	defer newCancel()
	current, err := acc.ensureSessionTransport(newCtx, newCtx, sessionKey, signalingEndpoint{}, transport_slot.PolicyMatch)
	if err != nil {
		t.Fatalf("ensureSessionTransport after cancellation: %v", err)
	}
	if current == first {
		t.Fatal("expected cancellation to recreate the current transport")
	}
}

// TestEnsureConfiguredSessionTransportOutlivesCaller proves an enrollment RPC
// follows the session tracker's transport rather than creating an RPC-owned
// replacement when the requested signaling configuration differs.
func TestEnsureConfiguredSessionTransportOutlivesCaller(t *testing.T) {
	// Start a pairing account and release it on return.
	ctx := t.Context()
	acc, sessionKey, release := newPairingTransportAccount(ctx, t)
	defer release()

	// Ensure the configured transport, then cancel the caller.
	callerCtx, cancelCaller := context.WithCancel(ctx)
	if err := acc.EnsureConfiguredSessionTransport(callerCtx, sessionKey); err != nil {
		t.Fatal(err)
	}
	cancelCaller()

	// Require the configured transport to stay up after the caller returns.
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	for {
		running, changed := acc.GetTransportSnapshotWithWait()
		if !running {
			t.Fatal("configured transport stopped with its caller")
		}
		select {
		case <-changed:
		case <-timer.C:
			return
		}
	}
}

func TestEnsureConfiguredSessionTransportDoesNotReplaceMountedTransport(t *testing.T) {
	// Start a pairing account with a signaling URL and a mounted transport.
	ctx := t.Context()
	acc, sessionKey, release := newPairingTransportAccount(ctx, t)
	defer release()
	acc.t.p.signalingURL = "https://spacewave.app"
	mounted, err := acc.ensureSessionTransport(ctx, ctx, sessionKey, signalingEndpoint{}, transport_slot.PolicyMatch)
	if err != nil {
		t.Fatal(err)
	}
	defer acc.StopSessionTransport()

	// Require ensure to keep the mounted transport.
	if err := acc.EnsureConfiguredSessionTransport(ctx, sessionKey); err != nil {
		t.Fatal(err)
	}
	if got := acc.GetSessionTransport(); got != mounted {
		t.Fatal("configured ensure replaced the mounted session transport")
	}
}
