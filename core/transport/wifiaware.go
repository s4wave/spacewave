package transport

import (
	"context"
	"net"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// wifiawarePeerDialer adapts a running Wi-Fi Aware transport controller to
// wifiaware.PeerDialer.
type wifiawarePeerDialer struct {
	ctrl *transport_controller.Controller
}

// DialPeerAddr dials peerID at address on the underlying Wi-Fi Aware controller.
func (d wifiawarePeerDialer) DialPeerAddr(ctx context.Context, peerID peer.ID, address string) (link.Link, error) {
	return d.ctrl.DialPeerAddr(ctx, peerID, &dialer.DialerOpts{Address: address})
}

// startWiFiAwareAsync probes Wi-Fi Aware support and attaches the PathLocal
// transport controller and rotating-HMAC discovery in the background so
// SessionTransport.Ready() is never blocked by hardware checks or ErrUnsupported.
func (t *SessionTransport) startWiFiAwareAsync(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
) func() {
	runCtx, cancel := context.WithCancel(ctx)
	go t.runWiFiAware(runCtx, le, b)
	return cancel
}

// runWiFiAware runs the Wi-Fi Aware transport controller and discovery loop
// until ctx ends, degrading cleanly when the driver reports ErrUnsupported.
func (t *SessionTransport) runWiFiAware(ctx context.Context, le *logrus.Entry, b bus.Bus) {
	// Resolve the driver and probe platform support without blocking startup.
	drv := t.wifiAwareDriver
	ownsDriver := false
	if drv == nil {
		drv = wifiaware.NewDefaultDriver(le)
		ownsDriver = true
	}
	if ownsDriver {
		defer func() { _ = drv.Close() }()
	}
	if err := drv.Available(ctx); err != nil {
		if errors.Is(err, wifiaware.ErrUnsupported) {
			le.Debug("wi-fi aware unavailable on this host")
		} else if ctx.Err() == nil {
			le.WithError(err).Warn("wi-fi aware availability check failed")
		}
		return
	}

	// Build the Wi-Fi Aware transport controller gated by AuthorizeLink.
	waCtrl, err := wifiaware.NewController(le, b, &wifiaware.Config{
		TransportPeerID: t.peerID,
		Driver:          drv,
		PacketOpts:      t.wifiAwarePacketOpts,
	}, transport_controller.WithPeerAdmission(t.AdmitLink, t.AuthorizeLink))
	if err != nil {
		le.WithError(err).Warn("build wi-fi aware controller failed")
		return
	}

	// Run the transport controller and expose its PathLocal links to Reauthorize.
	t.addLinkController(waCtrl)
	defer t.removeLinkController(waCtrl)
	exited := make(chan error, 1)
	go func() {
		err := b.ExecuteController(ctx, waCtrl)
		if err != nil && ctx.Err() == nil {
			le.WithError(err).Warn("wi-fi aware transport stopped")
		}
		exited <- err
	}()

	// Wait for the bound NAN PacketConn port before starting discovery.
	port, err := awaitWiFiAwareListenPort(ctx, waCtrl, exited)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, wifiaware.ErrUnsupported) {
			le.WithError(err).Warn("wi-fi aware transport failed to bind")
		}
		return
	}

	// Run rotating-HMAC NAN discovery when a RendezvousSet is configured.
	if t.rendezvousSet != nil {
		disc := wifiaware.NewDiscoveryController(
			le,
			drv,
			t.rendezvousSet,
			t.peerID,
			port,
			wifiawarePeerDialer{ctrl: waCtrl},
			t,
		)
		if t.wifiAwareDialCooldown > 0 {
			disc.SetDialCooldown(t.wifiAwareDialCooldown)
		}
		if err := disc.Execute(ctx); err != nil && ctx.Err() == nil {
			le.WithError(err).Warn("wi-fi aware discovery stopped")
		}
		return
	}

	// Keep the controller alive until ctx ends or the controller exits.
	select {
	case <-ctx.Done():
	case <-exited:
	}
}

// awaitWiFiAwareListenPort waits for waCtrl to bind its NAN PacketConn and
// returns the bound UDP port.
func awaitWiFiAwareListenPort(
	ctx context.Context,
	waCtrl *transport_controller.Controller,
	exited <-chan error,
) (uint16, error) {
	// Wait for GetTransport concurrently with controller exit.
	bound := make(chan transport.Transport, 1)
	go func() {
		if tpt, err := waCtrl.GetTransport(ctx); err == nil {
			bound <- tpt
		}
	}()
	select {
	case tpt := <-bound:
		addrHolder, ok := tpt.(interface{ LocalAddr() net.Addr })
		if !ok {
			return 0, errors.New("wi-fi aware transport has no local address")
		}
		ua, ok := addrHolder.LocalAddr().(*net.UDPAddr)
		if !ok || ua.Port <= 0 || ua.Port > 65535 {
			return 0, errors.Errorf("unexpected wi-fi aware local address %v", addrHolder.LocalAddr())
		}
		return uint16(ua.Port), nil //nolint:gosec // bounds checked above.
	case err := <-exited:
		if err == nil {
			err = errors.New("wi-fi aware transport exited")
		}
		return 0, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// WiFiAwareDriver returns the configured Wi-Fi Aware driver override, or nil
// when the transport uses the platform default driver.
func (t *SessionTransport) WiFiAwareDriver() wifiaware.Driver {
	return t.wifiAwareDriver
}

// NearbyTransportCapability probes whether Wi-Fi Aware nearby transport is
// available on this transport's driver and returns the honest reason when not.
func (t *SessionTransport) NearbyTransportCapability(ctx context.Context) wifiaware.Capability {
	// Probe the configured override driver when present.
	if t.wifiAwareDriver != nil {
		return wifiaware.ProbeCapability(ctx, t.wifiAwareDriver)
	}

	// Fall back to the platform default driver and close it after probing.
	drv := wifiaware.NewDefaultDriver(t.le)
	defer func() { _ = drv.Close() }()
	return wifiaware.ProbeCapability(ctx, drv)
}

// WithWiFiAwareCooldown overrides the Wi-Fi Aware discovery per-handle dial
// cooldown duration. Intended for tests exercising fast range-drop recovery.
func WithWiFiAwareCooldown(d time.Duration) SessionTransportOption {
	return func(t *SessionTransport) {
		t.wifiAwareDialCooldown = d
	}
}

var (
	// _ is a type assertion.
	_ wifiaware.PeerDialer = wifiawarePeerDialer{}
	// _ is a type assertion.
	_ wifiaware.LinkedPeers = (*SessionTransport)(nil)
)
