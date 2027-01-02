package session_unlock

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"
)

// TestHandoffScrubsUnconsumedKeyOnMarkLocked verifies that MarkLocked zeroes
// any unconsumed key bytes stored in pending before arming the next run.
func TestHandoffScrubsUnconsumedKeyOnMarkLocked(t *testing.T) {
	// Offer a secret and capture the pending buffer before MarkLocked runs.
	h := NewHandoff[*session]()
	secret := []byte("top-secret-session-pem-bytes")
	h.Offer(secret)

	var stored []byte
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		stored = h.pending
	})
	if !bytes.Equal(stored, secret) {
		t.Fatalf("stored = %q, want %q", stored, secret)
	}

	// MarkLocked must scrub the unconsumed key bytes and clear pending.
	h.MarkLocked(&session{name: "locked"})
	for i, b := range stored {
		if b != 0 {
			t.Fatalf("unconsumed pending byte[%d] = %d, want 0 after MarkLocked scrub", i, b)
		}
	}
}

// TestHandoffRepeatAwaitWaitsForNextOffer verifies that once Await claims a
// pending key, a second Await blocks until another Offer or Deliver arrives
// instead of returning a scrubbed zero slice.
func TestHandoffRepeatAwaitWaitsForNextOffer(t *testing.T) {
	// Claim the first offered key.
	h := NewHandoff[*session]()
	key1 := []byte("first-key-material")
	h.Offer(key1)
	got, err := h.Await(t.Context())
	if err != nil {
		t.Fatalf("first Await: %v", err)
	}
	if !bytes.Equal(got, key1) {
		t.Fatalf("first Await = %q, want %q", got, key1)
	}

	// A second Await before any new Offer must time out rather than return zeros.
	waitCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if dup, err := h.Await(waitCtx); err == nil {
		t.Fatalf("second Await returned %q with nil error, want timeout", dup)
	}
}

// TestHandoffConcurrentOfferMarkLockedAwait exercises concurrent Offer,
// MarkLocked, and Await calls under -race to ensure Await never returns a
// scrubbed or torn slice.
func TestHandoffConcurrentOfferMarkLockedAwait(t *testing.T) {
	// Start concurrent producers that alternate Offer and MarkLocked.
	h := NewHandoff[*session]()
	keyA := []byte("session-key-alpha-1234567890")
	keyB := []byte("session-key-bravo-0987654321")
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; runCtx.Err() == nil; i++ {
			if i%2 == 0 {
				h.Offer(keyA)
			} else {
				h.Offer(keyB)
			}
		}
	})
	wg.Go(func() {
		s := &session{name: "locked"}
		for runCtx.Err() == nil {
			h.MarkLocked(s)
			h.ClearLocked(s)
		}
	})

	// Claim 200 keys and verify every returned slice is an intact offered key.
	for i := range 200 {
		got, err := h.Await(t.Context())
		if err != nil {
			t.Fatalf("Await[%d]: %v", i, err)
		}
		if !bytes.Equal(got, keyA) && !bytes.Equal(got, keyB) {
			t.Fatalf("Await[%d] returned corrupted/scrubbed key %x", i, got)
		}
	}
	cancel()
	wg.Wait()
}
