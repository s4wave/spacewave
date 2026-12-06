package sobject

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/peer"
)

// TestTwoPeerDeviceLossAndShamirQuorumRecovery proves the full two-peer
// device-loss and Shamir envelope recovery lifecycle without cloud involvement:
//  1. Space creation binds a default 2-of-3 Shamir recovery envelope in config.
//  2. Two peers enter group control (weight 1 each, quorum 2).
//  3. Peer B is permanently lost; quorum degrades while local data writes commit.
//  4. Applying 1 share reports insufficient shares; applying 2 shares recovers
//     control, removes Peer B, and restores roster rotation and checkpointing.
func TestTwoPeerDeviceLossAndShamirQuorumRecovery(t *testing.T) {
	ctx := t.Context()
	peers := createMockPeers(t, 3)
	privA, err := peers[0].GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	privB, err := peers[1].GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	peerA := peers[0].GetPeerID().String()
	peerB := peers[1].GetPeerID().String()
	peerC := peers[2].GetPeerID().String()

	// Create the Space with a default 2-of-3 Shamir recovery envelope.
	state, genesis, shares, err := BuildGenesisSOStateWithRecovery(nil, testStepFactorySet(), mockSharedObjectID, privA, []byte("initial-space"))
	if err != nil {
		t.Fatalf("BuildGenesisSOStateWithRecovery: %v", err)
	}
	if len(shares) != int(DefaultQuorumRecoveryTotalShares) {
		t.Fatalf("got %d shares, want %d", len(shares), DefaultQuorumRecoveryTotalShares)
	}
	if state.GetConfig().GetQuorumRecovery().GetRecoveryPeerId() == "" {
		t.Fatal("expected recovery_peer_id in genesis config")
	}

	// Host the Space on Peer A and add Peer B as a second writing participant.
	hostA := newGroupHost(ctx, state)
	hostA.changes = []*SOConfigChange{genesis}
	addNext := state.GetConfig().CloneVT()
	addNext.Participants = append(addNext.Participants, &SOParticipantConfig{
		PeerId: peerB,
		Role:   SOParticipantRole_SOParticipantRole_WRITER,
	})
	if err := ChangeSOConfig(ctx, hostA.host, state, addNext, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, privA, nil, nil); err != nil {
		t.Fatalf("add peerB: %v", err)
	}

	// Hand control to the group: both peers get weight 1 (total 2, quorum 2).
	if err := SetSOControl(ctx, hostA.host, SOControl_SO_CONTROL_GROUP, privA); err != nil {
		t.Fatalf("SetSOControl(GROUP): %v", err)
	}

	// With Peer B connected, quorum is healthy.
	now := time.Now()
	healthConnected := NewSharedObjectReadyHealth(SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT).
		WithSyncPeerConnection(peerB, true, nil, now)
	qHealthy := EvaluateQuorumHealth(hostA.ctr.GetValue(), healthConnected, peerA)
	if !qHealthy.QuorumUp || qHealthy.Degraded || qHealthy.TotalWeight != 2 || qHealthy.QuorumWeight != 2 {
		t.Fatalf("unexpected healthy quorum snapshot: %+v", qHealthy)
	}

	// Permanently lose Peer B (disconnected and never returns).
	healthDegraded := healthConnected.WithSyncPeerConnection(peerB, false, context.DeadlineExceeded, now.Add(time.Second))
	qDegraded := EvaluateQuorumHealth(hostA.ctr.GetValue(), healthDegraded, peerA)
	if qDegraded.QuorumUp || !qDegraded.Degraded || !qDegraded.LocalWritesEnabled {
		t.Fatalf("expected degraded quorum with local writes enabled, got %+v", qDegraded)
	}
	if !slices.Equal(qDegraded.UnreachableVoterPeerIDs, []string{peerB}) {
		t.Fatalf("unreachable voters = %v, want [%s]", qDegraded.UnreachableVoterPeerIDs, peerB)
	}

	// Local data writes still commit while quorum is degraded.
	localOp, err := BuildSOOperation(mockSharedObjectID, privA, []byte("offline-note"), &SOOperationLink{
		ConfigHash: hostA.ctr.GetValue().GetConfig().GetConfigChainHash(),
		Nonce:      1,
	}, "01arz3ndektsv4rrffq69g5fav")
	if err != nil {
		t.Fatalf("BuildSOOperation: %v", err)
	}
	if err := hostA.host.UpdateSOState(ctx, func(s *SOState) error {
		s.Ops = append(s.Ops, localOp)
		return nil
	}); err != nil {
		t.Fatalf("commit local data write while degraded: %v", err)
	}
	if len(hostA.ctr.GetValue().GetOps()) != 1 {
		t.Fatalf("expected 1 committed local op while degraded, got %d", len(hostA.ctr.GetValue().GetOps()))
	}

	// Group control cannot return to owner control alone without Peer B.
	if err := SetSOControl(ctx, hostA.host, SOControl_SO_CONTROL_OWNER, privA); err != ErrAwaitingGroup {
		t.Fatalf("SetSOControl(OWNER) while degraded = %v, want ErrAwaitingGroup", err)
	}

	// 1 share is insufficient for a 2-of-3 Shamir recovery envelope.
	partialRes, err := RecoverSOQuorum(ctx, hostA.host, shares[:1], []string{peerB}, SOControl_SO_CONTROL_OWNER)
	if err != nil {
		t.Fatalf("RecoverSOQuorum(1 share): %v", err)
	}
	if partialRes.Recovered || partialRes.SharesAvailable != 1 || partialRes.SharesNeeded != 2 {
		t.Fatalf("unexpected partial recovery result: %+v", partialRes)
	}

	// Supplying 2 of 3 Shamir shares unlocks recovery, removes Peer B, and restores owner control.
	recRes, err := RecoverSOQuorum(ctx, hostA.host, []string{shares[0], shares[2]}, []string{peerB}, SOControl_SO_CONTROL_OWNER)
	if err != nil {
		t.Fatalf("RecoverSOQuorum(2 shares): %v", err)
	}
	if !recRes.Recovered || recRes.SharesAvailable != 2 || recRes.SharesNeeded != 2 {
		t.Fatalf("unexpected recovery result: %+v", recRes)
	}

	// Verify Peer B is removed, quorum health is restored, and sealed checkpoint is preserved.
	recoveredState := hostA.ctr.GetValue()
	qRecovered := EvaluateQuorumHealth(recoveredState, healthDegraded, peerA)
	if !qRecovered.QuorumUp || qRecovered.Degraded {
		t.Fatalf("expected recovered quorum health, got %+v", qRecovered)
	}
	if hasParticipant(recoveredState.GetConfig(), peerB) {
		t.Fatal("expected lost peerB to be removed from participants")
	}

	// Confirm roster rotation (adding Peer C) and a new checkpoint succeed after recovery.
	rotateNext := recoveredState.GetConfig().CloneVT()
	rotateNext.Participants = append(rotateNext.Participants, &SOParticipantConfig{
		PeerId: peerC,
		Role:   SOParticipantRole_SOParticipantRole_WRITER,
	})
	if err := ChangeSOConfig(ctx, hostA.host, recoveredState, rotateNext, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, privA, nil, nil); err != nil {
		t.Fatalf("roster rotation after recovery: %v", err)
	}
	rotatedCfg := hostA.ctr.GetValue().GetConfig()
	if !hasParticipant(rotatedCfg, peerC) {
		t.Fatal("expected peerC in rotated roster")
	}

	// Sign and validate a new checkpoint at height+1 after recovery.
	prevInner, err := recoveredState.GetCheckpointInner()
	if err != nil {
		t.Fatalf("GetCheckpointInner: %v", err)
	}
	newCP, err := BuildSOCheckpoint(privA, &SOCheckpointInner{
		SharedObjectId:     mockSharedObjectID,
		Height:             prevInner.GetHeight() + 1,
		PrevCheckpointHash: recoveredState.GetCheckpoint().Hash(),
		ConfigHash:         rotatedCfg.GetConfigChainHash(),
		StateData:          []byte("recovered-checkpoint"),
		ReplayVersion:      SOReplayVersion,
	})
	if err != nil {
		t.Fatalf("BuildSOCheckpoint after recovery: %v", err)
	}
	if _, signers, err := newCP.Verify(mockSharedObjectID); err != nil || !slices.Contains(signers, peerA) {
		t.Fatalf("Verify checkpoint after recovery: signers=%v err=%v", signers, err)
	}

	// Ensure a forged RECOVER_QUORUM signed by a non-recovery key (privB) is rejected.
	forged, err := BuildSOConfigChange(mockSharedObjectID, rotatedCfg, rotatedCfg, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM, privB, nil)
	if err != nil {
		t.Fatalf("BuildSOConfigChange forged: %v", err)
	}
	if _, err := VerifyConfigChange(mockSharedObjectID, rotatedCfg, forged); err == nil {
		t.Fatal("expected forged RECOVER_QUORUM to be rejected")
	}
	_ = peer.ID("")
}

func hasParticipant(cfg *SharedObjectConfig, peerID string) bool {
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == peerID {
			return true
		}
	}
	return false
}
