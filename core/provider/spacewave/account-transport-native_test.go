//go:build !goscript

package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// These tests exercise the native session transport lifecycle, whose WebRTC
// signaling controller reaches the signal-ticket HTTP endpoint. The goscript
// browser build replaces that selector with a no-op (browser sessions obtain
// transport from the web runtime), so these tests only apply to the native
// build.

// testSessionTransportStatusError exposes HTTP status independently of its text.
type testSessionTransportStatusError struct {
	// statusCode is the response status preserved by wrappers.
	statusCode int
}

// Error returns text that does not identify the response status.
func (e *testSessionTransportStatusError) Error() string {
	return "transport message changed"
}

// StatusCode returns the response status used for classification.
func (e *testSessionTransportStatusError) StatusCode() int {
	return e.statusCode
}

// TestMountedSessionReRegistersAfterUnauthorizedTransport checks that a mounted
// Session renews its registration and transport after the cloud rejects its
// signal ticket, even when presentation metadata cannot be mirrored.
func TestMountedSessionReRegistersAfterUnauthorizedTransport(t *testing.T) {
	// Bound the test.
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	// Control the first rejected ticket and the replacement ticket independently.
	firstTicketStarted := make(chan struct{})
	releaseFirstTicket := make(chan struct{})
	firstRegistration := make(chan struct{})
	reregistration := make(chan struct{})
	secondTicketStarted := make(chan struct{})
	permitSecondTicket := make(chan struct{})
	websocketAccepted := make(chan struct{})

	// Track the requests the server sees.
	var websocketAcceptedOnce sync.Once
	var registrations atomic.Int32
	var tickets atomic.Int32

	// Serve registration and signaling while leaving presentation endpoints absent.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/account/session/register":
			switch registrations.Add(1) {
			case 1:
				close(firstRegistration)
			case 2:
				close(reregistration)
			}
			response, err := (&api.RegisterSessionResponse{
				AccountId:        "test-account",
				ObservedMetadata: &api.ObservedSessionMetadata{Label: "test"},
			}).MarshalVT()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(response)
		case "/api/signal/ticket":
			ticket := tickets.Add(1)
			switch ticket {
			case 1:
				close(firstTicketStarted)
				<-releaseFirstTicket
				http.Error(w, "wrapped unauthorized response", http.StatusUnauthorized)
				return
			case 2:
				close(secondTicketStarted)
				<-permitSecondTicket
			default:
				http.Error(w, "unexpected extra ticket", http.StatusInternalServerError)
				return
			}
			response, err := (&api.SignalTicketResponse{Token: "test-token"}).MarshalVT()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(response)
		case "/api/signal/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			websocketAcceptedOnce.Do(func() { close(websocketAccepted) })
			<-conn.CloseRead(r.Context()).Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Start the in-memory stack.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Mount the real Session controller.
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	_, controllerRef, err := tb.Bus.AddDirective(
		ctx,
		resolver.NewLoadControllerWithConfig(&session_controller.Config{
			VolumeId: tb.Volume.GetID(),
		}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer controllerRef.Release()

	// Look up the Session controller.
	sessionController, sessionControllerRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessionControllerRef.Release()

	// Register the Session reference consumed by MountSession.
	priv, pid := generateTestKeypair(t)
	sessionID := "session-401"
	sessionRef := &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                sessionID,
			ProviderId:        "spacewave",
			ProviderAccountId: "test-account",
		},
	}
	if _, err := sessionController.RegisterSession(ctx, sessionRef, &session.SessionMetadata{}); err != nil {
		t.Fatal(err)
	}

	// Let the keyed container own the tracker and observe its actual exit.
	le := logrus.New().WithField("test", t.Name())
	prov := NewProvider(le, tb.Bus, &Config{Endpoint: srv.URL}, NewProviderInfo("spacewave"), nil, nil)
	acc := &ProviderAccount{
		le:        le,
		p:         prov,
		accountID: "test-account",
		vol:       tb.Volume,
		conf:      prov.conf,
		sfs:       prov.sfs,
		soListCtr: ccontainer.NewCContainer[*sobject.SharedObjectList](nil),
		entityCli: NewEntityClientDirect(prov.httpCli, srv.URL, DefaultSigningEnvPrefix, priv, pid),
	}
	executing := make(chan error, 1)
	acc.sessions = keyed.NewKeyedRefCount(acc.buildSessionTracker,
		keyed.WithExitCb[string, *sessionTracker](func(_ string, _ keyed.Routine, _ *sessionTracker, err error) {
			executing <- err
		}),
	)
	acc.sessions.SetContext(ctx, false)
	defer acc.sessions.ClearContext()

	// Mount through the production API without launching a second tracker.
	mounted, mountedRelease, err := acc.MountSession(ctx, sessionRef, nil)
	if err != nil {
		t.Fatalf("mount Session: %v", err)
	}
	defer mountedRelease()
	if mounted == nil {
		t.Fatal("mounted Session is nil")
	}

	// Reject the initial transport only after initial registration is observed.
	select {
	case <-firstTicketStarted:
	case <-ctx.Done():
		t.Fatalf("first transport ticket did not start: %v", ctx.Err())
	}
	select {
	case <-firstRegistration:
	case <-ctx.Done():
		t.Fatalf("initial Session registration was not observed: %v", ctx.Err())
	}
	close(releaseFirstTicket)

	// Permit replacement signaling after the Session re-registers.
	select {
	case <-reregistration:
	case <-ctx.Done():
		t.Fatalf("Session did not re-register after HTTP 401: %v", ctx.Err())
	}
	close(permitSecondTicket)
	select {
	case <-secondTicketStarted:
	case <-ctx.Done():
		t.Fatalf("second transport ticket did not start: %v", ctx.Err())
	}
	select {
	case <-websocketAccepted:
	case <-ctx.Done():
		t.Fatalf("replacement signaling socket was not accepted: %v", ctx.Err())
	}

	// Require a recovered transport and the three native signaling ticket roles.
	for {
		snapshot, waitCh := acc.GetTransportCompositionSnapshotWithWait(sessionID)
		if snapshot.P2PState == TransportCompositionP2PStateError {
			t.Fatalf("mounted Session transport remained in error state: %s", snapshot.LastError)
		}
		if snapshot.P2PState == TransportCompositionP2PStateNoPeers ||
			snapshot.P2PState == TransportCompositionP2PStateIdle ||
			snapshot.P2PState == TransportCompositionP2PStateActive {
			break
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			t.Fatalf("mounted Session transport did not become live: %v", ctx.Err())
		}
	}
	if got := registrations.Load(); got < 2 {
		t.Fatalf("session registrations = %d, want initial registration and re-registration", got)
	}
	if got := tickets.Load(); got != 2 {
		t.Fatalf("signal tickets = %d, want the rejected ticket and the replacement connection", got)
	}

	// Join the container-owned tracker after canceling its lifetime.
	cancel()
	select {
	case err := <-executing:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("session tracker exit = %v, want cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("session tracker did not exit after test cancellation")
	}
}

// TestSessionTransportUnauthorizedUsesStatusThroughWrappedMessage checks status
// classification independently of wrapper text.
func TestSessionTransportUnauthorizedUsesStatusThroughWrappedMessage(t *testing.T) {
	err := errors.Wrap(&testSessionTransportStatusError{
		statusCode: http.StatusUnauthorized,
	}, "message changed")
	if !sessionTransportUnauthorized(err) {
		t.Fatalf("classification lost unauthorized status through wrapped message: %v", err)
	}
}
