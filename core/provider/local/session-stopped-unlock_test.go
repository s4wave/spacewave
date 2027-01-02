package provider_local

import (
	"context"
	"errors"
	"testing"

	session_lock "github.com/s4wave/spacewave/core/session/lock"
)

// TestStoppedLocalSessionRefusesUnlock verifies that UnlockSession and
// unlockWithPEM fail cleanly after the Session lifecycle context has ended,
// matching Spacewave's Session lifecycle guard.
func TestStoppedLocalSessionRefusesUnlock(t *testing.T) {
	// Build a stopped PIN-encrypted local Session.
	stoppedCtx, cancel := context.WithCancel(t.Context())
	cancel()
	sess := &Session{
		ctx:      stoppedCtx,
		lockMode: session_lock.SessionLockMode_PIN_ENCRYPTED,
	}

	// Both UnlockSession and unlockWithPEM must return context.Canceled.
	if err := sess.UnlockSession(t.Context(), []byte("1234")); !errors.Is(err, context.Canceled) {
		t.Fatalf("UnlockSession err = %v, want context.Canceled", err)
	}
	if err := sess.unlockWithPEM(t.Context(), []byte("dummy")); !errors.Is(err, context.Canceled) {
		t.Fatalf("unlockWithPEM err = %v, want context.Canceled", err)
	}
}
