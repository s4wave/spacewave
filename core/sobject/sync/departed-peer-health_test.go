//go:build !goscript

package sobject_sync

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// TestSOSyncPrunesDepartedPeerFromHealth verifies that when a participant is
// removed from the held config, both an already-disconnected peer entry and an
// active stream ending with access denied are pruned from SharedObjectHealth
// instead of leaving a stale disconnected error row.
func TestSOSyncPrunesDepartedPeerFromHealth(t *testing.T) {
	// Build a two-participant state (owner and departing member) with a live
	// health container wrapped in WithPeerState(HealthObserver(...)).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const soID = "departed-peer-health"
	ownerKey, departedKey := mustKeyPair(t), mustKeyPair(t)
	ownerID, err := peer.IDFromPrivateKey(ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	departedID, err := peer.IDFromPrivateKey(departedKey)
	if err != nil {
		t.Fatal(err)
	}
	initial := authenticationState(t, soID, ownerKey, departedKey)

	healthCtr := ccontainer.NewCContainer[*sobject.SharedObjectHealth](
		sobject.NewSharedObjectReadyHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT),
	)
	swapHealth := func(fn func(*sobject.SharedObjectHealth) *sobject.SharedObjectHealth) {
		healthCtr.SwapValue(func(cur *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
			return fn(cur)
		})
	}
	observer := WithPeerState(HealthObserver(swapHealth), func(peer.ID, []byte) {})

	// Seed a disconnected error entry, denial, and recovery marker for the
	// departing peer, then start watchParticipants on the owner host.
	observer.PeerConnection(departedID, false, errors.New("stale disconnect"))
	observer.PeerAdmission(departedID, false)
	observer.PeerRecovery(departedID, true)
	host, _ := newMemHost(soID, initial)
	syncer := NewSOSync(gateLogger(), nil, nil, soID, ownerID, ownerKey, host, observer)

	watchCtx, watchCancel := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		syncer.watchParticipants(watchCtx, observer.(ParticipantObserver))
	}()
	defer func() {
		watchCancel()
		<-watchDone
	}()

	// Commit a config that removes the departed peer from the Space.
	if _, err := sobject.RemoveSOParticipants(ctx, host, []string{departedID.String()}, ownerKey, nil); err != nil {
		t.Fatalf("remove participant: %v", err)
	}

	// Wait reactively for the health container to prune the departed peer.
	var prev *sobject.SharedObjectHealth
	for {
		cur, err := healthCtr.WaitValueChange(ctx, prev, nil)
		if err != nil {
			t.Fatalf("wait for pruned health: %v", err)
		}
		if len(cur.GetSyncPeers()) == 0 && len(cur.GetSyncDeniedPeerIds()) == 0 && len(cur.GetSyncRecoveryPeerIds()) == 0 {
			break
		}
		prev = cur
	}

	// Simulate an active stream ending after the removal committed: pruneDepartedPeer
	// must prune the peer and suppress PeerConnection(false, ErrAccessDenied).
	observer.PeerConnection(departedID, true, nil)
	if !syncer.pruneDepartedPeer(ctx, departedID) {
		t.Fatal("pruneDepartedPeer returned false for a removed participant")
	}
	if peers := healthCtr.GetValue().GetSyncPeers(); len(peers) != 0 {
		t.Fatalf("SyncPeers after departed stream end = %v, want empty", peers)
	}

	// After ClearContext, pruneDepartedPeer with a canceled parent context
	// must return false promptly without blocking.
	host.ClearContext()
	canceledCtx, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if syncer.pruneDepartedPeer(canceledCtx, departedID) {
		t.Fatal("pruneDepartedPeer returned true on a cleared host with canceled context")
	}
}

// TestSOSyncKeepsRemotePeerWhenLocalRevoked verifies that revoking the local
// participant does not prune a remote participant that still holds a readable
// role in the held config.
func TestSOSyncKeepsRemotePeerWhenLocalRevoked(t *testing.T) {
	// Build a two-participant state from the perspective of the soon-to-be-revoked
	// member, with the owner recorded in SyncPeers and SyncDeniedPeerIds.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const soID = "local-revoked-keeps-remote"
	ownerKey, memberKey := mustKeyPair(t), mustKeyPair(t)
	ownerID, err := peer.IDFromPrivateKey(ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := peer.IDFromPrivateKey(memberKey)
	if err != nil {
		t.Fatal(err)
	}
	initial := authenticationState(t, soID, ownerKey, memberKey)

	healthCtr := ccontainer.NewCContainer[*sobject.SharedObjectHealth](
		sobject.NewSharedObjectReadyHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT),
	)
	swapHealth := func(fn func(*sobject.SharedObjectHealth) *sobject.SharedObjectHealth) {
		healthCtr.SwapValue(func(cur *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
			return fn(cur)
		})
	}
	observer := WithPeerState(HealthObserver(swapHealth), func(peer.ID, []byte) {})
	observer.PeerConnection(ownerID, false, ErrAccessDenied)
	observer.PeerAdmission(ownerID, false)

	// Commit a config that removes the local member while keeping the owner.
	host, _ := newMemHost(soID, initial)
	syncer := NewSOSync(gateLogger(), nil, nil, soID, memberID, memberKey, host, observer)
	if _, err := sobject.RemoveSOParticipants(ctx, host, []string{memberID.String()}, ownerKey, nil); err != nil {
		t.Fatalf("remove local member: %v", err)
	}

	// pruneDepartedPeer must keep the still-readable owner entry intact.
	if syncer.pruneDepartedPeer(ctx, ownerID) {
		t.Fatal("pruneDepartedPeer pruned a remote peer that is still a readable participant")
	}
	h := healthCtr.GetValue()
	if len(h.GetSyncPeers()) != 1 || h.GetSyncPeers()[0].GetPeerId() != ownerID.String() {
		t.Fatalf("SyncPeers = %v, want [%s]", h.GetSyncPeers(), ownerID)
	}
	if len(h.GetSyncDeniedPeerIds()) != 1 || h.GetSyncDeniedPeerIds()[0] != ownerID.String() {
		t.Fatalf("SyncDeniedPeerIds = %v, want [%s]", h.GetSyncDeniedPeerIds(), ownerID)
	}
}
