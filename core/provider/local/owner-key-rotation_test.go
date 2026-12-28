//go:build !js && !tinygo

package provider_local_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// TestOwnerRotatesLocalSpaceKey checks that the owner of a local Space rotates
// its key through the SharedObject, granting the next epoch to every reader
// with a current grant and keeping the prior epoch.
func TestOwnerRotatesLocalSpaceKey(t *testing.T) {
	// Start the owner account and a member account.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, _, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, _, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()

	// Create and mount a Space owned by the owner account.
	spaceRef, err := owner.CreateSharedObject(ctx, "rotate-key-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()

	// Add the member as a reader and record the state before rotation.
	host := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, host, memberSess)
	before, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The owner rotates the Space key through the SharedObject.
	rotator, ok := spaceSO.(sobject.KeyEpochRotator)
	if !ok {
		t.Fatal("local Space does not rotate its key")
	}
	epoch, err := rotator.RotateKeyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prior := before.CurrentKeyEpoch().GetEpoch()
	if epoch.GetEpoch() <= prior || epoch.GetEpoch()>>16 != before.GetConfig().GetConfigChainSeqno() {
		t.Fatalf("rotated to epoch %d after %d", epoch.GetEpoch(), prior)
	}

	// The stored epoch grants the owner and the member a current key.
	after, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.CurrentKeyEpoch().GetEpoch() != epoch.GetEpoch() {
		t.Fatalf("stored current epoch %d, want %d", after.CurrentKeyEpoch().GetEpoch(), epoch.GetEpoch())
	}
	ownerInner, legacy, err := after.CurrentKeyEpoch().FindGrant(spaceSO.GetPeerID().String()).OpenInnerData(host.GetPrivKey(), nil, spaceSO.GetSharedObjectID())
	if err != nil || legacy {
		t.Fatalf("owner grant: legacy=%v, err=%v", legacy, err)
	}
	memberGrant := after.CurrentKeyEpoch().FindGrant(memberSess.GetPeerId().String())
	memberInner, legacy, err := memberGrant.OpenInnerData(memberSess.GetPrivKey(), memberSess.GetKemPrivKey(), spaceSO.GetSharedObjectID())
	if err != nil || legacy || !memberInner.EqualVT(ownerInner) {
		t.Fatalf("member grant: legacy=%v, err=%v", legacy, err)
	}

	// The prior epoch stays with its grants.
	if !after.GetKeyEpoch(prior).EqualVT(before.CurrentKeyEpoch()) {
		t.Fatal("rotation changed the prior key epoch")
	}
}

// TestOwnerRotatesHostedLocalSpaceKey checks that the owner of a shared local
// Space removes a member and rotates the key, although hosting enrolled the
// owner's own Session as a second owner, and that beside another Device's
// identity only the owner that signed the held config rotates.
func TestOwnerRotatesHostedLocalSpaceKey(t *testing.T) {
	// Start the owner account, a member account and another Device's account.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, ownerSess, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, _, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()
	_, _, _, otherSess, releaseOther := setupProviderAndSession(ctx, t)
	defer releaseOther()

	// Create and mount a Space, and share it with the member.
	spaceRef, err := owner.CreateSharedObject(ctx, "rotate-hosted-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()
	inviteHost := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, inviteHost, memberSess)

	// Start the transport and the sync a mount starts for a shared Space.
	if err := owner.EnsureConfiguredSessionTransport(ctx, ownerSess.GetPrivKey()); err != nil {
		t.Fatal(err)
	}
	defer owner.StopSessionTransport()
	if err := owner.AutoStartP2PSyncIfNeeded(ctx, owner.GetSessionTransport()); err != nil {
		t.Fatal(err)
	}

	// Wait until hosting enrolled the owner's Session and dropped it from the
	// trimming roster, its last config change.
	host := inviteHost.GetSOHost()
	session := ownerSess.GetPeerId().String()
	states, relStates, err := host.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relStates()
	if _, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		cfg := state.GetConfig()
		return sobject.IsOwner(cfg.GetParticipantRole(session)) && slices.Contains(cfg.GetRosterDroppedPeerIds(), session), nil
	}, nil); err != nil {
		t.Fatalf("hosting did not enroll the owner's Session: %v", err)
	}

	// The owner removes the member, which replaces the key, and rotates again.
	// Its Session receives the new keys and the member does not.
	member := memberSess.GetPeerId().String()
	if _, err := sobject.RemoveSOParticipant(ctx, host, member, inviteHost.GetPrivKey(), nil); err != nil {
		t.Fatal(err)
	}
	removal, err := host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if epoch := removal.CurrentKeyEpoch(); epoch.GetConfigChainSeqno() != removal.GetConfig().GetConfigChainSeqno() || epoch.FindGrant(member) != nil {
		t.Fatalf("the removal left key epoch %d", epoch.GetEpoch())
	}
	rotator := spaceSO.(sobject.KeyEpochRotator)
	epoch, err := rotator.RotateKeyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := epoch.FindGrant(session).OpenInnerData(ownerSess.GetPrivKey(), ownerSess.GetKemPrivKey(), spaceSO.GetSharedObjectID()); err != nil {
		t.Fatalf("grant of the owner's Session: %v", err)
	}
	if epoch.FindGrant(member) != nil {
		t.Fatal("the removed member received the new key")
	}

	// The transport stops. The mounted Session is still the account's own.
	owner.StopSessionTransport()
	if _, err := rotator.RotateKeyEpoch(ctx); err != nil {
		t.Fatalf("rotation without a transport: %v", err)
	}

	// Another Device's Session joins as an owner. This Device signed the change
	// that admitted it, so it still issues the epochs.
	var bundle *peer.PeerKeyBundle
	if key, ok := otherSess.GetPrivKey().(peer.BundlePrivKey); ok {
		bundle = key.GetKeyBundle()
	}
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, host, spaceSO.GetSharedObjectID(), inviteHost.GetPrivKey(), spaceSO.GetPeerID().String(), otherSess.GetPeerId().String(), otherSess.GetPrivKey().GetPublic(), bundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rotator.RotateKeyEpoch(ctx); err != nil {
		t.Fatalf("rotation by the signer of the config: %v", err)
	}

	// The other Device changes the roster, and issues the epochs from there.
	if _, err := sobject.SetSORoster(ctx, host, []string{session, otherSess.GetPeerId().String()}, otherSess.GetPrivKey()); err != nil {
		t.Fatal(err)
	}
	if _, err := rotator.RotateKeyEpoch(ctx); !errors.Is(err, sobject.ErrKeyRotationShared) {
		t.Fatalf("rotation after another Device's change: %v", err)
	}
}

// TestMountReplacesExposedKey checks that a mounted local Space replaces its
// key after a removal that kept it, as an older build commits one.
func TestMountReplacesExposedKey(t *testing.T) {
	// Create a Space with a reader.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, _, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, _, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()
	spaceRef, err := owner.CreateSharedObject(ctx, "exposed-key-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()
	inviteHost := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, inviteHost, memberSess)
	host := inviteHost.GetSOHost()

	// Commit a removal that drops only the member's grants.
	member := memberSess.GetPeerId().String()
	before, err := host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := before.GetConfig().CloneVT()
	next.Participants = slices.DeleteFunc(next.Participants, func(p *sobject.SOParticipantConfig) bool { return p.GetPeerId() == member })
	if err := sobject.ChangeSOConfig(ctx, host, before, next, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, inviteHost.GetPrivKey(), nil, func(state *sobject.SOState) error {
		for _, epoch := range state.GetKeyEpochs() {
			epoch.Grants = slices.DeleteFunc(epoch.Grants, func(g *sobject.SOGrant) bool { return g.GetPeerId() == member })
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The mount issues an epoch under the new config, and a write uses it.
	states, relStates, err := host.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relStates()
	replaced, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.CurrentKeyEpoch().GetEpoch() > before.CurrentKeyEpoch().GetEpoch(), nil
	}, nil)
	if err != nil {
		t.Fatalf("the mount kept the key: %v", err)
	}
	if replaced.CurrentKeyEpoch().FindGrant(member) != nil {
		t.Fatal("the removed member received the new key")
	}
	if exposure, err := host.KeyExposure(ctx, replaced); err != nil || exposure != sobject.SOKeyFresh {
		t.Fatalf("key exposure %v, %v", exposure, err)
	}
}

// TestHostingDropsCheckpointingSession checks that hosting drops the account's
// Session from the roster although the Session checkpoints ahead of the storage
// identity, and that the storage identity still issues the key under the config
// the Session signed, beside another Device's owner.
func TestHostingDropsCheckpointingSession(t *testing.T) {
	// Start the owner account and another Device's account.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, ownerSess, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	if err := owner.WaitP2PSourceNotNeeded(ctx); err != nil {
		t.Fatalf("initial auto-start did not finish: %v", err)
	}
	_, _, _, otherSess, releaseOther := setupProviderAndSession(ctx, t)
	defer releaseOther()

	// Create and mount a Space, and add both Sessions as owners.
	spaceRef, err := owner.CreateSharedObject(ctx, "session-first-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()
	inviteHost := spaceSO.(sobject.InviteHost)
	host, storage := inviteHost.GetSOHost(), spaceSO.GetPeerID().String()
	for _, sess := range []*provider_local.Session{ownerSess, otherSess} {
		var bundle *peer.PeerKeyBundle
		if key, ok := sess.GetPrivKey().(peer.BundlePrivKey); ok {
			bundle = key.GetKeyBundle()
		}
		if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, host, spaceSO.GetSharedObjectID(), inviteHost.GetPrivKey(), storage, sess.GetPeerId().String(), sess.GetPrivKey().GetPublic(), bundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, "", "", nil); err != nil {
			t.Fatal(err)
		}
	}

	// List the account's Session first, so it checkpoints.
	session := ownerSess.GetPeerId().String()
	before, err := host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := before.GetConfig().CloneVT()
	slices.SortStableFunc(next.Participants, func(a, b *sobject.SOParticipantConfig) int {
		switch session {
		case a.GetPeerId():
			return -1
		case b.GetPeerId():
			return 1
		}
		return 0
	})
	if next.Checkpointer() != session {
		t.Fatal("the Session does not checkpoint")
	}
	if err := sobject.ChangeSOConfig(ctx, host, before, next, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_ROSTER, inviteHost.GetPrivKey(), nil, nil); err != nil {
		t.Fatal(err)
	}

	// Start the transport and the sync, whose hosting drops the Session.
	if err := owner.EnsureConfiguredSessionTransport(ctx, ownerSess.GetPrivKey()); err != nil {
		t.Fatal(err)
	}
	defer owner.StopSessionTransport()
	if err := owner.AutoStartP2PSyncIfNeeded(ctx, owner.GetSessionTransport()); err != nil {
		t.Fatal(err)
	}
	states, relStates, err := host.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relStates()
	dropped, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return slices.Contains(state.GetConfig().GetRosterDroppedPeerIds(), session), nil
	}, nil)
	if err != nil {
		t.Fatalf("hosting did not drop the Session: %v", err)
	}
	if got := dropped.GetConfig().Checkpointer(); got != storage {
		t.Fatalf("checkpointer %s after the drop", got)
	}

	// The Session signed the held config, and the storage identity issues.
	entry, err := host.ReadConfigEntry(ctx, dropped.GetConfig().GetConfigChainHash())
	if err != nil {
		t.Fatal(err)
	}
	if _, signer, err := entry.GetSignatures()[0].Signer(); err != nil || signer.String() != session {
		t.Fatalf("drop signed by %s, %v", signer, err)
	}
	if _, err := spaceSO.(sobject.KeyEpochRotator).RotateKeyEpoch(ctx); err != nil {
		t.Fatalf("rotation under a config the Session signed: %v", err)
	}
}
