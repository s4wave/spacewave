package os_space

import (
	"context"

	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/net/peer"
)

// Authorizer checks the caller's authority over one mounted Space on every RPC
// of a Space-scoped OS service.
type Authorizer interface {
	// CheckCaller returns nil only for host-set callers or plugins bound to this Space.
	CheckCaller(ctx context.Context) error
	// CheckWriter returns nil only when this mounted Space holds writer or owner authority.
	CheckWriter(ctx context.Context) error
	// WriterPeerID returns the session peer ID that signs writes, or empty on read-only mounts.
	WriterPeerID() peer.ID
}

// resourceAuthorizer implements Authorizer with the mounted SpaceResource.
type resourceAuthorizer struct {
	// spaceRes is the mounted SpaceResource owning the service's StarPC mux.
	spaceRes *resource_space.SpaceResource
}

// NewAuthorizer constructs the Authorizer that enforces spaceRes's caller
// binding and writer role.
func NewAuthorizer(spaceRes *resource_space.SpaceResource) Authorizer {
	return &resourceAuthorizer{spaceRes: spaceRes}
}

// CheckCaller enforces host-set or Space-bound plugin access.
func (a *resourceAuthorizer) CheckCaller(ctx context.Context) error {
	return a.spaceRes.CheckSpaceCaller(ctx)
}

// CheckWriter enforces a writable Space session and writer or owner role authority.
func (a *resourceAuthorizer) CheckWriter(ctx context.Context) error {
	_, err := a.spaceRes.CheckSpaceWriter(ctx)
	return err
}

// WriterPeerID returns the decoded session peer ID, or empty on read-only mounts.
func (a *resourceAuthorizer) WriterPeerID() peer.ID {
	// Treat a missing or undecodable session peer ID as a read-only mount.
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
var _ Authorizer = (*resourceAuthorizer)(nil)
