package provider_local

import (
	"context"
	"slices"

	"github.com/s4wave/spacewave/core/provider/local/peersync"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/peer"
)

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
	return slices.ContainsFunc(a.peerSync.Peers(), func(id peer.ID) bool { return id.String() == remote })
}

// ForgetP2PPeers drops the peers a retains across P2P sync restarts, as a
// process restart does, so the next retention starts from what a fresh
// account derives.
func (a *ProviderAccount) ForgetP2PPeers() {
	for _, id := range a.peerSync.Peers() {
		a.peerSync.DropPeer(id)
	}
}

// P2PSourceNotNeeded reports whether a's peer block source reads as not
// needed, so a miss in every other source is final.
func (a *ProviderAccount) P2PSourceNotNeeded() bool {
	return a.peerSync.Status() == peersync.StatusNotNeeded
}

// WaitP2PSourceNotNeeded waits until a's peer block source reads as not
// needed, which completes the session mount's initial auto-start check on an
// account with no paired Devices, other Sessions, or shared Spaces.
func (a *ProviderAccount) WaitP2PSourceNotNeeded(ctx context.Context) error {
	return a.peerSync.WaitNotNeeded(ctx)
}

// ReplaceSessionTransport starts a second transport for the session in place
// of the running one, through the replace on mismatch path pairing uses. The
// signing prefix differs from the mount's, so the configurations mismatch; with
// no signaling URL the prefix is never used.
func (a *ProviderAccount) ReplaceSessionTransport(ctx context.Context, sessionPriv crypto.PrivKey) error {
	_, err := a.ensureSessionTransport(ctx, ctx, sessionPriv, signalingEndpoint{signingEnvPrefix: "test-replacement"}, transport_slot.PolicyMatch)
	return err
}
