package os_sources_service_test

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
)

// fakeAuthorizer controls Space caller binding and writer authority in unit tests.
type fakeAuthorizer struct {
	// denyCaller causes CheckCaller to fail when true.
	denyCaller bool
	// denyWriter causes CheckWriter to fail when true.
	denyWriter bool
	// peerID is returned by WriterPeerID.
	peerID peer.ID
}

// CheckCaller enforces simulated Space caller binding.
func (a *fakeAuthorizer) CheckCaller(_ context.Context) error {
	if a.denyCaller {
		return errors.New("cross-space plugin denied")
	}
	return nil
}

// CheckWriter enforces simulated Space writer authority.
func (a *fakeAuthorizer) CheckWriter(_ context.Context) error {
	if a.denyWriter {
		return errors.New("read-only space mount")
	}
	return nil
}

// WriterPeerID returns the configured test writer peer ID.
func (a *fakeAuthorizer) WriterPeerID() peer.ID {
	return a.peerID
}

// _ is a type assertion.
var _ os_sources_service.Authorizer = (*fakeAuthorizer)(nil)
