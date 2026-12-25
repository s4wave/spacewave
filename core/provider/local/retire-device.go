package provider_local

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// RevokedDevice names the peers of a Device that lost its access to a Space.
type RevokedDevice struct {
	// PeerIDs lists the session peer and every storage peer known for it.
	PeerIDs []string
	// Approved is true when the account settings hold the Device, so its peers
	// are proven to be the ones the owner approved.
	Approved bool
}

// RevokeSpaceDevice removes a Device this account approved from the Space
// sharedObjectID, which the account must own. It succeeds only when no peer of
// the Device can still reach the Space, and can be repeated. The Device keeps
// its access to other Spaces, which UnlinkDevice removes, and to the Space's
// Secrets, which are shared objects of their own.
//
// The caller usually learns sessionPeerID from a World record that any writer
// can edit, so the peer proves nothing. Invariants:
//   - A session is removed only when the account settings, which the owner alone
//     writes, hold it as an approved Device. A signed-in Session of the account
//     is refused: the owner signs it out first.
//   - Of a session they no longer hold, only the storage peer it left behind is
//     removed, once the session itself is gone and no other session uses that
//     storage peer.
//   - A peer that may belong to the Device, but is not proven to, is never
//     removed. It fails the call.
func (a *ProviderAccount) RevokeSpaceDevice(ctx context.Context, sharedObjectID string, sessionPeerID peer.ID) (*RevokedDevice, error) {
	// Hold off redemptions and other revokes until the Device is gone.
	releaseAuth, err := a.replicaAuth.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseAuth()

	// Mount the Space and require this account to own it.
	so, relSO, err := a.mountListedSharedObject(ctx, sharedObjectID)
	if err != nil {
		return nil, err
	}
	if so == nil {
		return nil, sobject.ErrSharedObjectNotFound
	}
	defer relSO()
	state, err := so.soHost.GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	if !sobject.IsOwner(state.GetConfig().GetParticipantRole(so.GetPeerID().String())) {
		return nil, errors.New("only the account that owns the Space can revoke a Device")
	}

	// Leave a signed-in Session of the account alone.
	id := sessionPeerID.String()
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return nil, err
	}
	member := settings.FindAccountSession(id)
	if member != nil && !member.GetRevoked() {
		return nil, errors.New("the Device is a signed-in session of this account: sign it out, then retire the Device again")
	}

	// Require the owner's approval of a session that participates.
	recorded := recordedStoragePeers(settings)
	device, err := so.soHost.ReadDevicePeers(ctx, state, id, recorded)
	if err != nil {
		return nil, err
	}
	approved := member != nil || findPairedDevice(settings, id) != nil
	if !approved && device.Session {
		return nil, errors.Wrap(ErrDeviceNotLinked, id)
	}

	// Remove the Device. Signing out a Session of the account removed its peers.
	revoked := &RevokedDevice{PeerIDs: append([]string{id}, device.StorageIDs...), Approved: approved}
	if member == nil {
		if err := a.revokeSOPeers(ctx, so, id, []string{id}, recorded); err != nil {
			return nil, err
		}
	}

	// Refuse to call the Device gone while a peer of it participates.
	if state, err = so.soHost.GetHostState(ctx); err != nil {
		return nil, err
	}
	if device, err = so.soHost.ReadDevicePeers(ctx, state, id, recorded); err != nil {
		return nil, err
	}
	if err := requireDeviceGone(state.GetConfig(), settings, id, device); err != nil {
		return nil, err
	}
	return revoked, nil
}

// requireDeviceGone returns an error naming the participants of cfg that belong
// to the Device of sessionPeerID, or that may because nothing says whose they
// are.
func requireDeviceGone(
	cfg *sobject.SharedObjectConfig,
	settings *account_settings.AccountSettings,
	sessionPeerID string,
	device *sobject.DevicePeers,
) error {
	// Name the peers known to belong to the Device.
	left := slices.Concat(device.Storage, device.Siblings)
	if device.Session {
		left = append(left, sessionPeerID)
	}
	if len(left) != 0 {
		return errors.Errorf(
			"these peers of the Device still have access to the Space: revoke their sessions, then retire the Device again (%s)",
			strings.Join(left, ", "),
		)
	}

	// Collect the peers the account settings account for.
	known := make(map[string]struct{})
	for _, session := range settings.GetSessions() {
		known[session.GetPeerId()] = struct{}{}
		known[session.GetStoragePeerId()] = struct{}{}
	}
	for _, paired := range settings.GetPairedDevices() {
		known[paired.GetPeerId()] = struct{}{}
		for _, id := range paired.GetStoragePeerIds() {
			known[id] = struct{}{}
		}
	}

	// Count the members that share each storage peer.
	sharing := make(map[string]int)
	for _, p := range cfg.GetParticipants() {
		sharing[p.GetAccountClaim().GetStoragePeerId()]++
	}

	// Name the members that nothing identifies. A storage peer without a session
	// is one: a Device approved again from new storage left it unrecorded, or
	// its session was removed. A member without a claim is one only if the
	// Device's own storage peer was never recorded.
	var unknown []string
	for _, p := range cfg.GetParticipants() {
		id, storageID := p.GetPeerId(), p.GetAccountClaim().GetStoragePeerId()
		if _, ok := known[id]; ok || sobject.IsOwner(p.GetRole()) || p.GetEntityId() != "" {
			continue
		}
		if storageID == "" && device.Unbound || storageID == id && sharing[id] == 1 {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) != 0 {
		return errors.Errorf(
			"the Space does not record whether these peers write for this Device: remove the members they belong to, then retire the Device again (%s)",
			strings.Join(unknown, ", "),
		)
	}
	return nil
}
