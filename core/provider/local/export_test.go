package provider_local

import (
	"context"

	"github.com/s4wave/spacewave/core/transport"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
)

// StartP2PSync starts P2P sync with a generation owned by ctx, so the
// generation retires when ctx ends, as it does in production when the account
// lifecycle ends.
func (a *ProviderAccount) StartP2PSync(ctx context.Context, sessionTransport *transport.SessionTransport) error {
	return a.startP2PSync(ctx, ctx, sessionTransport)
}

// GetRendezvousSet returns the rendezvous token set the session transport
// matches against.
func (a *ProviderAccount) GetRendezvousSet() *rendezvous.Set {
	return a.rendezvous.Set()
}

// DropRendezvous removes so's rendezvous token.
func (a *ProviderAccount) DropRendezvous(so *SharedObject) {
	a.rendezvous.Remove(so.GetSharedObjectID(), so)
}

// WatchRendezvous watches so as a mount does that registered the token of
// lastEpoch, until ctx ends.
func (a *ProviderAccount) WatchRendezvous(ctx context.Context, so *SharedObject, lastEpoch uint64) {
	a.watchMountedRendezvous(ctx, so.GetSharedObjectID(), so, lastEpoch, true)
}

// RetainsP2PPeer reports whether a keeps a link to the peer remote across P2P
// sync restarts.
func (a *ProviderAccount) RetainsP2PPeer(remote string) bool {
	var retained bool
	a.p2pSyncBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, retained = a.p2pPeerIDs[remote]
	})
	return retained
}

// ForgetP2PPeers drops the peers a retains across P2P sync restarts, as a
// process restart does, so the next retention starts from what a fresh
// account derives. Links already held on the running generation stay.
func (a *ProviderAccount) ForgetP2PPeers() {
	a.p2pSyncBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.p2pPeerIDs = nil
	})
}

// P2PSourceNotNeeded reports whether a's peer block source reads as not
// needed, so a miss in every other source is final.
func (a *ProviderAccount) P2PSourceNotNeeded() bool {
	return a.p2pSourceStatus() == p2pSourceNotNeeded
}

// WaitP2PSourceNotNeeded waits until a's peer block source reads as not
// needed, which completes the session mount's initial auto-start check on an
// account with no paired Devices, other Sessions, or shared Spaces.
func (a *ProviderAccount) WaitP2PSourceNotNeeded(ctx context.Context) error {
	for {
		// Check the flag and capture the next wake under one lock hold.
		var wait <-chan struct{}
		var notNeeded bool
		a.p2pSyncBcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			wait, notNeeded = getWait(), a.p2pNotNeeded.Load()
		})
		if notNeeded {
			return nil
		}

		// Wait for the next broadcast or context cancellation.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// ReplaceSessionTransport starts a second transport for the session in place
// of the running one, through the replace on mismatch path pairing uses. The
// signing prefix differs from the mount's, so the configurations mismatch; with
// no signaling URL the prefix is never used.
func (a *ProviderAccount) ReplaceSessionTransport(ctx context.Context, sessionPriv crypto.PrivKey) error {
	_, err := a.ensureSessionTransport(ctx, ctx, sessionPriv, signalingEndpoint{signingEnvPrefix: "test-replacement"}, transport_slot.PolicyMatch)
	return err
}
