// Package host implements the host-side GuestBridge client over one persistent
// muxed virtio-vsock or private Unix domain socket connection.
package host

import (
	"context"
	"io"
	"slices"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// Client multiplexes Ping, Exec, AttachTerminal, and scoped ForwardSpaceRPC
// calls over one persistent starpc MuxedConn to a sandbox GuestBridge daemon.
type Client struct {
	// rwc is the underlying vsock or Unix domain socket stream.
	rwc io.ReadWriteCloser
	// mc is the single persistent starpc MuxedConn over rwc.
	mc srpc.MuxedConn
	// client opens RPC streams on mc.
	client srpc.Client
	// rpc is the generated GuestBridgeService starpc client.
	rpc guestbridge.SRPCGuestBridgeServiceClient
	// uiRPC is the generated GuestUIInspectionService starpc client sharing mc.
	uiRPC guestbridge.SRPCGuestUIInspectionServiceClient
	// commandRPC is the generated CommandService starpc client sharing mc.
	commandRPC sandbox_command.SRPCCommandServiceClient
	// cancel stops the persistent MuxedConn context on Close.
	cancel context.CancelFunc
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
}

// Dial connects to a GuestBridge Address and opens one persistent muxed starpc
// connection.
func Dial(ctx context.Context, addr *guestbridge.Address) (*Client, error) {
	// Dial the underlying transport and wrap it in one persistent muxed client.
	conn, err := addr.Dial(ctx)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return client, nil
}

// DialUnix connects to a GuestBridge Unix domain socket path.
func DialUnix(ctx context.Context, socketPath string) (*Client, error) {
	return Dial(ctx, &guestbridge.Address{
		Kind:       guestbridge.TransportUnix,
		SocketPath: socketPath,
	})
}

// DialVsock connects to a GuestBridge virtio-vsock CID and port.
func DialVsock(ctx context.Context, cid, port uint32) (*Client, error) {
	if port == 0 {
		port = guestbridge.DefaultVsockPort
	}
	return Dial(ctx, &guestbridge.Address{
		Kind: guestbridge.TransportVsock,
		CID:  cid,
		Port: port,
	})
}

// NewClient wraps an already-connected ReadWriteCloser in one persistent muxed
// GuestBridge starpc client. The client owns its MuxedConn lifetime until Close
// so canceling the caller's dial or attach context does not tear down the link.
func NewClient(ctx context.Context, rwc io.ReadWriteCloser) (*Client, error) {
	// Validate the stream and open one persistent starpc MuxedConn over it.
	if rwc == nil {
		return nil, errors.New("guestbridge: connection is required")
	}
	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	mc, err := srpc.NewMuxedConnWithRwc(connCtx, rwc, true, nil)
	if err != nil {
		cancel()
		return nil, errors.Wrap(err, "guestbridge: open muxed client connection")
	}
	srpcClient := srpc.NewClientWithMuxedConn(mc)
	return &Client{
		rwc:        rwc,
		mc:         mc,
		client:     srpcClient,
		rpc:        guestbridge.NewSRPCGuestBridgeServiceClient(srpcClient),
		uiRPC:      guestbridge.NewSRPCGuestUIInspectionServiceClient(srpcClient),
		commandRPC: sandbox_command.NewSRPCCommandServiceClient(srpcClient),
		cancel:     cancel,
	}, nil
}

// NewClientWithRPC wraps an RPC client that already reaches a guest's services,
// such as the client of a sandbox resource on another Device. The caller owns the
// connection, so Close does nothing.
func NewClientWithRPC(client srpc.Client) *Client {
	return &Client{
		client:     client,
		rpc:        guestbridge.NewSRPCGuestBridgeServiceClient(client),
		uiRPC:      guestbridge.NewSRPCGuestUIInspectionServiceClient(client),
		commandRPC: sandbox_command.NewSRPCCommandServiceClient(client),
	}
}

// RPCClient returns the client for every service the guest serves. It stops
// working when c closes.
func (c *Client) RPCClient() srpc.Client {
	return c.client
}

// Closed reports whether the connection ended, after which every call fails and
// the owner must dial a new Client. It is always false for a client from
// NewClientWithRPC.
func (c *Client) Closed() bool { return c.mc != nil && c.mc.IsClosed() }

// OpenCommands returns the guest's CommandService client, or nil when the guest
// does not supervise commands. Costs one Ping. The client shares this
// connection, and ends with it, while the commands keep running in the guest.
func (c *Client) OpenCommands(ctx context.Context) (sandbox_command.SRPCCommandServiceClient, error) {
	// Ask the guest, so a guest without the service is told apart from a
	// failed call.
	resp, err := c.Ping(ctx, "")
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: read capabilities")
	}
	if !slices.Contains(resp.GetCapabilities(), guestbridge.CapabilityCommand) {
		return nil, nil
	}
	return c.commandRPC, nil
}

// Ping checks liveness and returns the guest bridge capabilities.
func (c *Client) Ping(ctx context.Context, nonce string) (*guestbridge.PingResponse, error) {
	return c.rpc.Ping(ctx, &guestbridge.PingRequest{Nonce: nonce})
}

// Exec runs req inside the guest, streaming stdout and stderr into the supplied
// writers and returning the process exit code.
func (c *Client) Exec(ctx context.Context, req *guestbridge.ExecRequest, stdout, stderr io.Writer) (int32, error) {
	// Open the server-streaming Exec RPC over the persistent muxed connection.
	stream, err := c.rpc.Exec(ctx, req)
	if err != nil {
		return -1, errors.Wrap(err, "guestbridge: open exec stream")
	}

	// Read streamed stdout/stderr chunks until the terminal exit event or EOF.
	exitCode := int32(-1)
	for {
		ev, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return exitCode, nil
		}
		if err != nil {
			return exitCode, errors.Wrap(err, "guestbridge: read exec event")
		}
		switch payload := ev.GetPayload().(type) {
		case *guestbridge.ExecEvent_Stdout:
			if stdout != nil && len(payload.Stdout) > 0 {
				if _, err := stdout.Write(payload.Stdout); err != nil {
					return exitCode, err
				}
			}
		case *guestbridge.ExecEvent_Stderr:
			if stderr != nil && len(payload.Stderr) > 0 {
				if _, err := stderr.Write(payload.Stderr); err != nil {
					return exitCode, err
				}
			}
		case *guestbridge.ExecEvent_Exit:
			exitCode = payload.Exit.GetExitCode()
			if msg := payload.Exit.GetErrorMessage(); msg != "" {
				return exitCode, errors.New(msg)
			}
			return exitCode, nil
		}
	}
}

// AttachTerminal opens an interactive PTY stream on the guest and returns a
// TerminalStream implementing io.ReadWriteCloser plus window resize support.
func (c *Client) AttachTerminal(ctx context.Context, open *guestbridge.TerminalOpen) (*TerminalStream, error) {
	// Open the bidirectional AttachTerminal stream and send the OPEN frame.
	stream, err := c.rpc.AttachTerminal(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open attach terminal stream")
	}
	if open == nil {
		open = &guestbridge.TerminalOpen{Cols: 80, Rows: 24}
	}
	if err := stream.Send(&guestbridge.TerminalFrame{
		Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
		Open: open,
	}); err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: send terminal open frame")
	}

	// Wait for the READY confirmation frame before exposing the byte stream.
	first, err := stream.Recv()
	if err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: wait for terminal ready")
	}
	if first.GetKind() == guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR {
		_ = stream.CloseSend()
		return nil, errors.New(first.GetErrorMessage())
	}
	if first.GetKind() != guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_READY {
		_ = stream.CloseSend()
		return nil, errors.Errorf("guestbridge: unexpected initial terminal frame %s", first.GetKind().String())
	}
	return newTerminalStream(stream), nil
}

// ForwardSpaceRPC forwards one capability-scoped Space RPC over the persistent
// GuestBridge connection.
func (c *Client) ForwardSpaceRPC(ctx context.Context, req *guestbridge.SpaceRPCRequest) (*guestbridge.SpaceRPCResponse, error) {
	return c.rpc.ForwardSpaceRPC(ctx, req)
}

// CaptureRegion captures a lossless PNG of the full virtual display or a
// cropped rectangle over the persistent GuestBridge mux.
func (c *Client) CaptureRegion(ctx context.Context, req *guestbridge.CaptureRegionRequest) (*guestbridge.CaptureRegionResponse, error) {
	if req == nil {
		req = &guestbridge.CaptureRegionRequest{}
	}
	return c.uiRPC.CaptureRegion(ctx, req)
}

// StreamDisplay opens a continuous server-streaming H.264/AVC or JPEG display
// stream over the persistent GuestBridge mux.
func (c *Client) StreamDisplay(ctx context.Context, req *guestbridge.StreamDisplayRequest) (guestbridge.SRPCGuestUIInspectionService_StreamDisplayClient, error) {
	if req == nil {
		req = &guestbridge.StreamDisplayRequest{}
	}
	return c.uiRPC.StreamDisplay(ctx, req)
}

// StreamInput opens a persistent bidirectional input and encoder-control stream
// over the persistent GuestBridge mux.
func (c *Client) StreamInput(ctx context.Context) (guestbridge.SRPCGuestUIInspectionService_StreamInputClient, error) {
	return c.uiRPC.StreamInput(ctx)
}

// ReadAccessibilityTree reads a pruned guest accessibility tree snapshot over
// the persistent GuestBridge mux.
func (c *Client) ReadAccessibilityTree(ctx context.Context, req *guestbridge.ReadAccessibilityTreeRequest) (*guestbridge.ReadAccessibilityTreeResponse, error) {
	if req == nil {
		req = &guestbridge.ReadAccessibilityTreeRequest{}
	}
	return c.uiRPC.ReadAccessibilityTree(ctx, req)
}

// TunnelCDP opens a bidirectional Chromium DevTools Protocol tunnel over the
// persistent GuestBridge mux without exposing host ports.
func (c *Client) TunnelCDP(ctx context.Context, targetURL string) (*CDPTunnel, error) {
	// Open the bidirectional TunnelCDP stream and send the OPEN handshake.
	stream, err := c.uiRPC.TunnelCDP(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open cdp tunnel stream")
	}
	if err := stream.Send(&guestbridge.CDPFrame{
		Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
		TargetUrl: targetURL,
	}); err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: send cdp open frame")
	}

	// Wait for the READY confirmation frame before returning the tunnel.
	first, err := stream.Recv()
	if err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: wait for cdp tunnel ready")
	}
	if first.GetKind() == guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
		_ = stream.CloseSend()
		return nil, errors.New(first.GetErrorMessage())
	}
	if first.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_READY {
		_ = stream.CloseSend()
		return nil, errors.Errorf("guestbridge: unexpected initial cdp frame %s", first.GetKind().String())
	}
	return newCDPTunnel(stream), nil
}

// InjectInput dispatches one verified pointer or keyboard input event over the
// persistent GuestBridge mux with refcounted held-key tracking.
func (c *Client) InjectInput(ctx context.Context, req *guestbridge.InjectInputRequest) (*guestbridge.InjectInputResponse, error) {
	if req == nil {
		return nil, errors.New("guestbridge: inject input request is required")
	}
	return c.uiRPC.InjectInput(ctx, req)
}

// ReleaseAllInput releases every held key and pointer button for sessionID (or
// all sessions when empty) over the persistent GuestBridge mux.
func (c *Client) ReleaseAllInput(ctx context.Context, sessionID string) (*guestbridge.ReleaseAllInputResponse, error) {
	return c.uiRPC.ReleaseAllInput(ctx, &guestbridge.ReleaseAllInputRequest{SessionId: sessionID})
}

// Close shuts down the persistent muxed connection and underlying transport.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		if c.mc != nil {
			err = c.mc.Close()
		}
		if c.rwc != nil {
			_ = c.rwc.Close()
		}
	})
	return err
}
