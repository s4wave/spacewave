package resource_session

import (
	"context"

	"github.com/pkg/errors"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// PreviewSpaceLink verifies a signed SpaceLink ticket for trusted UI display
// without consuming its nonce, on either a local or cloud session.
func (r *SessionResource) PreviewSpaceLink(
	ctx context.Context,
	req *s4wave_provider_spacewave.PreviewSpaceLinkRequest,
) (*s4wave_provider_spacewave.PreviewSpaceLinkResponse, error) {
	if r.localRes != nil {
		return r.localRes.PreviewSpaceLink(ctx, req)
	}
	if r.swRes != nil {
		return r.swRes.PreviewSpaceLink(ctx, req)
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
	if r.localRes != nil {
		resp, err := r.localRes.ApproveSpaceLink(ctx, &s4wave_session.ApproveLocalSpaceLinkRequest{
			Ticket:     req.GetTicket(),
			ResourceId: req.GetResourceId(),
		})
		if err != nil {
			return nil, err
		}
		return &s4wave_session.ApproveSpaceLinkResponse{
			LocalCompletion: resp.GetCompletion(),
			DeviceObjectKey: resp.GetDeviceObjectKey(),
			CompletionMode:  s4wave_provider_spacewave.SpaceLinkCompletionMode_SpaceLinkCompletionMode_CLI,
		}, nil
	}

	// Approve through the Spacewave Cloud provider when backed by a cloud account.
	if r.swRes != nil {
		resp, err := r.swRes.ApproveSpaceLink(ctx, &s4wave_provider_spacewave.ApproveSpaceLinkRequest{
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
