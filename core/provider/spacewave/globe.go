package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// StartGlobeSession opens a globe session for the account. The cloud counts it
// against the account's daily globe allowance and refuses it at the cap, while
// the globe is switched off, or for an account without the globe.
func (c *SessionClient) StartGlobeSession(ctx context.Context) (*api.GlobeSessionResponse, error) {
	// Send the signed request.
	body, err := (&api.GlobeSessionRequest{}).MarshalVT()
	if err != nil {
		return nil, err
	}
	data, err := c.doPostBinary(ctx, "/api/globe/session", body, nil, SeedReasonMutation)
	if err != nil {
		return nil, err
	}

	// Decode the open session.
	resp := &api.GlobeSessionResponse{}
	if err := resp.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal globe session")
	}
	return resp, nil
}
