package peersync

import (
	"context"
	"maps"
	"sync"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// staticUDP is the UDP transport one generation dials static addresses with:
// those the listed objects carry, and the owners of invitations being joined
// before their objects are listed.
type staticUDP struct {
	// ctx is the generation's context.
	ctx context.Context
	// transport is the generation's transport.
	transport *transport.SessionTransport

	// mtx guards the fields below and serializes restarts.
	mtx sync.Mutex
	// listed holds the addresses the listed objects carry.
	listed map[peer.ID]string
	// joining holds the owner addresses joins added. A listed address for the
	// same peer takes precedence.
	joining map[peer.ID]string
	// peers is the set the running transport dials, nil when none runs.
	peers map[peer.ID]string
	// cancel stops the running transport.
	cancel context.CancelFunc
}

// dialListed makes peers the listed addresses.
func (u *staticUDP) dialListed(peers map[peer.ID]string) error {
	u.mtx.Lock()
	defer u.mtx.Unlock()
	u.listed = peers
	return u.restartLocked()
}

// dialJoining adds the address of a joined invitation's owner.
func (u *staticUDP) dialJoining(owner peer.ID, addr string) error {
	// Serialize with other restarts.
	u.mtx.Lock()
	defer u.mtx.Unlock()

	// Add the address, then dial the new set.
	if u.joining == nil {
		u.joining = make(map[peer.ID]string, 1)
	}
	u.joining[owner] = addr
	return u.restartLocked()
}

// restartLocked restarts the UDP transport when the dialed set changed. The
// caller holds mtx.
func (u *staticUDP) restartLocked() error {
	// Keep the running transport while the set is unchanged.
	peers := make(map[peer.ID]string, len(u.joining)+len(u.listed))
	maps.Copy(peers, u.joining)
	maps.Copy(peers, u.listed)
	if maps.Equal(peers, u.peers) {
		return nil
	}

	// Stop the previous transport, then dial the new set.
	if u.cancel != nil {
		u.cancel()
		u.peers, u.cancel = nil, nil
	}
	if len(peers) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(u.ctx)
	if _, err := u.transport.StartUDP(ctx, transport.UDPConfig{Peers: peers, NamedOnly: true}); err != nil {
		cancel()
		return err
	}
	u.peers, u.cancel = peers, cancel
	return nil
}

// listedAddrs returns the static address of each peer the objects in list
// carry, skipping a peer ID that does not parse.
func listedAddrs(le *logrus.Entry, list *sobject.SharedObjectList) map[peer.ID]string {
	peers := make(map[peer.ID]string)
	for _, entry := range list.GetSharedObjects() {
		for id, addr := range entry.GetUdpPeerAddrs() {
			remote, err := peer.IDB58Decode(id)
			if err != nil {
				le.WithError(err).WithField("peer-id", id).Warn("skipping listed udp peer")
				continue
			}
			peers[remote] = addr
		}
	}
	return peers
}
