// Package host implements the host-side GuestBridge client over one persistent
// muxed virtio-vsock or private Unix domain socket connection.
package host

import (
	"context"
	"io"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// Client multiplexes Ping, Exec, AttachTerminal, and scoped ForwardSpaceRPC
// calls over one persistent starpc MuxedConn to a sandbox GuestBridge daemon.
type Client struct {
	// rwc is the underlying vsock or Unix domain socket stream.
	rwc io.ReadWriteCloser
	// mc is the single persistent starpc MuxedConn over rwc.
	mc srpc.MuxedConn
	// rpc is the generated GuestBridgeService starpc client.
	rpc guestbridge.SRPCGuestBridgeServiceClient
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
// GuestBridge starpc client.
func NewClient(ctx context.Context, rwc io.ReadWriteCloser) (*Client, error) {
	// Validate the stream and open one persistent starpc MuxedConn over it.
	if rwc == nil {
		return nil, errors.New("guestbridge: connection is required")
	}
	mc, err := srpc.NewMuxedConnWithRwc(ctx, rwc, true, nil)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open muxed client connection")
	}
	rpc := guestbridge.NewSRPCGuestBridgeServiceClient(srpc.NewClientWithMuxedConn(mc))
	return &Client{
		rwc: rwc,
		mc:  mc,
		rpc: rpc,
	}, nil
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

// Close shuts down the persistent muxed connection and underlying transport.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		if c.mc != nil {
			err = c.mc.Close()
		}
		if c.rwc != nil {
			_ = c.rwc.Close()
		}
	})
	return err
}
