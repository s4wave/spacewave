package provider_local

import (
	"context"

	"github.com/s4wave/spacewave/net/peer"
)

// GetMountedSessionPeerID returns the peer ID of a mounted local session.
func (a *ProviderAccount) GetMountedSessionPeerID(ctx context.Context) peer.ID {
	entries := a.sessions.GetKeysWithData()
	for _, entry := range entries {
		prom, _ := entry.Data.sessionProm.GetPromise()
		if prom == nil {
			continue
		}
		sess, err := prom.Await(ctx)
		if err != nil || sess == nil {
			continue
		}
		return sess.GetPeerId()
	}
	return ""
}

// ownSessionPeers returns the peer IDs of the Sessions whose keys this device
// holds for the account: each mounted Session, and the one its transport runs
// as. A Session that is not mounted is left out.
func (a *ProviderAccount) ownSessionPeers(ctx context.Context) []peer.ID {
	// Start with the Session the transport runs as.
	var ids []peer.ID
	if st := a.GetSessionTransport(); st != nil {
		ids = append(ids, st.GetPeerID())
	}

	// Add each mounted Session. A tracker publishes a promise only once its
	// Session is ready or failed, so none of these waits.
	for _, entry := range a.sessions.GetKeysWithData() {
		prom, _ := entry.Data.sessionProm.GetPromise()
		if prom == nil {
			continue
		}
		if sess, err := prom.Await(ctx); err == nil && sess != nil {
			ids = append(ids, sess.GetPeerId())
		}
	}
	return ids
}

// broadcastSessionReady wakes the waiters of getSessionReadyWait.
func (a *ProviderAccount) broadcastSessionReady() {
	a.sessionReady.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// getSessionReadyWait returns a channel closed when the next Session joins
// those ownSessionPeers lists.
func (a *ProviderAccount) getSessionReadyWait() <-chan struct{} {
	var wait <-chan struct{}
	a.sessionReady.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		wait = getWaitCh()
	})
	return wait
}
