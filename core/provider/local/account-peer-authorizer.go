package provider_local

import (
	"context"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// authorizeAccountSession admits a remote peer that is an active, unrevoked
// session of this account. The session transport applies it to inbound UDP
// links and to handlers that grant account authority.
func (a *ProviderAccount) authorizeAccountSession(ctx context.Context, remotePeer peer.ID) error {
	// Read the account's session list.
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}

	// Admit the peer when its session is present and not revoked.
	member := settings.FindAccountSession(remotePeer.String())
	if member == nil || member.GetRevoked() {
		return errors.New("peer is not an active session of this account")
	}
	return nil
}

// watchAccountSessions calls changed after each account settings change, since
// a change may add or revoke account sessions. It returns nil at once when the
// account has no settings.
func (a *ProviderAccount) watchAccountSessions(ctx context.Context, changed func()) error {
	// Follow the account settings.
	ref, err := a.lookupAccountSettingsRef(ctx)
	if err != nil || ref == nil {
		return err
	}
	watch, err := a.watchAccountSettings(ctx, ref)
	if err != nil {
		return err
	}
	defer watch.close()

	// Report each settings change.
	for {
		if _, err := watch.next(ctx); err != nil {
			return err
		}
		changed()
	}
}

// authorizeSpaceMember admits to a listener's links a peer that a listed
// Space lists as a participant who reads its state. The link carries no
// account authority: each request on it is checked against its object.
func (a *ProviderAccount) authorizeSpaceMember(ctx context.Context, remotePeer peer.ID) error {
	return sobject.AuthorizeListedParticipant(ctx, a.soListCtr.GetValue(), a.MountSharedObject, remotePeer)
}

// authorizeSpaceReader admits to the streams of the listed Space spaceID a
// peer its config lists as a participant who reads its state.
func (a *ProviderAccount) authorizeSpaceReader(ctx context.Context, spaceID string, remotePeer peer.ID) error {
	return sobject.AuthorizeListedReader(ctx, a.soListCtr.GetValue(), a.MountSharedObject, spaceID, remotePeer)
}

// authorizeSpaceWriter admits to write-privileged streams of the listed Space
// spaceID a peer its config lists as a writer or owner.
func (a *ProviderAccount) authorizeSpaceWriter(ctx context.Context, spaceID string, remotePeer peer.ID) error {
	return sobject.AuthorizeListedWriter(ctx, a.soListCtr.GetValue(), a.MountSharedObject, spaceID, remotePeer)
}

// watchSpaceMembers calls changed after each change of the listed Spaces or
// of their configs, since a change may add or remove a member.
func (a *ProviderAccount) watchSpaceMembers(ctx context.Context, changed func()) error {
	return sobject.WatchListedParticipants(ctx, ccontainer.ToWatchable(a.soListCtr), a.MountSharedObject, changed)
}
