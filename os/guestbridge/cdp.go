package guestbridge

import (
	"context"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
)

const (
	// DefaultCDPPort is the default guest-local Chromium DevTools Protocol port.
	DefaultCDPPort uint16 = 9222
	// MaxCDPChunkBytes bounds one CDP frame payload carried over TunnelCDP.
	// An RPC message carries at most 10,000,000 bytes, and a CDPFrame envelope
	// adds a small header around the payload.
	MaxCDPChunkBytes = 9 << 20
)

// CDPTargetURL builds and validates a guest-local loopback Chromium DevTools
// Protocol WebSocket URL for port and wsPath. Port 0 selects DefaultCDPPort,
// and an empty wsPath defaults to "/devtools/browser".
func CDPTargetURL(port uint32, wsPath string) (string, error) {
	// Resolve the default port and enforce strict TCP port bounds.
	if port == 0 {
		port = uint32(DefaultCDPPort)
	}
	if port > 65535 {
		return "", errors.Errorf("guestbridge: cdp port %d out of range 1..65535", port)
	}

	// Reject ASCII control bytes before trimming and validating the WebSocket path.
	for _, r := range wsPath {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("guestbridge: cdp path contains control characters")
		}
	}
	wsPath = strings.TrimSpace(wsPath)
	if wsPath == "" {
		wsPath = "/devtools/browser"
	}
	if !strings.HasPrefix(wsPath, "/") {
		return "", errors.Errorf("guestbridge: cdp path %q must start with /", wsPath)
	}
	target := "ws://127.0.0.1:" + strconv.FormatUint(uint64(port), 10) + wsPath
	if _, err := ValidateCDPTargetURL(target); err != nil {
		return "", err
	}
	return target, nil
}

// ValidateCDPTargetURL parses raw and verifies that it names a guest-local
// loopback WebSocket or HTTP CDP endpoint with an explicit port in 1..65535
// and no embedded credentials.
func ValidateCDPTargetURL(raw string) (*url.URL, error) {
	// Reject ASCII control bytes on the raw URL before trimming or parsing.
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return nil, errors.New("guestbridge: cdp target_url contains control characters")
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("guestbridge: cdp target_url is required")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: parse cdp target_url")
	}

	// Enforce scheme, absence of credentials, and loopback host confinement.
	switch parsed.Scheme {
	case "ws", "wss", "http", "https":
	default:
		return nil, errors.Errorf("guestbridge: unsupported cdp scheme %q", parsed.Scheme)
	}
	if parsed.User != nil {
		return nil, errors.New("guestbridge: cdp target_url must not contain userinfo")
	}
	host := parsed.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, errors.Errorf("guestbridge: cdp target host %q must be loopback", host)
	}

	// Require an explicit numeric port in 1..65535.
	portStr := parsed.Port()
	if portStr == "" || strings.HasSuffix(parsed.Host, ":") {
		return nil, errors.New("guestbridge: cdp target_url port is required (1..65535)")
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return nil, errors.Errorf("guestbridge: invalid cdp port %q: must be in 1..65535", portStr)
	}
	return parsed, nil
}

// ValidateCDPFramePayload enforces the MaxCDPChunkBytes ceiling on one CDP
// frame payload so neither side can exhaust memory on the hosting Device.
func ValidateCDPFramePayload(payload []byte) error {
	if len(payload) > MaxCDPChunkBytes {
		return errors.Errorf("guestbridge: cdp frame payload size %d exceeds max %d bytes", len(payload), MaxCDPChunkBytes)
	}
	return nil
}

// RelayCDPStream validates the initial OPEN frame on caller, opens the
// downstream TunnelCDP stream through openRemote under ctx, and relays bounded
// CDPFrame packets bidirectionally until either side ends, ctx cancels, or a
// frame fails validation.
func RelayCDPStream(
	ctx context.Context,
	caller srpc.Stream,
	openRemote func(ctx context.Context) (SRPCGuestUIInspectionService_TunnelCDPClient, error),
) error {
	// Read and validate the initial OPEN handshake before touching the remote.
	first := new(CDPFrame)
	if err := caller.MsgRecv(first); err != nil {
		return errors.Wrap(err, "guestbridge: receive cdp open frame")
	}
	if first.GetKind() != CDPFrameKind_CDP_FRAME_KIND_OPEN {
		err := errors.New("guestbridge: first cdp frame must be OPEN")
		_ = caller.MsgSend(&CDPFrame{
			Kind:         CDPFrameKind_CDP_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}
	if _, err := ValidateCDPTargetURL(first.GetTargetUrl()); err != nil {
		_ = caller.MsgSend(&CDPFrame{
			Kind:         CDPFrameKind_CDP_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}
	if err := ValidateCDPFramePayload(first.GetPayload()); err != nil {
		_ = caller.MsgSend(&CDPFrame{
			Kind:         CDPFrameKind_CDP_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}

	// Open the downstream CDP tunnel stream and bind remote close to relayCtx.
	if ctx == nil {
		ctx = caller.Context()
	}
	relayCtx, cancelRelay := context.WithCancel(ctx)
	defer cancelRelay()
	remote, err := openRemote(relayCtx)
	if err != nil {
		return err
	}
	stopCloseRemote := context.AfterFunc(relayCtx, func() { _ = remote.Close() })
	defer func() {
		stopCloseRemote()
		_ = remote.Close()
	}()
	if err := remote.Send(first); err != nil {
		return err
	}

	// Pump caller DATA and CLOSE frames to remote while enforcing frame bounds.
	reqErrCh := make(chan error, 1)
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		for {
			frame := new(CDPFrame)
			recvErr := caller.MsgRecv(frame)
			if errors.Is(recvErr, io.EOF) {
				_ = remote.CloseSend()
				return
			}
			if recvErr != nil {
				cancelRelay()
				_ = remote.Close()
				return
			}
			switch frame.GetKind() {
			case CDPFrameKind_CDP_FRAME_KIND_DATA:
				if verr := ValidateCDPFramePayload(frame.GetPayload()); verr != nil {
					select {
					case reqErrCh <- verr:
					default:
					}
					cancelRelay()
					_ = remote.Close()
					return
				}
				if sendErr := remote.Send(frame); sendErr != nil {
					cancelRelay()
					_ = remote.Close()
					return
				}
			case CDPFrameKind_CDP_FRAME_KIND_CLOSE:
				_ = remote.Send(frame)
				_ = remote.CloseSend()
				return
			default:
				verr := errors.Errorf("guestbridge: unexpected cdp frame kind %s", frame.GetKind().String())
				select {
				case reqErrCh <- verr:
				default:
				}
				cancelRelay()
				_ = remote.Close()
				return
			}
		}
	}()
	defer func() {
		if caller.Context().Err() != nil {
			<-reqDone
		}
	}()

	// Pump remote READY, DATA, ERROR, and CLOSE frames back to caller.
	for {
		frame, recvErr := remote.Recv()
		if recvErr != nil {
			select {
			case reqErr := <-reqErrCh:
				_ = caller.MsgSend(&CDPFrame{
					Kind:         CDPFrameKind_CDP_FRAME_KIND_ERROR,
					ErrorMessage: reqErr.Error(),
				})
				return reqErr
			default:
			}
			if errors.Is(recvErr, io.EOF) {
				return nil
			}
			return recvErr
		}
		if frame.GetKind() == CDPFrameKind_CDP_FRAME_KIND_DATA {
			if verr := ValidateCDPFramePayload(frame.GetPayload()); verr != nil {
				cancelRelay()
				_ = remote.Close()
				_ = caller.MsgSend(&CDPFrame{
					Kind:         CDPFrameKind_CDP_FRAME_KIND_ERROR,
					ErrorMessage: verr.Error(),
				})
				return verr
			}
		}
		if sendErr := caller.MsgSend(frame); sendErr != nil {
			cancelRelay()
			_ = remote.Close()
			return sendErr
		}
	}
}
