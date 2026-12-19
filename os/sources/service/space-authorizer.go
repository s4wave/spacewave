package os_sources_service

import (
	"context"

	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/net/peer"
)

// spaceResourceAuthorizer enforces SpaceResource caller binding and writer
// role checks on every OSSourcesService RPC.
type spaceResourceAuthorizer struct {
	// spaceRes is the mounted SpaceResource owning this StarPC mux.
	spaceRes *resource_space.SpaceResource
}

// CheckCaller enforces host-set or Space-bound plugin access.
func (a *spaceResourceAuthorizer) CheckCaller(ctx context.Context) error {
	return a.spaceRes.CheckSpaceCaller(ctx)
}

// CheckWriter enforces writable Space session and writer/owner role authority.
func (a *spaceResourceAuthorizer) CheckWriter(ctx context.Context) error {
	_, err := a.spaceRes.CheckSpaceWriter(ctx)
	return err
}

// WriterPeerID returns the decoded session peer ID, or empty on read-only mounts.
func (a *spaceResourceAuthorizer) WriterPeerID() peer.ID {
	// Decode the mounted session peer ID when this Space is writable.
	raw := a.spaceRes.GetSessionPeerID()
	if raw == "" {
		return ""
	}
	id, err := peer.IDB58Decode(raw)
	if err != nil {
		return ""
	}
	return id
}

// _ is a type assertion.
var _ Authorizer = (*spaceResourceAuthorizer)(nil)
