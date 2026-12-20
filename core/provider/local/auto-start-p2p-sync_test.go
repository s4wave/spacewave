package provider_local_test

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
)

// TestAutoStartP2PSyncIfNeededNoDevices verifies the auto-start helper is a
// no-op when no paired devices have been recorded. It must NOT spin up
// P2P sync controllers for accounts that never paired.
func TestAutoStartP2PSyncIfNeededNoDevices(t *testing.T) {
	// Use the test context for the auto-start check.
	ctx := t.Context()

	// Start a local account session and release it when the test returns.
	_, _, acc, sess, release := setupProviderAndSession(ctx, t)
	defer release()

	// Create a session transport and stop it when the test returns.
	if err := acc.EnsureConfiguredSessionTransport(ctx, sess.GetPrivKey()); err != nil {
		t.Fatalf("EnsureConfiguredSessionTransport: %v", err)
	}
	defer acc.StopSessionTransport()

	// Require the session transport before checking auto-start.
	st := acc.GetSessionTransport()
	if st == nil {
		t.Fatal("expected non-nil session transport")
	}

	// Auto-start P2P sync when no paired device needs it. The session mount
	// runs the same check when its transport starts, so the record may already
	// be set; a second pass must leave it set and sync stopped.
	if err := acc.AutoStartP2PSyncIfNeeded(ctx, st); err != nil {
		t.Fatalf("AutoStartP2PSyncIfNeeded: %v", err)
	}

	// Require sync to stay stopped, with the peer source recorded not needed.
	if acc.IsP2PSyncRunning() {
		t.Fatal("expected P2P sync to be idle when no paired devices recorded")
	}
	if !acc.P2PSourceNotNeeded() {
		t.Fatal("expected auto-start to record the peer source not needed")
	}
}

// TestAutoStartP2PSyncIfNeededWithDevice verifies that AutoStartP2PSyncIfNeeded
// calls StartP2PSync when AccountSettings has at least one paired device,
// proving the session-mount path will resume P2P sync after a remount with
// a paired peer.
func TestAutoStartP2PSyncIfNeededWithDevice(t *testing.T) {
	// Use the test context for the paired-device auto-start.
	ctx := t.Context()

	// Start the local account and a remote session, releasing both on return.
	tb, sessRef, acc, sess, release := setupProviderAndSession(ctx, t)
	defer release()
	_, _, _, remoteSess, releaseRemote := setupProviderAndSession(ctx, t)
	defer releaseRemote()

	// Record the remote peer and wait until the paired device is visible.
	remotePeerID := remoteSess.GetPeerId().String()
	if err := acc.RecordPairedDevice(ctx, remotePeerID, "Auto-Start Test Device"); err != nil {
		t.Fatalf("RecordPairedDevice: %v", err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	so, soRelease := mountAccountSettingsSO(ctx, t, tb.Bus, accountID)
	waitPairedDevice(ctx, t, so, remotePeerID)
	soRelease()

	// Create a session transport, auto-start sync, and require it to run.
	if err := acc.EnsureConfiguredSessionTransport(ctx, sess.GetPrivKey()); err != nil {
		t.Fatalf("EnsureConfiguredSessionTransport: %v", err)
	}
	defer acc.StopSessionTransport()
	st := acc.GetSessionTransport()
	if st == nil {
		t.Fatal("expected non-nil session transport")
	}
	if err := acc.AutoStartP2PSyncIfNeeded(ctx, st); err != nil {
		t.Fatalf("AutoStartP2PSyncIfNeeded: %v", err)
	}
	defer acc.StopP2PSync()
	if !acc.IsP2PSyncRunning() {
		t.Fatal("expected P2P sync to be running after auto-start with paired device present")
	}
}

// TestAutoStartP2PSyncIfNeededWithSharedSpace verifies that a Device account
// restores P2P sync after restart even though invite enrollment does not add a
// paired-device record, and that the sync dials the owners in the Space's
// config.
func TestAutoStartP2PSyncIfNeededWithSharedSpace(t *testing.T) {
	// Bound the test and start the local and remote sessions.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Start the local account and a remote Session that will own the Space.
	_, _, acc, sess, release := setupProviderAndSession(ctx, t)
	defer release()
	_, _, _, remoteSess, releaseRemote := setupProviderAndSession(ctx, t)
	defer releaseRemote()
	remotePeerID := remoteSess.GetPeerId().String()

	// Create a space whose config lists the remote Session as an owner.
	spaceRef, err := acc.CreateSharedObject(ctx, "auto-start-shared-space", &sobject.SharedObjectMeta{
		BodyType: "space",
	}, "", "")
	if err != nil {
		t.Fatalf("CreateSharedObject: %v", err)
	}
	object, releaseObject, err := acc.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatalf("MountSharedObject: %v", err)
	}
	defer releaseObject()
	host := object.(sobject.InviteHost)
	var remoteBundle *peer.PeerKeyBundle
	if bpk, ok := remoteSess.GetPrivKey().(peer.BundlePrivKey); ok {
		remoteBundle = bpk.GetKeyBundle()
	}
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, host.GetSOHost(), object.GetSharedObjectID(), host.GetPrivKey(), object.GetPeerID().String(), remotePeerID, remoteSess.GetPrivKey().GetPublic(), remoteBundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, "", "", nil); err != nil {
		t.Fatalf("AddSOParticipant: %v", err)
	}

	// List the space as joined.
	soList := acc.GetSOListCtr().GetValue().CloneVT()
	for _, entry := range soList.GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() == spaceRef.GetProviderResourceRef().GetId() {
			entry.Source = "shared"
		}
	}
	acc.GetSOListCtr().SetValue(soList)

	// Create a session transport and capture the link directive it submits.
	if err := acc.EnsureConfiguredSessionTransport(ctx, sess.GetPrivKey()); err != nil {
		t.Fatalf("EnsureConfiguredSessionTransport: %v", err)
	}
	defer acc.StopSessionTransport()
	st := acc.GetSessionTransport()
	if st == nil {
		t.Fatal("expected non-nil session transport")
	}
	linkTargets := make(chan string, 1)
	removeHandler, err := st.GetChildBus().AddHandler(directive.NewFuncHandler(
		func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			establish, ok := di.GetDirective().(link.EstablishLinkWithPeer)
			if !ok {
				return nil, nil
			}
			select {
			case linkTargets <- establish.EstablishLinkTargetPeerId().String():
			default:
			}
			return nil, nil
		},
	))
	if err != nil {
		t.Fatalf("add link directive handler: %v", err)
	}
	defer removeHandler()

	// Auto-start sync, cancel the request, and require the remote link.
	startCtx, cancelStart := context.WithCancel(ctx)
	if err := acc.AutoStartP2PSyncIfNeeded(startCtx, st); err != nil {
		t.Fatalf("AutoStartP2PSyncIfNeeded: %v", err)
	}
	defer acc.StopP2PSync()
	cancelStart()
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !acc.IsP2PSyncRunning() {
		t.Fatal("expected P2P sync to outlive the session-mount startup context")
	}
	select {
	case target := <-linkTargets:
		if target != remotePeerID {
			t.Fatalf("auto-start link target = %s, want config owner %s", target, remotePeerID)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for auto-start link to %s", remotePeerID)
	}
}

// TestAutoStartP2PSyncIfNeededRetainsParticipants verifies that the owner of a
// Space retains a link to each participant after restart. The participant's
// own dial does not hold the link open, so without this retention the owner
// closes each link after the EstablishLink hold-open and the participant dials
// again.
func TestAutoStartP2PSyncIfNeededRetainsParticipants(t *testing.T) {
	// Bound the whole test. A released link request is disposed after the
	// link's hold-open of 10 s.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Create and mount an owned Space.
	_, _, acc, sess, release := setupProviderAndSession(ctx, t)
	defer release()
	ref, err := acc.CreateSharedObject(ctx, "auto-start-owned-space", &sobject.SharedObjectMeta{
		BodyType: "space",
	}, "", "")
	if err != nil {
		t.Fatalf("CreateSharedObject: %v", err)
	}
	object, releaseObject, err := acc.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatalf("MountSharedObject: %v", err)
	}
	defer releaseObject()

	// Add a participant that joined without a targeted invite.
	host := object.(sobject.InviteHost)
	_, participant, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	participantID, err := peer.IDFromPublicKey(participant)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := sobject.AddSOParticipant(ctx, host.GetSOHost(), object.GetSharedObjectID(), host.GetPrivKey(), object.GetPeerID().String(), participantID.String(), participant, sobject.SOParticipantRole_SOParticipantRole_WRITER, "", "", nil); err != nil {
		t.Fatalf("AddSOParticipant: %v", err)
	}

	// Start the session transport.
	if err := acc.EnsureConfiguredSessionTransport(ctx, sess.GetPrivKey()); err != nil {
		t.Fatalf("EnsureConfiguredSessionTransport: %v", err)
	}
	defer acc.StopSessionTransport()
	st := acc.GetSessionTransport()

	// Record each link the session transport is asked for to the participant,
	// and when that request is released.
	linked, unlinked := make(chan struct{}, 8), make(chan struct{}, 8)
	removeHandler, err := st.GetChildBus().AddHandler(directive.NewFuncHandler(
		func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			establish, ok := di.GetDirective().(link.EstablishLinkWithPeer)
			if !ok || establish.EstablishLinkTargetPeerId() != participantID {
				return nil, nil
			}
			di.AddDisposeCallback(func() { unlinked <- struct{}{} })
			linked <- struct{}{}
			return nil, nil
		},
	))
	if err != nil {
		t.Fatalf("add link directive handler: %v", err)
	}
	defer removeHandler()

	// Auto-start must ask for a link to the participant.
	if err := acc.AutoStartP2PSyncIfNeeded(ctx, st); err != nil {
		t.Fatalf("AutoStartP2PSyncIfNeeded: %v", err)
	}
	defer acc.StopP2PSync()

	// Wait for the link to the participant.
	select {
	case <-linked:
	case <-ctx.Done():
		t.Fatalf("owner did not retain a link to participant %s", participantID)
	}

	// Removing the participant must release its link, so the owner stops
	// dialing a peer its admission now refuses.
	if _, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), participantID.String(), host.GetPrivKey(), nil); err != nil {
		t.Fatalf("RemoveSOParticipant: %v", err)
	}
	select {
	case <-unlinked:
	case <-ctx.Done():
		t.Fatalf("owner kept the link to removed participant %s", participantID)
	}
}

// _ silences unused import lint when only one of the helpers is referenced.
var _ = provider_local.NewFactory
