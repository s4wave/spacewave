package s4wave_sandbox

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

// TunnelCDP opens a bidirectional Chromium DevTools Protocol stream to the
// running sandbox on its hosting Device without exposing any host port.
func (r *SandboxResource) TunnelCDP(strm SRPCSandboxResourceService_TunnelCDPStream) error {
	return r.relayHostCDP(strm)
}

// relayHostCDP validates the CDP OPEN handshake and payload bounds, borrows
// the Space-authenticated route to the hosting Device, and proxies CDPFrame
// packets over the sandbox guest protocol.
func (r *SandboxResource) relayHostCDP(strm srpc.Stream) error {
	// Borrow the hosting Device route only after the OPEN frame passes validation.
	var release func()
	ctx, cancel := context.WithCancel(strm.Context())
	defer func() {
		cancel()
		if release != nil {
			release()
		}
	}()
	return guestbridge.RelayCDPStream(
		ctx,
		strm,
		func(relayCtx context.Context) (guestbridge.SRPCGuestUIInspectionService_TunnelCDPClient, error) {
			client, rel, err := r.openHostClient(relayCtx, GuestProtocolID, cancel)
			if err != nil {
				return nil, err
			}
			release = rel
			return guestbridge.NewSRPCGuestUIInspectionServiceClient(client).TunnelCDP(relayCtx)
		},
	)
}

// NewGuestClient wraps a SandboxResource StarPC client in a GuestBridge client
// so remote callers (such as GLaDOS webcdp.NewGuestBridgeTunnel) can reach the
// sandbox guest over SandboxResource without touching the hosting Device bridge.
func NewGuestClient(client srpc.Client) *guestbridge_host.Client {
	return guestbridge_host.NewClientWithRPC(client)
}

// DialCDP opens a bidirectional Chromium DevTools Protocol tunnel through
// SandboxResourceService.TunnelCDP after validating targetURL.
func DialCDP(
	ctx context.Context,
	client SRPCSandboxResourceServiceClient,
	targetURL string,
) (*guestbridge_host.CDPTunnel, error) {
	// Validate the client and target URL before opening a remote stream.
	if client == nil {
		return nil, errors.New("sandbox: resource service client is required")
	}
	parsed, err := guestbridge.ValidateCDPTargetURL(targetURL)
	if err != nil {
		return nil, err
	}
	stream, err := client.TunnelCDP(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "sandbox: open cdp tunnel stream")
	}
	return guestbridge_host.OpenCDPTunnel(stream, parsed.String())
}

// DialCDPPort opens a bidirectional Chromium DevTools Protocol tunnel through
// SandboxResourceService.TunnelCDP for guest loopback port and wsPath. Port 0
// selects guestbridge.DefaultCDPPort (9222).
func DialCDPPort(
	ctx context.Context,
	client SRPCSandboxResourceServiceClient,
	port uint32,
	wsPath string,
) (*guestbridge_host.CDPTunnel, error) {
	targetURL, err := guestbridge.CDPTargetURL(port, wsPath)
	if err != nil {
		return nil, err
	}
	return DialCDP(ctx, client, targetURL)
}
