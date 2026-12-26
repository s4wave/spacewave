package provider_local

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/sirupsen/logrus"
)

// exposedKeyParkHook signals each time a mount fails to replace an exposed key.
type exposedKeyParkHook struct {
	parked chan struct{}
}

// Levels returns the level of the mount's report.
func (h *exposedKeyParkHook) Levels() []logrus.Level {
	return []logrus.Level{logrus.WarnLevel}
}

// Fire signals the mount's report.
func (h *exposedKeyParkHook) Fire(entry *logrus.Entry) error {
	if entry.Message == "space keeps a key that a removed reader may hold" {
		select {
		case h.parked <- struct{}{}:
		default:
		}
	}
	return nil
}

// TestReadySessionReplacesExposedKey checks that a mounted Space whose config
// the account's Session signed replaces an exposed key once that Session is
// unlocked, without a further change to the Space.
func TestReadySessionReplacesExposedKey(t *testing.T) {
	// Create a Space.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	_, _, _, otherSess, releaseOther := setupProviderAndSessionInternal(ctx, t)
	defer releaseOther()
	_, _, _, readerSess, releaseReader := setupProviderAndSessionInternal(ctx, t)
	defer releaseReader()
	ref, err := acc.CreateSharedObject(ctx, "ready-session-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mounted, relSpace, err := acc.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()
	so := mounted.(*SharedObject)

	// Share it with the account's Session, another Device and a reader.
	owner, reader := sobject.SOParticipantRole_SOParticipantRole_OWNER, sobject.SOParticipantRole_SOParticipantRole_READER
	for _, p := range []struct {
		sess *Session
		role sobject.SOParticipantRole
	}{{sess, owner}, {otherSess, owner}, {readerSess, reader}} {
		if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, so.soHost, so.GetSharedObjectID(), so.localPriv, so.localPid.String(), p.sess.GetPeerId().String(), p.sess.GetPrivKey().GetPublic(), p.sess.sessionBundle, p.role, "", "", nil); err != nil {
			t.Fatal(err)
		}
	}

	// Drop the Session from the roster as hosting does, so hosting has no change
	// left to make that would wake the mount.
	if _, err := sobject.DropFromSORoster(ctx, so.soHost, []string{sess.GetPeerId().String()}, so.localPriv); err != nil {
		t.Fatal(err)
	}

	// Lock the Session, so this device no longer knows it as its own.
	key, pin := sess.GetPrivKey(), []byte("2468")
	configureLowCostPINLock(ctx, t, sess, pin)
	if err := sess.LockSession(ctx); err != nil {
		t.Fatal(err)
	}
	acc.StopSessionTransport()

	// The Session's key signs the removal of the reader, and the mount parks.
	parked := &exposedKeyParkHook{parked: make(chan struct{}, 1)}
	acc.le.Logger.AddHook(parked)
	if removed, err := sobject.RemoveSOParticipant(ctx, so.soHost, readerSess.GetPeerId().String(), key, nil); err != nil || !removed {
		t.Fatalf("removal: %v, %v", removed, err)
	}
	if _, err := so.RotateKeyEpoch(ctx); !errors.Is(err, sobject.ErrKeyRotationShared) {
		t.Fatalf("rotation with a locked Session: %v", err)
	}
	exposed, err := so.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if exposure, err := so.soHost.KeyExposure(ctx, exposed); err != nil || exposure != sobject.SOKeyExposed {
		t.Fatalf("key exposure %v, %v", exposure, err)
	}

	select {
	case <-parked.parked:
	case <-ctx.Done():
		t.Fatal("the mount did not look at the exposed key")
	}

	// Unlocking the Session replaces the key.
	if err := sess.UnlockSession(ctx, pin); err != nil {
		t.Fatal(err)
	}
	states, relStates, err := so.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relStates()
	replaced, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.CurrentKeyEpoch().GetEpoch() > exposed.CurrentKeyEpoch().GetEpoch(), nil
	}, nil)
	if err != nil {
		t.Fatalf("the mount kept the key: %v", err)
	}
	if slices.ContainsFunc(replaced.CurrentKeyEpoch().GetGrants(), func(g *sobject.SOGrant) bool { return g.GetPeerId() == readerSess.GetPeerId().String() }) {
		t.Fatal("the removed reader received the new key")
	}
}
