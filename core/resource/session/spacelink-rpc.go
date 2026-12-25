package resource_session

import (
	"context"
	"time"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// PreviewSpaceLink verifies a signed SpaceLink ticket for trusted UI display
// without consuming its nonce, on either a local or cloud session.
func (r *SessionResource) PreviewSpaceLink(
	ctx context.Context,
	req *s4wave_provider_spacewave.PreviewSpaceLinkRequest,
) (*s4wave_provider_spacewave.PreviewSpaceLinkResponse, error) {
	if localAcc, ok := r.session.GetProviderAccount().(*provider_local.ProviderAccount); ok && localAcc != nil {
		return r.previewLocalSpaceLink(ctx, localAcc, req)
	}
	if r.swRes != nil {
		return r.swRes.previewSpaceLink(ctx, req)
	}
	return nil, errors.New("session provider does not support SpaceLink preview")
}

// ApproveSpaceLink verifies a signed SpaceLink Device ticket for a target
// Space and returns the completion payload for either a local or cloud session.
func (r *SessionResource) ApproveSpaceLink(
	ctx context.Context,
	req *s4wave_session.ApproveSpaceLinkRequest,
) (*s4wave_session.ApproveSpaceLinkResponse, error) {
	// Approve through the local provider when backed by a local account.
	if localAcc, ok := r.session.GetProviderAccount().(*provider_local.ProviderAccount); ok && localAcc != nil {
		return r.approveLocalSpaceLink(ctx, localAcc, req)
	}

	// Approve through the Spacewave Cloud provider when backed by a cloud account.
	if r.swRes != nil {
		// Refuse a retired Device before the ticket is spent.
		verified, err := verifySpaceLinkTicketData(req.GetTicket(), time.Now())
		if err != nil {
			return nil, err
		}
		if err := requireDeviceNotRetired(ctx, r, req.GetResourceId(), verified.agentPeerID); err != nil {
			return nil, err
		}

		// Register the Device and grant its access.
		resp, err := r.swRes.approveSpaceLink(ctx, &s4wave_provider_spacewave.ApproveSpaceLinkRequest{
			Ticket:     req.GetTicket(),
			ResourceId: []byte(req.GetResourceId()),
		})
		if err != nil {
			return nil, err
		}
		return &s4wave_session.ApproveSpaceLinkResponse{
			CloudCompletion: resp.GetCompletion(),
			DeviceObjectKey: resp.GetDeviceObjectKey(),
			CompletionMode:  resp.GetCompletionMode(),
		}, nil
	}
	return nil, errors.New("session provider does not support SpaceLink approval")
}
