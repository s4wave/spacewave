package provider_local

import (
	"context"
	"testing"
	"time"
)

// TestUnlockPINSessionUnlocksHeldLockedSession unlocks, through the pre-mount
// path, a locked Session whose tracker another mount keeps running.
func TestUnlockPINSessionUnlocksHeldLockedSession(t *testing.T) {
	// Start a PIN-protected Session whose setup mount stays held, as a second tab's would.
	ctx := t.Context()
	_, sessRef, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	pin := []byte("2468")
	configureLowCostPINLock(ctx, t, sess, pin)

	// Lock the Session while the held mount keeps its tracker running.
	if err := sess.LockSession(ctx); err != nil {
		t.Fatalf("lock session: %v", err)
	}

	// Unlock through the pre-mount path the PIN overlay uses, bounded so a hang fails.
	unlockCtx, unlockCancel := context.WithTimeout(ctx, 5*time.Second)
	defer unlockCancel()
	if err := acc.UnlockPINSession(unlockCtx, sessRef, pin); err != nil {
		t.Fatalf("unlock held locked session: %v", err)
	}

	// Require the held Session and a fresh mount to carry the unlocked key.
	if sess.GetPrivKey() == nil {
		t.Fatal("pre-mount unlock left the held Session locked")
	}
	mountCtx, mountCancel := context.WithTimeout(ctx, 5*time.Second)
	defer mountCancel()
	mounted, mountedRelease, err := acc.MountSession(mountCtx, sessRef, nil)
	if err != nil {
		t.Fatalf("mount after pre-mount unlock: %v", err)
	}
	defer mountedRelease()
	if mounted.GetPrivKey() == nil {
		t.Fatal("mount after pre-mount unlock returned a locked Session")
	}
}
