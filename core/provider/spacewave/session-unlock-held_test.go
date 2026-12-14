package provider_spacewave

import (
	"context"
	"testing"

	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/scrub"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/net/keypem"
)

// TestPreMountUnlockReachesHeldLockedSession verifies a pre-mount PIN unlock
// installs the key on a locked Session that another mount keeps running.
func TestPreMountUnlockReachesHeldLockedSession(t *testing.T) {
	// Mount an unlocked PIN Session whose tracker an external mount retains.
	priv, pid := generateTestKeypair(t)
	acc := NewTestProviderAccount(t, "https://example.com")
	acc.sessions = keyed.NewKeyedRefCount[string, *sessionTracker](acc.buildSessionTracker)
	mountRef, tkr, _ := acc.sessions.AddKeyRef("sess-1")
	defer mountRef.Release()
	pinnedRef, _, _ := acc.sessions.AddKeyRef("sess-1")
	tkr.releasePinnedRefFn = pinnedRef.Release
	sess := &Session{
		lifecycleCtx: t.Context(),
		tkr:          tkr,
		sessionPriv:  newSessionCredential(t.Context(), priv),
		sessionPid:   pid,
		lockMode:     session_lock.SessionLockMode_PIN_ENCRYPTED,
	}
	tkr.sessionProm.SetResult(sess, nil)

	// Lock it; the external mount keeps the tracker past its unlock wait.
	if err := sess.LockSession(context.Background()); err != nil {
		t.Fatalf("lock session: %v", err)
	}
	if keys := acc.sessions.GetKeys(); len(keys) != 1 {
		t.Fatalf("expected the held tracker to stay running, got keys %v", keys)
	}

	// Route a PIN-unlocked key the way UnlockPINSession does.
	privPEM, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		t.Fatal(err)
	}
	defer scrub.Scrub(privPEM)
	held := tkr.deliverUnlock(privPEM)
	if held != sess {
		t.Fatalf("pre-mount unlock did not reach the held locked Session: %p", held)
	}
	if err := held.unlockWithPEM(t.Context(), privPEM); err != nil {
		t.Fatalf("install unlocked key: %v", err)
	}

	// Require the held Session to be unlocked and published to new mounts.
	if sess.GetPrivKey() == nil {
		t.Fatal("held Session stayed locked")
	}
	mounted, err := tkr.sessionProm.Await(t.Context())
	if err != nil || mounted != sess {
		t.Fatalf("future mounts did not receive the unlocked Session: %v", err)
	}

	// A later unlock goes to the tracker's next run once nothing is locked.
	if next := tkr.deliverUnlock(privPEM); next != nil {
		t.Fatal("unlocked Session stayed recorded as locked")
	}
	sess.revokeCredential()
}
