//go:build !js

package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/sirupsen/logrus"
)

// runCheckoutWatcherTest runs the checkout watcher against a server that
// writes frames and then closes normally.
func runCheckoutWatcherTest(t *testing.T, frames ...*api.WsBillingCheckoutServerFrame) (*checkoutWatcher, bool, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept websocket: %v", err)
			return
		}
		defer conn.CloseNow()
		for _, frame := range frames {
			if err := conn.Write(r.Context(), websocket.MessageBinary, mustMarshalVT(t, frame)); err != nil {
				return
			}
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()

	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())
	var completed bool
	w := newCheckoutWatcher(logrus.NewEntry(logrus.New()), func() *SessionClient { return cli }, func() {
		completed = true
	})
	w.SetTicket("ticket")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := w.runWebSocket(ctx, "ticket")
	return w, completed, err
}

// TestCheckoutWatcherNormalCloseIsNotCompleted checks that a normal close
// without a terminal status frame does not complete the checkout.
func TestCheckoutWatcherNormalCloseIsNotCompleted(t *testing.T) {
	w, completed, err := runCheckoutWatcherTest(t)
	if err == nil {
		t.Fatal("expected disconnect error")
	}
	if completed {
		t.Fatal("onCompleted called without a terminal status frame")
	}
	if status := w.GetStatus(); status != "pending" {
		t.Fatalf("status = %q, want pending", status)
	}
}

// TestCheckoutWatcherCompletedFrame checks that a completed status frame
// completes the checkout.
func TestCheckoutWatcherCompletedFrame(t *testing.T) {
	w, completed, err := runCheckoutWatcherTest(t, &api.WsBillingCheckoutServerFrame{
		Body: &api.WsBillingCheckoutServerFrame_Status{
			Status: &api.CheckoutStatusMessage{Type: "checkout_status", Status: "completed"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("onCompleted not called")
	}
	if status := w.GetStatus(); status != "completed" {
		t.Fatalf("status = %q, want completed", status)
	}
}

// watchCheckout follows a checkout against srv until WatchCheckoutStatus
// returns, and reports the last status it saw and whether it completed.
func watchCheckout(t *testing.T, srv *httptest.Server) (string, bool) {
	t.Helper()

	// Build a watcher on a session client of srv with a pending ticket.
	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())
	var completed atomic.Bool
	w := newCheckoutWatcher(logrus.NewEntry(logrus.New()), func() *SessionClient { return cli }, func() {
		completed.Store(true)
	})
	w.SetTicket("ticket")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w.SetContext(ctx)
	defer w.ClearContext()

	// Follow the status until its outcome.
	acc := &ProviderAccount{checkoutWatcher: w}
	var last string
	if err := acc.WatchCheckoutStatus(ctx, func(status string) error {
		last = status
		return nil
	}); err != nil {
		t.Fatalf("watch checkout status: %v (last %q)", err, last)
	}
	return last, completed.Load()
}

// writeCheckoutStatus writes an HTTP checkout status response.
func writeCheckoutStatus(t *testing.T, w http.ResponseWriter, status string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(mustMarshalVT(t, &api.CheckoutResponse{Status: status}))
}

// TestCheckoutWatcherReopensAfterTryAgainLater checks that a socket closed
// with try-again-later on a still pending checkout is reopened after a
// backoff, and that the reopened socket delivers the outcome.
func TestCheckoutWatcherReopensAfterTryAgainLater(t *testing.T) {
	// The first socket closes with 1013; the second delivers completed.
	var dials, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/billing/checkout" {
			reads.Add(1)
			writeCheckoutStatus(t, w, "pending")
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if dials.Add(1) == 1 {
			_ = conn.Close(websocket.StatusTryAgainLater, "")
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageBinary, mustMarshalVT(t, &api.WsBillingCheckoutServerFrame{
			Body: &api.WsBillingCheckoutServerFrame_Status{
				Status: &api.CheckoutStatusMessage{Type: "checkout_status", Status: "completed"},
			},
		}))
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()

	// The watch ends completed through the reopened socket.
	status, completed := watchCheckout(t, srv)
	if status != "completed" || !completed {
		t.Fatalf("status = %q completed = %v, want completed", status, completed)
	}
	if dials.Load() != 2 || reads.Load() != 1 {
		t.Fatalf("dials = %d status reads = %d, want 2 and 1", dials.Load(), reads.Load())
	}
}

// TestCheckoutWatcherExpiredTicketReadsOutcome checks that a socket refused
// for an expired ticket reads the checkout outcome over HTTP instead of
// staying pending.
func TestCheckoutWatcherExpiredTicketReadsOutcome(t *testing.T) {
	// The socket is refused; the status read reports the expired attempt.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/billing/checkout" {
			writeCheckoutStatus(t, w, "expired")
			return
		}
		http.Error(w, "invalid ticket", http.StatusUnauthorized)
	}))
	defer srv.Close()

	// The watch ends expired without completing.
	status, completed := watchCheckout(t, srv)
	if status != "expired" || completed {
		t.Fatalf("status = %q completed = %v, want expired", status, completed)
	}
}

// TestCheckoutWatcherReadsAttemptByTicket checks that the status read names
// the attempt by its ticket, and that a status naming no checkout outcome,
// as a server that answers the payer's subscription status gives for a
// completed checkout whose subscription is not active yet, keeps the watch
// pending until the attempt's outcome arrives instead of reading expired.
func TestCheckoutWatcherReadsAttemptByTicket(t *testing.T) {
	// The socket is refused; the first read answers a subscription status.
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/billing/checkout" {
			http.Error(w, "not pending", http.StatusConflict)
			return
		}
		if tk := r.URL.Query().Get("tk"); tk != "ticket" {
			t.Errorf("status read ticket = %q, want ticket", tk)
		}
		if reads.Add(1) == 1 {
			writeCheckoutStatus(t, w, "past_due_readonly")
			return
		}
		writeCheckoutStatus(t, w, "completed")
	}))
	defer srv.Close()

	// The watch ends completed on the second read.
	status, completed := watchCheckout(t, srv)
	if status != "completed" || !completed || reads.Load() != 2 {
		t.Fatalf("status = %q completed = %v reads = %d, want completed after 2 reads", status, completed, reads.Load())
	}
}
