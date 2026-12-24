package host

import (
	"context"
	"net"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// SpaceServer serves the Space RPCs of a sandbox on a socket the host shares
// with it. The host runs this server, so Exec and AttachTerminal, which would
// start commands on the host, stay unimplemented.
type SpaceServer struct {
	// scope limits the Space RPCs that the sandbox may call.
	scope *guestbridge.SpaceScope
}

// NewSpaceServer constructs a server for the Space RPCs that scope permits.
func NewSpaceServer(scope *guestbridge.SpaceScope) *SpaceServer {
	return &SpaceServer{scope: scope}
}

// ServeListener serves every connection that ln accepts until ctx is canceled
// or ln fails. It closes ln and all connections before it returns.
func (s *SpaceServer) ServeListener(ctx context.Context, ln net.Listener) error {
	// Register only GuestBridgeService.
	mux := srpc.NewMux()
	if err := guestbridge.SRPCRegisterGuestBridgeService(mux, s); err != nil {
		_ = ln.Close()
		return errors.Wrap(err, "guestbridge: register space server")
	}
	srv := srpc.NewServer(mux)

	// Unblock Accept and end the connections when serving ends.
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopClose := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stopClose()
	defer ln.Close()

	// Serve connections concurrently: a Git hook connects while the command
	// that runs it holds a connection of its own.
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Wrap(err, "guestbridge: accept space connection")
		}
		wg.Go(func() {
			// Serve this connection until either side closes it.
			defer conn.Close()
			mc, err := srpc.NewMuxedConnWithRwc(ctx, conn, false, nil)
			if err != nil {
				return
			}
			defer mc.Close()
			_ = srv.AcceptMuxedConn(ctx, mc)
		})
	}
}

// Ping reports the protocol version and the Space the sandbox can reach.
func (s *SpaceServer) Ping(_ context.Context, req *guestbridge.PingRequest) (*guestbridge.PingResponse, error) {
	return &guestbridge.PingResponse{
		Nonce:           req.GetNonce(),
		ProtocolVersion: guestbridge.ProtocolVersion,
		Capabilities:    []string{guestbridge.CapabilitySpaceRPC},
		SpaceId:         s.scope.AllowedSpaceID(),
	}, nil
}

// Exec refuses to run a command on the host.
func (s *SpaceServer) Exec(*guestbridge.ExecRequest, guestbridge.SRPCGuestBridgeService_ExecStream) error {
	return srpc.ErrUnimplemented
}

// AttachTerminal refuses to open a terminal on the host.
func (s *SpaceServer) AttachTerminal(guestbridge.SRPCGuestBridgeService_AttachTerminalStream) error {
	return srpc.ErrUnimplemented
}

// ForwardSpaceRPC executes one Space RPC that the scope permits.
func (s *SpaceServer) ForwardSpaceRPC(ctx context.Context, req *guestbridge.SpaceRPCRequest) (*guestbridge.SpaceRPCResponse, error) {
	return s.scope.Forward(ctx, req)
}

// _ is a type assertion.
var _ guestbridge.SRPCGuestBridgeServiceServer = (*SpaceServer)(nil)
