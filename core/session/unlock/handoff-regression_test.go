package session_unlock

import (
	"bytes"
	"testing"
)

// TestHandoffScrubsUnconsumedKeyOnMarkLocked verifies that MarkLocked zeroes
// any unconsumed key bytes stored in the previous wait before arming a new wait.
func TestHandoffScrubsUnconsumedKeyOnMarkLocked(t *testing.T) {
	// Deliver a secret into the wait and capture the underlying stored slice.
	h := NewHandoff[*session]()
	secret := []byte("top-secret-session-pem-bytes")
	h.Offer(secret)

	h.mtx.Lock()
	prom, _ := h.wait.GetPromise()
	h.mtx.Unlock()
	stored, err := prom.Await(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, secret) {
		t.Fatalf("stored = %q, want %q", stored, secret)
	}

	// MarkLocked must scrub the unconsumed key bytes from the replaced wait.
	h.MarkLocked(&session{name: "locked"})
	for i, b := range stored {
		if b != 0 {
			t.Fatalf("unconsumed wait byte[%d] = %d, want 0 after MarkLocked scrub", i, b)
		}
	}
}
