//go:build !tinygo

package transport

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/pkg/errors"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/webrtc"
	"github.com/s4wave/spacewave/net/transport/websocket"
	"github.com/sirupsen/logrus"
)

// sessionTransportFactories supplies the native session transport controllers.
func sessionTransportFactories(b bus.Bus) []controller.Factory {
	return []controller.Factory{
		websocket.NewFactory(b),
		webrtc.NewFactory(b),
	}
}

// startWebRTCControllers starts authenticated signaling and its WebRTC transport.
func (t *SessionTransport) startWebRTCControllers(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
) (*transport_controller.Controller, func(), error) {
	// Skip WebRTC entirely when no signaling endpoint is configured.
	if t.signalingURL == "" {
		return nil, nil, nil
	}

	// Reject a malformed endpoint before starting the signaling controller.
	if _, err := signalWebSocketURL(t.signalingURL, ""); err != nil {
		return nil, nil, err
	}

	// Refresh the short-lived ticket before each signaling connection attempt,
	// once the gate says the server admits this peer. Signaling connects in
	// the background: an unreachable endpoint retries without delaying
	// readiness, and a rejected session identity fails the transport.
	le.Debug("connecting to signaling")
	sigCtrl := newWSSignalingCtrl(le, b, func(ctx context.Context) (string, error) {
		// Wait until the server admits this peer before asking for a ticket.
		if t.signalingGate != nil {
			if err := t.signalingGate(ctx); err != nil {
				return "", err
			}
		}

		// Acquire the ticket and build the WebSocket URL that carries it.
		ticket, err := acquireSignalTicket(ctx, t.signalingURL, t.sessionKey, t.peerID, t.signingEnvPfx, &t.clock, &t.keyUploads)
		if errors.Is(err, errSignalTicketUnauthorized) {
			t.fail(err)
		}
		if err != nil {
			return "", err
		}
		return signalWebSocketURL(t.signalingURL, ticket)
	}, t.sessionKey, "webrtc", t.peerID)
	sigCtrl.pingInterval = t.signalingPingInterval
	sigCtrl.pingTimeout = t.signalingPingTimeout
	sigCtrl.retryDelay = t.signalingRetryDelay
	if _, err := b.AddController(ctx, sigCtrl, nil); err != nil {
		return nil, nil, err
	}

	// Keep the transport reference alive for the session transport lifetime.
	rtcCtrl, _, rtcRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx, b,
		resolver.NewLoadControllerWithConfig(&webrtc.Config{
			SignalingId: "webrtc",
			WebRtc: &webrtc.WebRtcConfig{
				IceServers: []*webrtc.IceServerConfig{
					{Urls: []string{"stun:stun.l.google.com:19302"}},
				},
			},
			AllPeers: true,
		}),
		nil,
	)
	if err != nil {
		return nil, nil, err
	}

	// Log readiness and return the transport with its release.
	le.Debug("signaling and webrtc controllers started")
	return rtcCtrl, rtcRef.Release, nil
}
