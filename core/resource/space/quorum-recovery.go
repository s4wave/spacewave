package resource_space

import (
	"context"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// WatchQuorumHealth streams quorum reachability and Shamir recovery envelope
// status whenever the SharedObject config or sync peer health changes.
func (r *SpaceResource) WatchQuorumHealth(
	req *s4wave_space.WatchQuorumHealthRequest,
	strm s4wave_space.SRPCSpaceResourceService_WatchQuorumHealthStream,
) error {
	// Only a shared object that exposes an SOHost reports quorum health.
	ctx := strm.Context()
	inviteHost, ok := r.space.GetSharedObject().(sobject.InviteHost)
	if !ok {
		return strm.Send(&s4wave_space.QuorumHealthState{
			Control:            s4wave_space.SpaceControl_SpaceControl_OWNER,
			QuorumUp:           true,
			LocalWritesEnabled: true,
		})
	}

	// Watch the SharedObject state container.
	soHost := inviteHost.GetSOHost()
	soStateCtr, relSoStateCtr, err := soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		return err
	}
	defer relSoStateCtr()

	// Wait for the initial SharedObject state before watching updates.
	soState, err := soStateCtr.WaitValue(ctx, nil)
	if err != nil {
		return err
	}

	// Fold state and health updates into one broadcast so each emission reads
	// a consistent snapshot without polling.
	var (
		bcast     broadcast.Broadcast
		curState  = soState
		curHealth *sobject.SharedObjectHealth
		bridgeErr error
	)
	bridgeCtx, cancelBridges := context.WithCancel(ctx)
	defer cancelBridges()

	// Bridge SharedObject state updates into the shared broadcast.
	go func() {
		curr := soState
		for {
			next, werr := soStateCtr.WaitValueChange(bridgeCtx, curr, nil)
			if werr != nil {
				bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
					if bridgeErr == nil && bridgeCtx.Err() == nil {
						bridgeErr = werr
					}
					signal()
				})
				return
			}
			curr = next
			bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
				curState = curr
				signal()
			})
		}
	}()

	// Bridge SharedObject health updates into the shared broadcast when available.
	if ha, ok := r.space.GetSharedObject().(sobject.SharedObjectHealthAccessor); ok {
		healthCtr, relHealth, herr := ha.AccessSharedObjectHealth(ctx, nil)
		if herr != nil {
			return herr
		}
		defer relHealth()
		curHealth = healthCtr.GetValue()
		go func() {
			curr := curHealth
			for {
				next, werr := healthCtr.WaitValueChange(bridgeCtx, curr, nil)
				if werr != nil {
					bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
						if bridgeErr == nil && bridgeCtx.Err() == nil {
							bridgeErr = werr
						}
						signal()
					})
					return
				}
				curr = next
				bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
					curHealth = curr
					signal()
				})
			}
		}()
	}

	// Stream each changed quorum health snapshot.
	selfPeerID := r.space.GetSharedObject().GetPeerID().String()
	var lastSent *s4wave_space.QuorumHealthState
	for {
		var (
			snap   *s4wave_space.QuorumHealthState
			waitCh <-chan struct{}
			errOut error
		)
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			errOut = bridgeErr
			snap = quorumHealthToProto(sobject.EvaluateQuorumHealth(curState, curHealth, selfPeerID))
			waitCh = getWaitCh()
		})
		if errOut != nil {
			return errOut
		}
		if lastSent == nil || !lastSent.EqualVT(snap) {
			if err := strm.Send(snap); err != nil {
				return err
			}
			lastSent = snap
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// ExecuteQuorumRecovery unlocks the Space's Shamir recovery envelope in Go
// using the supplied threshold share codes and restores control/roster authority.
func (r *SpaceResource) ExecuteQuorumRecovery(
	ctx context.Context,
	req *s4wave_space.ExecuteQuorumRecoveryRequest,
) (*s4wave_space.ExecuteQuorumRecoveryResponse, error) {
	// Require a SharedObject host capable of executing quorum recovery.
	host, ok := r.space.GetSharedObject().(sobject.QuorumRecoveryHost)
	if !ok {
		return nil, errors.New("this Space does not support quorum recovery")
	}

	// Default target control to OWNER unless GROUP is explicitly requested.
	targetControl := sobject.SOControl_SO_CONTROL_OWNER
	if req.GetTargetControl() == s4wave_space.SpaceControl_SpaceControl_GROUP {
		targetControl = sobject.SOControl_SO_CONTROL_GROUP
	}

	// Execute cryptographic unlock and config-chain commit in Go.
	res, err := host.ExecuteQuorumRecovery(ctx, req.GetShares(), req.GetRemovePeerIds(), targetControl)
	if err != nil {
		return nil, err
	}
	return &s4wave_space.ExecuteQuorumRecoveryResponse{
		Recovered:        res.Recovered,
		SharesAvailable:  res.SharesAvailable,
		SharesNeeded:     res.SharesNeeded,
		ConfigChainSeqno: res.ConfigChainSeqno,
	}, nil
}

// CreateRecoveryShares makes new recovery shares for the owner to save, storing
// nothing.
func (r *SpaceResource) CreateRecoveryShares(
	ctx context.Context,
	req *s4wave_space.CreateRecoverySharesRequest,
) (*s4wave_space.CreateRecoverySharesResponse, error) {
	// Require a SharedObject host that supports recovery.
	host, ok := r.space.GetSharedObject().(sobject.QuorumRecoveryHost)
	if !ok {
		return nil, errors.New("this Space does not support recovery shares")
	}

	// Make the shares.
	env, shares, err := host.CreateRecoveryShares(ctx)
	if err != nil {
		return nil, err
	}
	return &s4wave_space.CreateRecoverySharesResponse{
		Envelope:     env,
		Shares:       shares,
		SharesNeeded: env.GetThreshold() + 1,
	}, nil
}

// ConfirmRecoveryShares puts the envelope in use once the shares prove that the
// owner saved them, or agrees to it under group control.
func (r *SpaceResource) ConfirmRecoveryShares(
	ctx context.Context,
	req *s4wave_space.ConfirmRecoverySharesRequest,
) (*s4wave_space.ConfirmRecoverySharesResponse, error) {
	// Require a SharedObject host that supports recovery.
	host, ok := r.space.GetSharedObject().(sobject.QuorumRecoveryHost)
	if !ok {
		return nil, errors.New("this Space does not support recovery shares")
	}

	// Confirm the shares, or agree to them under group control.
	accepted, err := host.ConfirmRecoveryShares(ctx, req.GetEnvelope(), req.GetShares())
	if errors.Is(err, sobject.ErrAwaitingGroup) {
		return &s4wave_space.ConfirmRecoverySharesResponse{Accepted: true, AwaitingGroup: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s4wave_space.ConfirmRecoverySharesResponse{Accepted: accepted}, nil
}

// quorumHealthToProto converts a sobject.QuorumHealthSnapshot to its RPC message.
func quorumHealthToProto(snap *sobject.QuorumHealthSnapshot) *s4wave_space.QuorumHealthState {
	control := s4wave_space.SpaceControl_SpaceControl_OWNER
	if snap.Control == sobject.SOControl_SO_CONTROL_GROUP {
		control = s4wave_space.SpaceControl_SpaceControl_GROUP
	}
	return &s4wave_space.QuorumHealthState{
		Control:                 control,
		QuorumUp:                snap.QuorumUp,
		Degraded:                snap.Degraded,
		LocalWritesEnabled:      snap.LocalWritesEnabled,
		TotalWeight:             snap.TotalWeight,
		QuorumWeight:            snap.QuorumWeight,
		ReachableWeight:         snap.ReachableWeight,
		HasRecoveryEnvelope:     snap.HasRecoveryEnvelope,
		RecoveryEnvelopeId:      snap.RecoveryEnvelopeID,
		SharesNeeded:            snap.SharesNeeded,
		TotalShares:             snap.TotalShares,
		UnreachableVoterPeerIds: snap.UnreachableVoterPeerIDs,
		RecoverySharesHandedOut: snap.SharesHandedOut,
	}
}
