package resource_session

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// RetireDevice removes every peer of a Device from its Space and from the
// Secrets of that Space the account holds, then marks the Device record
// retired. The record is marked only once none of them admits the Device, so a
// retired record means the access is gone.
func (r *SessionResource) RetireDevice(
	ctx context.Context,
	req *s4wave_session.RetireDeviceRequest,
) (*s4wave_session.RetireDeviceResponse, error) {
	// Require the Space and the Device record.
	spaceID, key := req.GetResourceId(), req.GetDeviceObjectKey()
	if spaceID == "" {
		return nil, errors.New("resource_id is required")
	}
	if key == "" {
		return nil, world.ErrEmptyObjectKey
	}

	// Mount the Space and read which peer the record names.
	spaceRes, release, err := r.MountSpace(ctx, spaceID)
	if err != nil {
		return nil, errors.Wrap(err, "mount space")
	}
	defer release()
	engine := spaceRes.GetWorldEngine()
	devicePeerID, err := readDevicePeer(ctx, engine, key)
	if err != nil {
		return nil, err
	}
	if devicePeerID == r.session.GetPeerId() {
		return nil, errors.New("this Session runs on that Device: retire it from another Device")
	}

	// Remove the Device from the Space before recording that it is gone.
	account := r.session.GetProviderAccount()
	localAcc, _ := account.(*provider_local.ProviderAccount)
	var revoked *provider_local.RevokedDevice
	switch {
	case localAcc != nil:
		revoked, err = localAcc.RevokeSpaceDevice(ctx, spaceID, devicePeerID)
	case r.swRes != nil:
		revoked, err = r.swRes.revokeSpaceDevice(ctx, spaceID, devicePeerID)
	default:
		err = errors.New("session provider does not support retiring a Device")
	}
	if err != nil {
		return nil, errors.Wrap(err, "revoke Device access")
	}

	// Remove it from the Space's Secrets, which are shared objects of their own.
	soProvider, err := sobject.GetSharedObjectProviderAccountFeature(ctx, account)
	if err != nil {
		return nil, err
	}
	if err := s4wave_secret.RevokeSpacePeers(ctx, soProvider, spaceID, revoked.PeerIDs, revoked.Approved); err != nil {
		return nil, err
	}

	// Mark the record retired.
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := ws.ApplyWorldOp(ctx, s4wave_device.NewRetireDeviceOp(key, time.Now()), r.session.GetPeerId())
		return err
	})
	if err != nil {
		return nil, errors.Wrap(err, "mark Device retired")
	}
	return &s4wave_session.RetireDeviceResponse{}, nil
}

// requireDeviceNotRetired returns an error when the Space records the Device of
// id as retired. A Device that joined again under a retired record would have
// access while the Space says it has none.
func requireDeviceNotRetired(ctx context.Context, r *SessionResource, spaceID string, id peer.ID) error {
	// Open the Space's World.
	spaceRes, release, err := r.MountSpace(ctx, spaceID)
	if err != nil {
		return errors.Wrap(err, "mount space")
	}
	defer release()

	// Read the record, which a new Device does not have.
	return world.ExecTransaction(ctx, spaceRes.GetWorldEngine(), false, func(ctx context.Context, ws world.WorldState) error {
		// Look the record up at the key an enrollment gives it.
		key := s4wave_device_world.EnrolledDeviceObjectKey(id)
		found, err := ws.HasObject(ctx, key)
		if err != nil || !found {
			return err
		}
		device, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		if err != nil {
			return errors.Wrap(err, "read Device")
		}

		// Require the owner to remove a retired record first.
		if device.GetSetupState() == s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
			return errors.New("this Device was retired from the Space: remove the retired Device, then approve it again")
		}
		return nil
	})
}

// readDevicePeer returns the peer ID the Device record at key names. The key is
// derived from the enrolled peer, so a record edited to name another peer is
// refused.
func readDevicePeer(ctx context.Context, engine world.Engine, key string) (peer.ID, error) {
	// Read the record from one World snapshot.
	var device *s4wave_device.Device
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		// Require a Device record.
		if err := world_types.CheckObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
			return err
		}

		// Read its body.
		var err error
		device, err = world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		return err
	})
	if err != nil {
		return "", errors.Wrap(err, "read Device")
	}

	// Decode the peer the record names.
	id, err := peer.IDB58Decode(device.GetPeerId())
	if err != nil {
		return "", errors.Wrap(err, "parse Device peer id")
	}
	if s4wave_device_world.EnrolledDeviceObjectKey(id) != key {
		return "", errors.New("the Device record names a peer it was not enrolled for")
	}
	return id, nil
}

// revokeSpaceDevice removes a Device of this cloud account from a Space. It
// changes nothing until the Device's Session is signed out, for two reasons. The
// account enrolls its signed-in Sessions in Spaces, so the Device could come
// back. And any writer can edit the record that named the peer, while signing
// out takes an account credential, which proves that the owner means this one.
func (r *SpacewaveSessionResource) revokeSpaceDevice(ctx context.Context, spaceID string, devicePeerID peer.ID) (*provider_local.RevokedDevice, error) {
	// Mount the Space and require its owner.
	swSO, release, err := r.mountSpaceSO(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := requireSpaceLinkApproverOwner(ctx, swSO, r.session.GetPeerId().String()); err != nil {
		return nil, err
	}

	// Require its Session to be signed out.
	cli, err := r.swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}
	return revokeCloudSpaceDevice(ctx, cloudSOAdapter{swSO}, r.swAcc.GetAccountID(), cli.ListSessions, devicePeerID)
}

// cloudSpaceRevoker is the cloud SharedObject surface revokeSpaceDevice uses.
type cloudSpaceRevoker interface {
	// PullLatestState fetches the latest remote SharedObject state.
	PullLatestState(ctx context.Context) error
	// GetHostState returns the currently held SharedObject state.
	GetHostState(ctx context.Context) (*sobject.SOState, error)
	// ReadConfigLineage returns the config chain ending at chainHash.
	ReadConfigLineage(ctx context.Context, chainHash []byte) ([]*sobject.SOConfigChange, error)
	// RemoveParticipant removes targetPeerIDStr from the SharedObject.
	RemoveParticipant(ctx context.Context, targetPeerIDStr string) (bool, error)
}

type cloudSOAdapter struct {
	// swSO is the mounted cloud SharedObject.
	swSO *provider_spacewave.SharedObject
}

// PullLatestState delegates to the underlying cloud SharedObject.
func (a cloudSOAdapter) PullLatestState(ctx context.Context) error {
	return a.swSO.PullLatestState(ctx)
}

// GetHostState returns the underlying host's state.
func (a cloudSOAdapter) GetHostState(ctx context.Context) (*sobject.SOState, error) {
	return a.swSO.GetSOHost().GetHostState(ctx)
}

// ReadConfigLineage reads the config lineage ending at chainHash.
func (a cloudSOAdapter) ReadConfigLineage(ctx context.Context, chainHash []byte) ([]*sobject.SOConfigChange, error) {
	return a.swSO.GetSOHost().ReadConfigLineage(ctx, chainHash)
}

// RemoveParticipant removes targetPeerIDStr through the cloud SharedObject.
func (a cloudSOAdapter) RemoveParticipant(ctx context.Context, targetPeerIDStr string) (bool, error) {
	return a.swSO.RemoveParticipant(ctx, targetPeerIDStr)
}

// revokeCloudSpaceDevice checks cloud session membership, pulls the Space
// config, refuses foreign participants, and removes an owned Device peer.
func revokeCloudSpaceDevice(
	ctx context.Context,
	so cloudSpaceRevoker,
	accountID string,
	listSessions func(context.Context) ([]*api.AccountSessionInfo, error),
	devicePeerID peer.ID,
) (*provider_local.RevokedDevice, error) {
	// Require its Session to be signed out.
	id := devicePeerID.String()
	sessions, err := listSessions(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list account sessions")
	}
	for _, session := range sessions {
		if session.GetPeerId() == id {
			return nil, errors.New("the Device is still signed in to this account: sign its session out, then retire the Device again")
		}
	}

	// Refuse a participant that never was a Session of this account. The mount
	// may hold an older state than the cloud, so pull before judging.
	if err := so.PullLatestState(ctx); err != nil {
		return nil, err
	}
	state, err := so.GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	participates, own := findAccountPeer(state.GetConfig(), id, accountID)
	if participates && !own {
		return nil, errors.New("the Device is not a session of this account: remove the member instead")
	}

	// Remove it from the Space.
	if participates {
		if _, err := so.RemoveParticipant(ctx, id); err != nil {
			return nil, err
		}
		return &provider_local.RevokedDevice{PeerIDs: []string{id}, Approved: true}, nil
	}

	// Signing out may have removed it already. The lineage shows whose it was.
	lineage, err := so.ReadConfigLineage(ctx, state.GetConfig().GetConfigChainHash())
	if err != nil {
		return nil, errors.Wrap(err, "read config lineage")
	}
	approved := slices.ContainsFunc(lineage, func(change *sobject.SOConfigChange) bool {
		_, own := findAccountPeer(change.GetConfig(), id, accountID)
		return own
	})
	return &provider_local.RevokedDevice{PeerIDs: []string{id}, Approved: approved}, nil
}

// findAccountPeer reports whether peerID participates in cfg, and whether it
// does so for the account accountID.
func findAccountPeer(cfg *sobject.SharedObjectConfig, peerID, accountID string) (participates, own bool) {
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == peerID {
			return true, accountID != "" && p.GetEntityId() == accountID
		}
	}
	return false, false
}
