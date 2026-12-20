package session_unlock

import (
	"context"
	"testing"
	"time"
)

// session stands in for a provider's running Session.
type session struct{ name string }

// TestHandoffLockedRunGetsFreshWait verifies a lock arms a new wait, a
// delivery reaches the locked Session instead of the wait, and once the
// Session clears, a delivery resolves the next run's wait.
func TestHandoffLockedRunGetsFreshWait(t *testing.T) {
	// Seed the first run and consume its key.
	h := NewHandoff[*session]()
	h.Offer([]byte("first"))
	got, err := h.Await(t.Context())
	if err != nil || string(got) != "first" {
		t.Fatalf("first await: %q %v", got, err)
	}

	// A lock arms a fresh wait that the first key does not satisfy.
	s := &session{name: "running"}
	h.MarkLocked(s)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := h.Await(ctx); err == nil {
		t.Fatal("fresh wait resolved with the previous run's key")
	}

	// A delivery while locked goes to the running Session.
	if held, ok := h.Deliver([]byte("second")); !ok || held != s {
		t.Fatalf("delivery skipped the locked Session: %v %v", held, ok)
	}

	// A stale clear keeps the record; the owner's clear drops it.
	h.ClearLocked(&session{name: "stale"})
	if held, ok := h.Deliver([]byte("third")); !ok || held != s {
		t.Fatal("stale clear forgot the locked Session")
	}
	h.ClearLocked(s)
	if _, ok := h.Deliver([]byte("fourth")); ok {
		t.Fatal("cleared Session still received the key")
	}
	got, err = h.Await(t.Context())
	if err != nil || string(got) != "fourth" {
		t.Fatalf("next run await: %q %v", got, err)
	}
}

// TestHandoffPinReleasesReplaced verifies at most one pin is held.
func TestHandoffPinReleasesReplaced(t *testing.T) {
	// Pin twice, then unpin twice.
	h := NewHandoff[*session]()
	var first, second int
	h.Pin(func() { first++ })
	h.Pin(func() { second++ })
	if first != 1 || second != 0 {
		t.Fatalf("replacing a pin: first=%d second=%d", first, second)
	}
	h.Unpin()
	h.Unpin()
	if first != 1 || second != 1 {
		t.Fatalf("unpin: first=%d second=%d", first, second)
	}
}
