package resource_session_test

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_session "github.com/s4wave/spacewave/core/resource/session"
	core_session "github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// enrolledDevice is a Device approved into an owner's Space, with its record
// in the Space's World.
type enrolledDevice struct {
	// spaceID is the Space the Device joined.
	spaceID string
	// key is the World key of the Device record.
	key string
	// sessionPeer is the peer the owner approved.
	sessionPeer peer.ID
	// storagePeer is the peer that writes for the Device.
	storagePeer string
	// ownerBus is the bus the owner's account runs on.
	ownerBus bus.Bus
	// ownerAcc is the account that owns the Space.
	ownerAcc *provider_local.ProviderAccount
	// ownerSO is the owner's mounted Space.
	ownerSO *provider_local.SharedObject
	// ownerRes is the owner's Session resource.
	ownerRes *resource_session.SessionResource
	// priv is the Device's durable key.
	priv crypto.PrivKey
}

// approveTestDevice approves a new Device into a Space and records it in the
// World. With join, the Device also redeems its invite over a real link.
func approveTestDevice(ctx context.Context, t *testing.T, join bool) *enrolledDevice {
	// Create the owner's account and Space.
	t.Helper()
	ownerEnv := setupTestEnv(ctx, t)
	ownerRef, _ := ownerEnv.createSession(ctx, t)
	d := &enrolledDevice{spaceID: "retirespace-id", ownerBus: ownerEnv.tb.Bus, ownerAcc: ownerEnv.accessAccount(ctx, t, ownerRef)}
	ownerEnv.createSpaceOnAccount(ctx, t, d.ownerAcc, "RetireSpace")
	d.ownerRes = ownerEnv.buildSessionResource(ctx, t, ownerRef)
	t.Cleanup(d.ownerRes.Close)

	// Keep the owner's Space mounted, so it serves the invite.
	ownerSO, relOwnerSO, err := d.ownerAcc.MountSharedObject(ctx, sobject.NewSharedObjectRef(
		"local", d.ownerAcc.GetAccountID(), d.spaceID, provider_local.SobjectBlockStoreID(d.spaceID),
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOwnerSO)
	d.ownerSO = ownerSO.(*provider_local.SharedObject)

	// Generate the Device's durable key.
	devicePriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if d.sessionPeer, err = peer.IDFromPrivateKey(devicePriv); err != nil {
		t.Fatal(err)
	}
	d.priv = devicePriv

	// Approve the Device's ticket.
	resp := d.approve(ctx, t)
	d.key = resp.GetDeviceObjectKey()
	t.Cleanup(d.ownerAcc.StopSessionTransport)
	t.Cleanup(d.ownerAcc.StopP2PSync)

	// Record the Device in the World as its enrollment does.
	d.writeRecord(ctx, t)
	if join {
		d.join(ctx, t, resp)
	}
	return d
}

// approve approves a fresh ticket of the Device from the owner's Session.
func (d *enrolledDevice) approve(ctx context.Context, t *testing.T) *s4wave_session.ApproveSpaceLinkResponse {
	// Each approval takes a ticket with a new nonce.
	t.Helper()
	ticket, _ := buildDeviceTicket(t, d.priv, d.sessionPeer)
	resp, err := d.ownerRes.ApproveSpaceLink(ctx, &s4wave_session.ApproveSpaceLinkRequest{Ticket: ticket, ResourceId: d.spaceID})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// join redeems the approval over a real link from new, empty storage, and
// returns a function that takes the Device offline.
func (d *enrolledDevice) join(ctx context.Context, t *testing.T, resp *s4wave_session.ApproveSpaceLinkResponse) func() {
	// Load the Device's durable key.
	t.Helper()
	deviceEnv, devicePriv := setupTestEnv(ctx, t), d.priv
	devicePEM, err := keypem.MarshalPrivKeyPem(devicePriv)
	if err != nil {
		t.Fatal(err)
	}

	// Join the Space from the Device's own account.
	deviceRef, err := deviceEnv.prov.CreateLocalAccountAndSessionWithKey(ctx, "", devicePEM)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deviceEnv.sessCtrl.RegisterSession(ctx, deviceRef, &core_session.SessionMetadata{
		ProviderDisplayName: "Local",
		ProviderId:          "local",
		ProviderAccountId:   deviceRef.GetProviderResourceRef().GetProviderAccountId(),
	}); err != nil {
		t.Fatal(err)
	}
	deviceAcc := deviceEnv.accessAccount(ctx, t, deviceRef)
	if err := deviceAcc.EnsureConfiguredSessionTransport(ctx, devicePriv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(deviceAcc.StopSessionTransport)
	connectSessionTransportsForTest(ctx, t, deviceAcc.GetSessionTransport(), d.ownerAcc.GetSessionTransport())
	if _, err := deviceAcc.JoinViaInvite(ctx, devicePriv, resp.GetLocalCompletion().GetInvite(), ""); err != nil {
		t.Fatal(err)
	}

	// The Device writes through a storage peer of its own.
	deviceSO, relDeviceSO, err := deviceAcc.MountSharedObject(ctx, sobject.NewSharedObjectRef(
		"local", deviceAcc.GetAccountID(), d.spaceID, provider_local.SobjectBlockStoreID(d.spaceID),
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relDeviceSO)
	d.storagePeer = deviceSO.(*provider_local.SharedObject).GetPeerID().String()
	if d.storagePeer == d.sessionPeer.String() {
		t.Fatal("the Device writes through its session peer")
	}
	for _, id := range []string{d.sessionPeer.String(), d.storagePeer} {
		if !d.participates(ctx, t, id) {
			t.Fatalf("approval did not admit %s", id)
		}
	}
	return deviceAcc.StopSessionTransport
}

// writeRecord creates the Device's World record as session ready.
func (d *enrolledDevice) writeRecord(ctx context.Context, t *testing.T) {
	// Open the owner's World.
	t.Helper()
	spaceRes, release, err := d.ownerRes.MountSpace(ctx, d.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Create the typed record.
	err = world.ExecTransaction(ctx, spaceRes.GetWorldEngine(), true, func(ctx context.Context, ws world.WorldState) error {
		// Create the record's body.
		obj, _, err := world.CreateWorldObject(ctx, ws, d.key, func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_device.Device{
				PeerId:     d.sessionPeer.String(),
				Label:      "Old laptop",
				SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
			}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}

		// Mark it as a Device.
		return world_types.SetObjectType(ctx, ws, d.key, s4wave_device.DeviceTypeID)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// setupState reads the setup state of the Device's World record.
func (d *enrolledDevice) setupState(ctx context.Context, t *testing.T) s4wave_device.DeviceSetupState {
	// Open the owner's World.
	t.Helper()
	spaceRes, release, err := d.ownerRes.MountSpace(ctx, d.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Read the record.
	var state s4wave_device.DeviceSetupState
	err = world.ExecTransaction(ctx, spaceRes.GetWorldEngine(), false, func(ctx context.Context, ws world.WorldState) error {
		device, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, d.key)
		state = device.GetSetupState()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// participates reports whether the owner's Space admits peerID or grants it
// any key epoch.
func (d *enrolledDevice) participates(ctx context.Context, t *testing.T, peerID string) bool {
	// Read the owner's Space state.
	t.Helper()
	state, err := d.ownerSO.GetSOHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Look for a config entry or a key grant.
	for _, p := range state.GetConfig().GetParticipants() {
		if p.GetPeerId() == peerID {
			return true
		}
	}
	for _, epoch := range state.GetKeyEpochs() {
		if epoch.FindGrant(peerID) != nil {
			return true
		}
	}
	return false
}

// retire retires the Device from the owner's Session.
func (d *enrolledDevice) retire(ctx context.Context) error {
	_, err := d.ownerRes.RetireDevice(ctx, &s4wave_session.RetireDeviceRequest{ResourceId: d.spaceID, DeviceObjectKey: d.key})
	return err
}

// requireRetired fails unless no peer of the Device keeps access and its record
// is retired.
func (d *enrolledDevice) requireRetired(ctx context.Context, t *testing.T) {
	t.Helper()
	for _, id := range []string{d.sessionPeer.String(), d.storagePeer} {
		if d.participates(ctx, t, id) {
			t.Fatalf("peer %s kept access to the Space", id)
		}
	}
	if got := d.setupState(ctx, t); got != s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
		t.Fatalf("setup state = %v, want REVOKED", got)
	}
}

// TestRetireDeviceRemovesEveryPeer checks that retiring an enrolled Device
// removes the storage peer it writes through as well as the peer the owner
// approved, and that retiring it again succeeds.
func TestRetireDeviceRemovesEveryPeer(t *testing.T) {
	// Retire an enrolled Device.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)

	// Repeat it, as a caller does after a failure.
	if err := d.retire(ctx); err != nil {
		t.Fatalf("retire again: %v", err)
	}
	d.requireRetired(ctx, t)
}

// TestRetireDeviceFindsLeftStoragePeer checks that a Device whose session peer
// alone was removed, as an earlier version did, still loses its storage peer.
func TestRetireDeviceFindsLeftStoragePeer(t *testing.T) {
	// Remove only the session peer.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	removed, err := sobject.RemoveSOParticipant(ctx, d.ownerSO.GetSOHost(), d.sessionPeer.String(), d.ownerSO.GetPrivKey(), nil)
	if err != nil || !removed {
		t.Fatalf("remove session peer = %v, %v", removed, err)
	}
	if !d.participates(ctx, t, d.storagePeer) {
		t.Fatal("the storage peer left with the session peer")
	}

	// Retire the Device.
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
}

// TestRetireDeviceRemovesReplacedStorage checks that a Device approved again
// after it lost its storage loses the storage peers of both approvals.
func TestRetireDeviceRemovesReplacedStorage(t *testing.T) {
	// Join, lose the storage, then join again with the same key.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, false)
	stop := d.join(ctx, t, d.approve(ctx, t))
	first := d.storagePeer
	stop()
	d.join(ctx, t, d.approve(ctx, t))
	if d.storagePeer == first || !d.participates(ctx, t, first) {
		t.Fatal("the second approval did not add a second storage peer")
	}

	// Retire the Device.
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
	if d.participates(ctx, t, first) {
		t.Fatal("the first storage peer kept access")
	}
}

// TestRetireDeviceReportsOrphanedStorage checks that retiring does not call a
// Device gone while a storage peer that no record explains participates.
func TestRetireDeviceReportsOrphanedStorage(t *testing.T) {
	// Admit a storage peer that no session shares.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	d.admitPeer(ctx, t, orphan, pub, &sobject.SOAccountClaim{AccountId: "device-account", StoragePeerId: orphan.String()})

	// Retire the Device, then again once the owner removed the orphan.
	d.requireRefused(ctx, t, orphan.String())
	d.remove(ctx, t, orphan.String())
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
}

// TestRetireDeviceKeepsOtherSpaces checks that retiring a Device in one Space
// leaves its access to another, so a record forged in a shared Space cannot
// cut a Device off elsewhere.
func TestRetireDeviceKeepsOtherSpaces(t *testing.T) {
	// Record the Device in a second Space that it never joined.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	meta, err := space.NewSharedObjectMeta("OtherSpace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ownerAcc.CreateSharedObject(ctx, "otherspace-id", meta, "", ""); err != nil {
		t.Fatal(err)
	}

	// Give the Device a record there.
	other := *d
	other.spaceID = "otherspace-id"
	other.writeRecord(ctx, t)

	// Retire it there.
	if err := other.retire(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{d.sessionPeer.String(), d.storagePeer} {
		if !d.participates(ctx, t, id) {
			t.Fatalf("retiring in one Space removed %s from another", id)
		}
	}

	// It can still be retired in the first Space.
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
}

// grantSecret creates a Secret of the Space spaceID and grants it to id. It
// returns a check of whether the Secret still admits id.
func (d *enrolledDevice) grantSecret(ctx context.Context, t *testing.T, spaceID string, id peer.ID) func() bool {
	// Create the Secret on the owner's account.
	t.Helper()
	secret, err := s4wave_secret.CreateSecretObject(ctx, d.ownerBus, d.ownerAcc, s4wave_secret.CreateSecretOptions{
		SpaceID: spaceID,
		Kind:    s4wave_secret.SecretKindProviderCredential,
		Value:   []byte("credential"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Grant it to the peer.
	pub, err := peer.ResolveSigningKey(nil, id)
	if err != nil {
		t.Fatal(err)
	}
	reader := sobject.SOParticipantRole_SOParticipantRole_READER
	if _, _, err := s4wave_secret.AddSecretParticipant(ctx, d.ownerBus, secret, id.String(), pub, nil, reader, ""); err != nil {
		t.Fatal(err)
	}
	return func() bool {
		// Read the Secret as the peer would.
		_, err := s4wave_secret.ReadSecretPayloadForPeer(ctx, d.ownerBus, secret, "", id.String())
		return err == nil
	}
}

// TestRetireDeviceRevokesSecrets checks that a retired Device loses the Secrets
// of the Space and keeps those of another, and that a record forged for a peer
// the owner never approved takes no Secret from it.
func TestRetireDeviceRevokesSecrets(t *testing.T) {
	// Grant the Device a Secret in each of two Spaces.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	here := d.grantSecret(ctx, t, d.spaceID, d.sessionPeer)
	elsewhere := d.grantSecret(ctx, t, "otherspace-id", d.sessionPeer)
	if !here() || !elsewhere() {
		t.Fatal("the Device cannot read the Secrets it was granted")
	}

	// Grant one to a peer that never joined.
	_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := peer.IDFromPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	outside := d.grantSecret(ctx, t, d.spaceID, outsider)

	// Forge a record for it.
	forged := *d
	forged.sessionPeer, forged.key = outsider, s4wave_device_world.EnrolledDeviceObjectKey(outsider)
	forged.writeRecord(ctx, t)
	forged.requireRefused(ctx, t, "did not approve")
	if !outside() {
		t.Fatal("a forged record took a Secret from its reader")
	}

	// Retire the Device.
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
	if here() {
		t.Fatal("the retired Device can still read a Secret of the Space")
	}
	if !elsewhere() || !outside() {
		t.Fatal("retiring took a Secret it should not have")
	}
}

// staleAccount is an account whose shared objects hold an older state than
// their provider until they are pulled.
type staleAccount struct {
	*provider_local.ProviderAccount
	// pull runs when a caller pulls a shared object.
	pull func() error
}

// MountSharedObject mounts a shared object that can be pulled.
func (a *staleAccount) MountSharedObject(ctx context.Context, ref *sobject.SharedObjectRef, released func()) (sobject.SharedObject, func(), error) {
	so, release, err := a.ProviderAccount.MountSharedObject(ctx, ref, released)
	if err != nil {
		return nil, nil, err
	}
	return &staleSharedObject{SharedObject: so.(*provider_local.SharedObject), pull: a.pull}, release, nil
}

// staleSharedObject is a shared object of a staleAccount.
type staleSharedObject struct {
	*provider_local.SharedObject
	// pull brings the state up to date.
	pull func() error
}

// PullLatestState brings the state up to date.
func (s *staleSharedObject) PullLatestState(context.Context) error { return s.pull() }

// TestRevokeSpacePeersPullsFirst checks that a Secret granted on another
// computer, which this one learns of only by pulling, is revoked too.
func TestRevokeSpacePeersPullsFirst(t *testing.T) {
	// Create a Secret that is granted to the Device when it is pulled.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, false)

	// The Secret starts out readable by its owner alone.
	owner := d.ownerSO.GetPeerID()
	secret, err := s4wave_secret.CreateSecretObject(ctx, d.ownerBus, d.ownerAcc, s4wave_secret.CreateSecretOptions{SpaceID: d.spaceID, Value: []byte("credential")})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := peer.ResolveSigningKey(nil, d.sessionPeer)
	if err != nil {
		t.Fatal(err)
	}

	// Pulling learns of the grant.
	pulls := 0
	account := &staleAccount{ProviderAccount: d.ownerAcc, pull: func() error {
		// Grant the Device as the other computer did.
		pulls++
		reader := sobject.SOParticipantRole_SOParticipantRole_READER
		_, _, err := s4wave_secret.AddSecretParticipant(ctx, d.ownerBus, secret, d.sessionPeer.String(), pub, nil, reader, "")
		return err
	}}

	// Revoke the Device.
	if err := s4wave_secret.RevokeSpacePeers(ctx, account, d.spaceID, []string{d.sessionPeer.String()}, true); err != nil {
		t.Fatal(err)
	}
	if pulls != 1 {
		t.Fatalf("pulled %d times, want 1", pulls)
	}
	if _, err := s4wave_secret.ReadSecretPayloadForPeer(ctx, d.ownerBus, secret, "", d.sessionPeer.String()); err == nil {
		t.Fatal("the Device can still read a Secret granted on another computer")
	}
	if _, err := s4wave_secret.ReadSecretPayloadForPeer(ctx, d.ownerBus, secret, "", owner.String()); err != nil {
		t.Fatalf("the owner lost its Secret: %v", err)
	}
}

// TestApproveRefusesRetiredDevice checks that a Device cannot join again while
// the Space still records it as retired.
func TestApproveRefusesRetiredDevice(t *testing.T) {
	// Retire an enrolled Device.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}

	// Approve a new ticket of it.
	ticket, _ := buildDeviceTicket(t, d.priv, d.sessionPeer)
	req := &s4wave_session.ApproveSpaceLinkRequest{Ticket: ticket, ResourceId: d.spaceID}
	if _, err := d.ownerRes.ApproveSpaceLink(ctx, req); err == nil || !strings.Contains(err.Error(), "was retired") {
		t.Fatalf("approve a retired Device = %v, want a refusal", err)
	}

	// Remove the retired record. The same ticket is then still good.
	spaceRes, release, err := d.ownerRes.MountSpace(ctx, d.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := world.ExecTransaction(ctx, spaceRes.GetWorldEngine(), true, func(ctx context.Context, ws world.WorldState) error {
		_, err := ws.DeleteObject(ctx, d.key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ownerRes.ApproveSpaceLink(ctx, req); err != nil {
		t.Fatalf("approve after removing the retired record: %v", err)
	}
}

// TestRetireDeviceRevokesUnredeemedInvite checks that a Device retired before
// it joined cannot join with the invite its approval issued.
func TestRetireDeviceRevokesUnredeemedInvite(t *testing.T) {
	// Retire a Device that never joined.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, false)
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}

	// Require its invite to be revoked.
	state, err := d.ownerSO.GetSOHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, invite := range state.GetInvites() {
		if invite.GetTargetPeerId() != d.sessionPeer.String() {
			continue
		}
		found = true
		if !invite.GetRevoked() {
			t.Fatal("the retired Device can still redeem its invite")
		}
	}
	if !found {
		t.Fatal("approval stored no invite for the Device")
	}
}

// admit adds a new peer to the owner's Space as a writer that holds claim.
func (d *enrolledDevice) admit(ctx context.Context, t *testing.T, claim *sobject.SOAccountClaim) peer.ID {
	// Generate the peer.
	t.Helper()
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	// Admit it under the owner's key.
	d.admitPeer(ctx, t, id, pub, claim)
	return id
}

// admitPeer adds id to the owner's Space as a writer that holds claim.
func (d *enrolledDevice) admitPeer(ctx context.Context, t *testing.T, id peer.ID, pub crypto.PubKey, claim *sobject.SOAccountClaim) {
	t.Helper()
	if _, _, _, err := sobject.AddSOParticipant(
		ctx, d.ownerSO.GetSOHost(), d.spaceID, d.ownerSO.GetPrivKey(), d.ownerSO.GetPeerID().String(),
		id.String(), pub, sobject.SOParticipantRole_SOParticipantRole_WRITER, "", "", claim,
	); err != nil {
		t.Fatal(err)
	}
}

// remove removes a peer from the owner's Space as its owner does by hand.
func (d *enrolledDevice) remove(ctx context.Context, t *testing.T, id string) {
	t.Helper()
	removed, err := sobject.RemoveSOParticipant(ctx, d.ownerSO.GetSOHost(), id, d.ownerSO.GetPrivKey(), nil)
	if err != nil || !removed {
		t.Fatalf("remove %s = %v, %v", id, removed, err)
	}
}

// requireRefused fails unless retiring the Device fails with an error that
// contains want and leaves the record unretired.
func (d *enrolledDevice) requireRefused(ctx context.Context, t *testing.T, want string) {
	t.Helper()
	if err := d.retire(ctx); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("retire = %v, want an error containing %q", err, want)
	}
	if got := d.setupState(ctx, t); got == s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
		t.Fatal("a refused retire marked the record retired")
	}
}

// TestRetireDeviceIgnoresEditedPeer checks that a Device cannot have the owner
// remove another member by naming that member in a Device record.
func TestRetireDeviceIgnoresEditedPeer(t *testing.T) {
	// Admit a collaborator beside the Device.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	collaborator := d.admit(ctx, t, nil)

	// Name the collaborator in the Device's own record.
	spaceRes, release, err := d.ownerRes.MountSpace(ctx, d.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := world.ExecTransaction(ctx, spaceRes.GetWorldEngine(), true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, d.key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_device.Device{PeerId: collaborator.String(), Label: "Old laptop"}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d.requireRefused(ctx, t, "not enrolled for")

	// Give the collaborator a record under its own key.
	forged := *d
	forged.sessionPeer, forged.key = collaborator, s4wave_device_world.EnrolledDeviceObjectKey(collaborator)
	forged.writeRecord(ctx, t)
	forged.requireRefused(ctx, t, provider_local.ErrDeviceNotLinked.Error())

	// The collaborator keeps its access.
	if !d.participates(ctx, t, collaborator.String()) {
		t.Fatal("the owner removed a member it never approved as a Device")
	}
}

// TestRetireDeviceKeepsSiblingSession checks that retiring one session of a
// machine with two neither removes the other nor claims the machine is gone.
func TestRetireDeviceKeepsSiblingSession(t *testing.T) {
	// Admit a second session that the Device's storage peer writes for.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, true)
	var claim *sobject.SOAccountClaim
	state, err := d.ownerSO.GetSOHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range state.GetConfig().GetParticipants() {
		if p.GetPeerId() == d.sessionPeer.String() {
			claim = p.GetAccountClaim()
		}
	}
	sibling := d.admit(ctx, t, claim).String()

	// Retire the first session.
	d.requireRefused(ctx, t, sibling)
	if d.participates(ctx, t, d.sessionPeer.String()) {
		t.Fatal("the retired session kept access")
	}
	if !d.participates(ctx, t, sibling) || !d.participates(ctx, t, d.storagePeer) {
		t.Fatal("retiring one session removed another")
	}

	// Retire again once the second session is revoked.
	d.remove(ctx, t, sibling)
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
}

// TestRetireDeviceReportsUnrecordedPeer checks that a Device admitted without
// an account claim is not called retired while a peer that may be its storage
// peer participates.
func TestRetireDeviceReportsUnrecordedPeer(t *testing.T) {
	// Admit both peers of a Device without a claim.
	ctx, cancel := context.WithTimeout(t.Context(), localEnrollmentTestTimeout)
	defer cancel()
	d := approveTestDevice(ctx, t, false)
	pub, err := peer.ResolveSigningKey(nil, d.sessionPeer)
	if err != nil {
		t.Fatal(err)
	}
	d.admitPeer(ctx, t, d.sessionPeer, pub, nil)
	d.storagePeer = d.admit(ctx, t, nil).String()

	// Retire the Device, which removes only the peer the owner approved.
	d.requireRefused(ctx, t, d.storagePeer)
	if d.participates(ctx, t, d.sessionPeer.String()) {
		t.Fatal("the approved peer kept access")
	}

	// Retire again once the owner removed the other peer.
	d.remove(ctx, t, d.storagePeer)
	if err := d.retire(ctx); err != nil {
		t.Fatal(err)
	}
	d.requireRetired(ctx, t)
}
