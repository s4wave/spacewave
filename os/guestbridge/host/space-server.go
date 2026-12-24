package host

import (
	"context"
	"net"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
	"golang.org/x/sync/semaphore"
)

const (
	// maxSpaceConns bounds the open connections. Further ones wait in the listen
	// backlog until one closes.
	maxSpaceConns = 32
	// maxSpaceStreams bounds the streams read at once, over all connections.
	maxSpaceStreams = 16
	// maxSpaceCalls bounds the Space RPCs that run at once. A call can outlive
	// its stream, so the limit on streams does not cover it.
	maxSpaceCalls = 16
	// maxConnStreams bounds the open streams of one connection, including those
	// that wait to be read. The server resets the others.
	maxConnStreams = 32
	// maxSpaceStreamBytes bounds what one stream may send. Every method that
	// works here takes one request, and a message holds at most 10 MB. starpc
	// keeps whatever else a stream sends in memory.
	maxSpaceStreamBytes = 10 << 20
)

// SpaceServer serves the Space RPCs of a sandbox on a socket the host shares
// with it. The host runs this server, so Exec, AttachTerminal and Mount, which
// would act on the host, stay unimplemented. It limits the connections,
// calls and memory that the sandbox can take up on the host.
type SpaceServer struct {
	// scope limits the Space RPCs that the sandbox may call.
	scope *guestbridge.SpaceScope
	// calls holds one unit for each running Space RPC.
	calls *semaphore.Weighted
}

// NewSpaceServer constructs a server for the Space RPCs that scope permits.
func NewSpaceServer(scope *guestbridge.SpaceScope) *SpaceServer {
	return &SpaceServer{scope: scope, calls: semaphore.NewWeighted(maxSpaceCalls)}
}

// ServeListener serves every connection that ln accepts until ctx is canceled
// or ln fails. Before it returns, it closes ln and all connections and waits for
// the running calls, so no call changes the Space afterwards.
func (s *SpaceServer) ServeListener(ctx context.Context, ln net.Listener) error {
	// Register only GuestBridgeService.
	mux := srpc.NewMux()
	if err := guestbridge.SRPCRegisterGuestBridgeService(mux, s); err != nil {
		_ = ln.Close()
		return errors.Wrap(err, "guestbridge: register space server")
	}
	srv := srpc.NewServer(mux)

	// Wait for the running calls last. Their context is canceled by then, and
	// no call starts with a canceled context.
	defer func() {
		_ = s.calls.Acquire(context.WithoutCancel(ctx), maxSpaceCalls)
		s.calls.Release(maxSpaceCalls)
	}()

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
	conns := semaphore.NewWeighted(maxSpaceConns)
	streams := semaphore.NewWeighted(maxSpaceStreams)
	for {
		// Accept a connection when there is room for it.
		if err := conns.Acquire(ctx, 1); err != nil {
			return err
		}
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Wrap(err, "guestbridge: accept space connection")
		}
		wg.Go(func() {
			// Serve this connection until either side closes it.
			defer conns.Release(1)
			defer conn.Close()
			serveSpaceConn(ctx, srv, conn, streams)
		})
	}
}

// serveSpaceConn serves the streams of conn until it closes or ctx is canceled,
// each while it holds one unit of streams. It returns once all have ended.
func serveSpaceConn(ctx context.Context, srv *srpc.Server, conn net.Conn, streams *semaphore.Weighted) {
	// Limit the streams that the peer can leave waiting.
	conf := srpc.NewYamuxConfig()
	conf.MaxIncomingStreams = maxConnStreams
	mc, err := srpc.NewMuxedConnWithRwc(ctx, conn, false, conf)
	if err != nil {
		return
	}

	// End the streams before waiting for them.
	var wg sync.WaitGroup
	defer wg.Wait()
	defer mc.Close()
	for {
		// Leave the next stream unread until there is room for it.
		strm, err := mc.AcceptStream()
		if err != nil {
			return
		}
		if err := streams.Acquire(ctx, 1); err != nil {
			return
		}
		wg.Go(func() {
			// Read the stream until either side closes it.
			defer streams.Release(1)
			srv.HandleStream(ctx, &limitedStream{MuxedStream: strm, left: maxSpaceStreamBytes})
		})
	}
}

// limitedStream fails once its peer has sent more than a number of bytes.
type limitedStream struct {
	srpc.MuxedStream
	// left is how many more bytes the peer may send.
	left int
}

// Read reads the next bytes that the peer sent.
func (l *limitedStream) Read(p []byte) (int, error) {
	// Stop before reading more than the limit.
	if l.left == 0 {
		return 0, errors.New("guestbridge: stream sent too much data")
	}
	n, err := l.MuxedStream.Read(p[:min(len(p), l.left)])
	l.left -= n
	return n, err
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

// Mount refuses to mount a sandbox's tree on the host.
func (s *SpaceServer) Mount(guestbridge.SRPCGuestBridgeService_MountStream) error {
	return srpc.ErrUnimplemented
}

// ForwardSpaceRPC executes one Space RPC that the scope permits. It waits while
// maxSpaceCalls others run.
func (s *SpaceServer) ForwardSpaceRPC(ctx context.Context, req *guestbridge.SpaceRPCRequest) (*guestbridge.SpaceRPCResponse, error) {
	if err := s.calls.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer s.calls.Release(1)
	return s.scope.Forward(ctx, req)
}

// _ is a type assertion.
var _ guestbridge.SRPCGuestBridgeServiceServer = (*SpaceServer)(nil)
