package provider_spacewave

import (
	"context"
	"net/url"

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

// GlobeTilesURL is the cloud's globe tile route, which a session's ticket
// admits. A tile at the provider's path /v1/... is read at this URL plus that
// path.
func (c *SessionClient) GlobeTilesURL() (string, error) {
	return url.JoinPath(c.baseURL, "/api/globe/tiles")
}
