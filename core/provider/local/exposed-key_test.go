package provider_local

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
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

// TestUnlinkExposedAccountSettingsAndFailFastCatalogWrite verifies that when
// the account settings SharedObject has an exposed key whose config head was
// signed by a stale non-self owner:
//  1. CreateSharedObject fails fast with ErrKeyRotationShared instead of hanging;
//  2. UnlinkDevice still rejects unrelated peers and this device's own peers;
//  3. UnlinkDevice revokes the stale orphan owner across account settings and
//     other exposed SharedObjects, rotating their keys to SOKeyFresh; and
//  4. CreateSharedObject succeeds immediately afterwards.
func TestUnlinkExposedAccountSettingsAndFailFastCatalogWrite(t *testing.T) {
	// Set up an account, a stale retired owner, a removed reader, and an unrelated peer.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	_, _, _, staleOwner, releaseStale := setupProviderAndSessionInternal(ctx, t)
	defer releaseStale()
	_, _, _, removedReader, releaseReader := setupProviderAndSessionInternal(ctx, t)
	defer releaseReader()
	_, _, _, unrelated, releaseUnrelated := setupProviderAndSessionInternal(ctx, t)
	defer releaseUnrelated()

	// Create a second SharedObject before exposing account settings so we verify both recover.
	secretRef, err := acc.CreateSharedObject(ctx, "existing-secret", &sobject.SharedObjectMeta{BodyType: "secret"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	settingsRef, err := acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Add staleOwner (OWNER) and removedReader (READER) to both objects, then have
	// staleOwner remove removedReader (leaving SOKeyExposed with staleOwner as head signer).
	exposeObject := func(ref *sobject.SharedObjectRef) {
		t.Helper()
		mounted, rel, err := acc.MountSharedObject(ctx, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
		so := mounted.(*SharedObject)
		for _, p := range []struct {
			peer *Session
			role sobject.SOParticipantRole
		}{
			{staleOwner, sobject.SOParticipantRole_SOParticipantRole_OWNER},
			{removedReader, sobject.SOParticipantRole_SOParticipantRole_READER},
		} {
			if _, _, _, err := sobject.AddSOParticipantWithBundle(
				ctx, so.soHost, so.GetSharedObjectID(), so.localPriv, so.localPid.String(),
				p.peer.GetPeerId().String(), p.peer.GetPrivKey().GetPublic(), p.peer.sessionBundle, p.role, "", "", nil,
			); err != nil {
				t.Fatal(err)
			}
		}
		if removed, err := sobject.RemoveSOParticipant(ctx, so.soHost, removedReader.GetPeerId().String(), staleOwner.GetPrivKey(), nil); err != nil || !removed {
			t.Fatalf("staleOwner removal: %v, %v", removed, err)
		}
	}
	exposeObject(settingsRef)
	exposeObject(secretRef)

	// Synchronous catalog publication (CreateSharedObject) must fail fast instead of hanging.
	if _, err := acc.CreateSharedObject(ctx, "blocked-secret", &sobject.SharedObjectMeta{BodyType: "secret"}, "", ""); !errors.Is(err, sobject.ErrKeyRotationShared) {
		t.Fatalf("expected ErrKeyRotationShared from CreateSharedObject, got %v", err)
	}

	// UnlinkDevice still rejects unrelated peers and this device's own peers.
	if err := acc.UnlinkDevice(ctx, unrelated.GetPeerId()); !errors.Is(err, ErrDeviceNotLinked) {
		t.Fatalf("expected ErrDeviceNotLinked for unrelated peer, got %v", err)
	}
	if err := acc.UnlinkDevice(ctx, sess.GetPeerId()); !errors.Is(err, ErrDeviceNotLinked) {
		t.Fatalf("expected ErrDeviceNotLinked for own session peer, got %v", err)
	}
	volPeer, err := acc.vol.GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.UnlinkDevice(ctx, volPeer.GetPeerID()); !errors.Is(err, ErrDeviceNotLinked) {
		t.Fatalf("expected ErrDeviceNotLinked for own storage peer, got %v", err)
	}

	// UnlinkDevice revokes the stale orphan owner and rotates both SharedObjects to SOKeyFresh.
	if err := acc.UnlinkDevice(ctx, staleOwner.GetPeerId()); err != nil {
		t.Fatalf("UnlinkDevice staleOwner: %v", err)
	}
	for _, ref := range []*sobject.SharedObjectRef{settingsRef, secretRef} {
		mounted, rel, err := acc.MountSharedObject(ctx, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		so := mounted.(*SharedObject)
		state, err := so.soHost.GetHostState(ctx)
		if err != nil {
			rel()
			t.Fatal(err)
		}
		exposure, err := so.soHost.KeyExposure(ctx, state)
		rel()
		if err != nil || exposure != sobject.SOKeyFresh {
			t.Fatalf("expected SOKeyFresh after unlink for %s, got %v (%v)", ref.GetProviderResourceRef().GetId(), exposure, err)
		}
	}

	// CreateSharedObject now succeeds immediately.
	if _, err := acc.CreateSharedObject(ctx, "unblocked-secret", &sobject.SharedObjectMeta{BodyType: "secret"}, "", ""); err != nil {
		t.Fatalf("CreateSharedObject after unlink: %v", err)
	}
}

// TestUnlinkLinkedSessionWhenAccountSettingsExposed verifies revoking a linked
// AccountSession succeeds without deadlocking even when that Session signed the
// exposed account settings config head.
func TestUnlinkLinkedSessionWhenAccountSettingsExposed(t *testing.T) {
	// Set up an account with one linked AccountSession and one reader to remove.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, acc, _, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	_, _, _, linkedSess, releaseLinked := setupProviderAndSessionInternal(ctx, t)
	defer releaseLinked()
	_, _, _, removedReader, releaseReader := setupProviderAndSessionInternal(ctx, t)
	defer releaseReader()

	settingsRef, err := acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mounted, rel, err := acc.MountSharedObject(ctx, settingsRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	so := mounted.(*SharedObject)
	if err := commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertAccountSession{
			UpsertAccountSession: &account_settings.AccountSession{
				PeerId:        linkedSess.GetPeerId().String(),
				StoragePeerId: linkedSess.GetPeerId().String(),
			},
		},
	}); err != nil {
		rel()
		t.Fatal(err)
	}
	for _, p := range []struct {
		peer *Session
		role sobject.SOParticipantRole
	}{
		{linkedSess, sobject.SOParticipantRole_SOParticipantRole_OWNER},
		{removedReader, sobject.SOParticipantRole_SOParticipantRole_READER},
	} {
		if _, _, _, err := sobject.AddSOParticipantWithBundle(
			ctx, so.soHost, so.GetSharedObjectID(), so.localPriv, so.localPid.String(),
			p.peer.GetPeerId().String(), p.peer.GetPrivKey().GetPublic(), p.peer.sessionBundle, p.role, "", "", nil,
		); err != nil {
			rel()
			t.Fatal(err)
		}
	}
	if removed, err := sobject.RemoveSOParticipant(ctx, so.soHost, removedReader.GetPeerId().String(), linkedSess.GetPrivKey(), nil); err != nil || !removed {
		rel()
		t.Fatalf("linkedSess removal: %v, %v", removed, err)
	}
	rel()

	// UnlinkDevice must remove linkedSess, rotate the exposed key, and mark it revoked.
	if err := acc.UnlinkDevice(ctx, linkedSess.GetPeerId()); err != nil {
		t.Fatalf("UnlinkDevice linkedSess: %v", err)
	}
	settings, err := acc.readAccountSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if member := settings.FindAccountSession(linkedSess.GetPeerId().String()); member == nil || !member.GetRevoked() {
		t.Fatalf("expected linkedSess marked revoked, got %+v", member)
	}
}
