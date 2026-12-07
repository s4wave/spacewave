package provider_spacewave

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// authorizeAccountSession admits a remote peer listed among the account's live
// cloud sessions. Revoked sessions leave that list. The account state is
// cached. The cloud's account_changed push refreshes the account state.
func (a *ProviderAccount) authorizeAccountSession(ctx context.Context, remotePeer peer.ID) error {
	// Read the account's session list.
	state, err := a.GetAccountState(ctx)
	if err != nil {
		return err
	}

	// Admit the peer when it is listed.
	remote := remotePeer.String()
	for _, session := range state.GetSessions() {
		if session.GetPeerId() == remote {
			return nil
		}
	}
	return errors.New("peer is not an active session of this account")
}

// watchAccountSessions calls changed whenever the cached list of the
// account's cloud sessions changes.
func (a *ProviderAccount) watchAccountSessions(ctx context.Context, changed func()) error {
	var last []*api.AccountSessionInfo
	for {
		// Read the cached session list and the channel for its next
		// change.
		var sessions []*api.AccountSessionInfo
		var waitCh <-chan struct{}
		a.accountBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			sessions = a.state.sessions
			waitCh = getWaitCh()
		})

		// Report a change in the listed session peers.
		if !slices.EqualFunc(last, sessions, func(x, y *api.AccountSessionInfo) bool {
			return x.GetPeerId() == y.GetPeerId()
		}) {
			last = sessions
			changed()
		}

		// Wait for the next account state change.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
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
