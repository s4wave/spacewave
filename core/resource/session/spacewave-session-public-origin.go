package resource_session

import (
	"context"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// LinkSpacePublicOrigin links an owner-paid bucket as a public Space's pack
// origin and starts copying its existing packs there.
func (r *SpacewaveSessionResource) LinkSpacePublicOrigin(
	ctx context.Context,
	req *s4wave_provider_spacewave.LinkSpacePublicOriginRequest,
) (*s4wave_provider_spacewave.LinkSpacePublicOriginResponse, error) {
	// Require the Space and its link.
	if req.GetSpaceId() == "" {
		return nil, errors.New("space id is required")
	}
	if req.GetLink().SizeVT() == 0 {
		return nil, errors.New("public origin link is required")
	}

	// Link the origin through the session's cloud client.
	// Resolve the current signer before the cloud request.
	cli, err := r.swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Link the requested public origin and return its status.
	status, err := cli.LinkPublicOrigin(ctx, req.GetSpaceId(), req.GetLink())
	if err != nil {
		return nil, err
	}
	return &s4wave_provider_spacewave.LinkSpacePublicOriginResponse{Status: status}, nil
}

// GetSpacePublicOrigin returns a public Space's linked origin.
func (r *SpacewaveSessionResource) GetSpacePublicOrigin(
	ctx context.Context,
	req *s4wave_provider_spacewave.GetSpacePublicOriginRequest,
) (*s4wave_provider_spacewave.GetSpacePublicOriginResponse, error) {
	// Require a Space id.
	if req.GetSpaceId() == "" {
		return nil, errors.New("space id is required")
	}

	// Resolve the current signer before the cloud request.
	cli, err := r.swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Read the public origin status through the current signer.
	status, err := cli.GetPublicOrigin(ctx, req.GetSpaceId())
	if err != nil {
		return nil, err
	}
	return &s4wave_provider_spacewave.GetSpacePublicOriginResponse{Status: status}, nil
}

// ReleaseSpaceHostedCopies deletes the Spacewave-hosted copies of a Space that
// moved to its linked origin.
func (r *SpacewaveSessionResource) ReleaseSpaceHostedCopies(
	ctx context.Context,
	req *s4wave_provider_spacewave.ReleaseSpaceHostedCopiesRequest,
) (*s4wave_provider_spacewave.ReleaseSpaceHostedCopiesResponse, error) {
	// Require a Space id.
	if req.GetSpaceId() == "" {
		return nil, errors.New("space id is required")
	}

	// Resolve the current signer before the cloud request.
	cli, err := r.swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Release the hosted copies and return their resulting status.
	status, err := cli.ReleaseHostedCopies(ctx, req.GetSpaceId())
	if err != nil {
		return nil, err
	}
	return &s4wave_provider_spacewave.ReleaseSpaceHostedCopiesResponse{Status: status}, nil
}

// SetSpacePublicRead makes a Space publicly readable. The cloud requires the
// display name on every metadata update, so the current display name is sent
// with the metadata update.
func (r *SpacewaveSessionResource) SetSpacePublicRead(
	ctx context.Context,
	req *s4wave_provider_spacewave.SetSpacePublicReadRequest,
) (*s4wave_provider_spacewave.SetSpacePublicReadResponse, error) {
	// Require the Space.
	if req.GetSpaceId() == "" {
		return nil, errors.New("space id is required")
	}

	// Read the current display name to send back unchanged.
	meta, err := r.swAcc.GetSharedObjectMetadata(ctx, req.GetSpaceId())
	if err != nil {
		return nil, errors.Wrap(err, "get space metadata")
	}

	// Set public_read.
	if _, err := r.swAcc.UpdateSharedObjectMetadata(ctx, req.GetSpaceId(), &api.SpaceMetadataResponse{
		DisplayName: meta.GetDisplayName(),
		PublicRead:  true,
	}); err != nil {
		return nil, errors.Wrap(err, "update space metadata")
	}
	return &s4wave_provider_spacewave.SetSpacePublicReadResponse{}, nil
}
