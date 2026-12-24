package cli_plugin

import (
	"context"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/sdk/cli/runner"
	s4wave_cli_terminal "github.com/s4wave/spacewave/sdk/cli/terminal"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
)

// statusEndpoint names the runtime that status reports.
const statusEndpoint = "spacewave-core"

// lentSession runs the commands against the Session the terminal page lends
// for one prompt. The page serves the reads below and refuses other methods.
type lentSession struct {
	// client calls the page's attached Session resource.
	client srpc.Client
	// idx is the index of the lent Session.
	idx uint32
}

// OpenLentSession returns a client factory for the Session that init attaches.
// The attachment belongs to the calling resource client and ends with it.
func OpenLentSession(ctx context.Context, init *s4wave_cli_terminal.RunCliInit) (runner.ClientFactory, error) {
	// Find the attachment among the calling client's resources.
	resources, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	client, err := resources.GetAttachedResource(init.GetSessionResourceId())
	if err != nil {
		return nil, errors.Wrap(err, "session resource")
	}
	return &lentSession{client: client, idx: init.GetSessionIndex()}, nil
}

// NewClient returns the lent Session as a command client.
func (s *lentSession) NewClient(ctx context.Context, c *cli.Context) (runner.Client, error) {
	return s, nil
}

// StatusEndpoint returns the runtime name that status reports.
func (s *lentSession) StatusEndpoint(ctx context.Context, c *cli.Context) (string, error) {
	return statusEndpoint, nil
}

// Close does nothing, because the page owns the Session.
func (s *lentSession) Close() {}

// Release does nothing, because the page owns the Session.
func (s *lentSession) Release() {}

// MountSession returns the lent Session and refuses any other index. It reads
// the Session once, so a Session that no longer mounts fails here, where the
// commands bound the wait and report the reason.
func (s *lentSession) MountSession(ctx context.Context, idx uint32) (runner.Session, error) {
	if idx != s.idx {
		return nil, errors.Errorf("this terminal serves session %d", s.idx)
	}
	if _, err := s.GetSessionInfo(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// GetSessionInfo reads the lent Session's identity.
func (s *lentSession) GetSessionInfo(ctx context.Context) (*s4wave_session.GetSessionInfoResponse, error) {
	return s.sessionService().GetSessionInfo(ctx, &s4wave_session.GetSessionInfoRequest{})
}

// WatchResourcesList opens the lent Session's resource listing.
func (s *lentSession) WatchResourcesList(ctx context.Context) (runner.ResourcesListStream, error) {
	return s.sessionService().WatchResourcesList(ctx, &s4wave_session.WatchResourcesListRequest{})
}

// WatchLockState opens the lent Session's lock state watch.
func (s *lentSession) WatchLockState(ctx context.Context) (runner.LockStateStream, error) {
	return s.sessionService().WatchLockState(ctx, &s4wave_session.WatchLockStateRequest{})
}

// WatchRecoveryStatus reads the first recovery update and closes its stream.
func (s *lentSession) WatchRecoveryStatus(ctx context.Context) (*s4wave_status.RecoveryStatus, error) {
	// Open the lent Session's recovery status watch.
	strm, err := s4wave_status.NewSRPCSystemStatusServiceClient(s.client).
		WatchRecoveryStatus(ctx, &s4wave_status.WatchRecoveryStatusRequest{})
	if err != nil {
		return nil, err
	}
	defer strm.Close()

	// Read the first status.
	resp, err := strm.Recv()
	if err != nil {
		return nil, err
	}
	return resp.GetStatus(), nil
}

// sessionService returns the Session service of the lent Session.
func (s *lentSession) sessionService() s4wave_session.SRPCSessionResourceServiceClient {
	return s4wave_session.NewSRPCSessionResourceServiceClient(s.client)
}

// _ is a type assertion.
var (
	_ runner.ClientFactory = (*lentSession)(nil)
	_ runner.Client        = (*lentSession)(nil)
	_ runner.Session       = (*lentSession)(nil)
)
