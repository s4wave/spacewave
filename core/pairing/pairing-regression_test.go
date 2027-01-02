package pairing

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// TestEngineConfirmSASAfterSetFailedNoPanic verifies that rejecting after
// SetFailed (whose attempt carries a nil cancel func) does not panic.
func TestEngineConfirmSASAfterSetFailedNoPanic(t *testing.T) {
	// Publish a failed attempt with no cancel function and reject it.
	e := &Engine{ctx: t.Context()}
	e.SetFailed("signaling failed")
	e.ConfirmSAS(false)

	// Confirm the attempt transitioned to StatusPairingRejected cleanly.
	snap, _ := e.Snapshot()
	if snap.Status != StatusPairingRejected {
		t.Fatalf("status = %v, want StatusPairingRejected", snap.Status)
	}
}

// TestEngineConcurrentClearAndRetainNoRace stresses Clear, begin, retain, and
// releaseResources concurrently to verify attempt.release is always guarded.
func TestEngineConcurrentClearAndRetainNoRace(t *testing.T) {
	// Race concurrent attempt creation, resource retention, and clearing.
	e := &Engine{ctx: t.Context()}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_, active := e.begin(true, true, "", "ABCDEFGH", "", StatusCodeGenerated)
				e.retain(active, func() {})
				e.releaseResources(active)
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				e.Clear()
			}
		}()
	}
	wg.Wait()
}

// TestResolveCodeRejectsOversizedBody verifies ResolveCode bounds its HTTP
// response read instead of reading an unbounded body.
func TestResolveCodeRejectsOversizedBody(t *testing.T) {
	// Serve a response larger than maxRelayResponseBytes.
	oversized := bytes.Repeat([]byte("A"), (1<<20)+16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(oversized)
	}))
	defer srv.Close()

	// ResolveCode must reject the oversized body.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := ResolveCode(ctx, Relay{URL: srv.URL, Client: srv.Client()}, "ABCDEFGH"); err == nil {
		t.Fatal("ResolveCode accepted oversized response body")
	}
}
