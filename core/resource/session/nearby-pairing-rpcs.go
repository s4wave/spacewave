package resource_session

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// SetWiFiAwareDriver overrides the Wi-Fi Aware driver used by this
// SessionResource for capability probes and nearby pairing RPCs. Passing nil
// restores lookup from SessionTransport or the platform default driver.
func (r *SessionResource) SetWiFiAwareDriver(drv wifiaware.Driver) {
	r.nearbyMu.Lock()
	r.wifiAwareDriver = drv
	r.nearbyMu.Unlock()
}

// resolveWiFiAwareDriver returns the Wi-Fi Aware driver for this Session and
// an optional release callback that callers must invoke once done.
func (r *SessionResource) resolveWiFiAwareDriver(ctx context.Context) (wifiaware.Driver, func()) {
	// Prefer an explicitly injected driver override (e.g., simulated radio in tests).
	r.nearbyMu.Lock()
	override := r.wifiAwareDriver
	r.nearbyMu.Unlock()
	if override != nil {
		return override, nil
	}

	// Reuse the driver attached to the running SessionTransport when configured.
	if r.b != nil && r.session.GetPeerId() != "" {
		st, releaseST, err := transport.ResolveSessionTransport(ctx, r.b, r.session.GetPeerId(), nil)
		if err == nil && st != nil {
			if drv := st.WiFiAwareDriver(); drv != nil {
				return drv, releaseST
			}
			releaseST()
		}
	}

	// Fall back to the platform default driver, closing it when released.
	drv := wifiaware.NewDefaultDriver(r.le)
	return drv, func() { _ = drv.Close() }
}

// probeNearbyTransportCapability checks Wi-Fi Aware availability for this
// Session and converts the result into the protobuf capability message.
func (r *SessionResource) probeNearbyTransportCapability(ctx context.Context) *s4wave_session.NearbyTransportCapability {
	drv, release := r.resolveWiFiAwareDriver(ctx)
	if release != nil {
		defer release()
	}
	return nearbyCapabilityToProto(wifiaware.ProbeCapability(ctx, drv))
}

// nearbyCapabilityToProto maps a wifiaware.Capability onto its protobuf wire shape.
func nearbyCapabilityToProto(cap wifiaware.Capability) *s4wave_session.NearbyTransportCapability {
	// Return available capability with no unavailable reason.
	if cap.Available {
		return &s4wave_session.NearbyTransportCapability{
			Available: true,
		}
	}

	// Map each unavailable reason to its typed proto enum value.
	reason := s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_UNKNOWN
	switch cap.Reason {
	case wifiaware.AvailabilityReasonUnsupportedBrowser:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_UNSUPPORTED_BROWSER
	case wifiaware.AvailabilityReasonUnsupportedMacOS:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_UNSUPPORTED_MACOS
	case wifiaware.AvailabilityReasonUnsupportedPlatform:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_UNSUPPORTED_PLATFORM
	case wifiaware.AvailabilityReasonNoNANHardware:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_NO_NAN_HARDWARE
	case wifiaware.AvailabilityReasonNoSupplicant:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_NO_SUPPLICANT
	case wifiaware.AvailabilityReasonProbeFailed:
		reason = s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_PROBE_FAILED
	}
	return &s4wave_session.NearbyTransportCapability{
		Available:          false,
		UnavailableReason:  reason,
		UnavailableMessage: cap.Message,
	}
}

// StartNearbyPairing starts an explicit, user-gated Wi-Fi Aware pairing beacon
// and feeds the resulting PathLocal link into the Session's pairing engine.
func (r *SessionResource) StartNearbyPairing(
	ctx context.Context,
	req *s4wave_session.StartNearbyPairingRequest,
) (*s4wave_session.StartNearbyPairingResponse, error) {
	// Refuse nearby pairing while the Session is locked.
	if r.session.GetPrivKey() == nil {
		return nil, errors.New("session is locked")
	}

	// Enforce the 10-minute upper bound on explicit pairing beacons.
	timeout := wifiaware.PairingBeaconTimeout
	if secs := req.GetTimeoutSeconds(); secs > 0 {
		timeout = time.Duration(secs) * time.Second
		if timeout > wifiaware.PairingBeaconTimeout {
			return nil, errors.Errorf("timeout_seconds must not exceed %d", int(wifiaware.PairingBeaconTimeout/time.Second))
		}
	}

	// Resolve the pairing engine for the mounted Session.
	engine, err := r.getPairingEngine()
	if err != nil {
		return nil, err
	}

	// Resolve the Wi-Fi Aware driver and fail fast with an honest reason when unavailable.
	drv, release := r.resolveWiFiAwareDriver(ctx)
	cap := wifiaware.ProbeCapability(ctx, drv)
	if !cap.Available {
		if release != nil {
			release()
		}
		if cap.Message != "" {
			return nil, errors.New(cap.Message)
		}
		return nil, wifiaware.ErrUnsupported
	}

	// Start the background beacon; WatchPairingStatus tracks progress reactively.
	if err := engine.StartNearbyAsync(
		ctx,
		drv,
		req.GetOffering(),
		req.GetOfferCurrentAccount(),
		req.GetLabel(),
		timeout,
		release,
	); err != nil {
		return nil, err
	}
	return &s4wave_session.StartNearbyPairingResponse{}, nil
}

// CancelNearbyPairing stops any active nearby pairing beacon or pairing
// exchange and returns WatchPairingStatus to IDLE.
func (r *SessionResource) CancelNearbyPairing(
	_ context.Context,
	_ *s4wave_session.CancelNearbyPairingRequest,
) (*s4wave_session.CancelNearbyPairingResponse, error) {
	// Resolve the pairing engine and clear any active nearby beacon or exchange.
	engine, err := r.getPairingEngine()
	if err != nil {
		return nil, err
	}
	engine.Clear()
	return &s4wave_session.CancelNearbyPairingResponse{}, nil
}
