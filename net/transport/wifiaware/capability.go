package wifiaware

import (
	"context"
	"runtime"

	"github.com/pkg/errors"
)

// AvailabilityReason classifies why Wi-Fi Aware is or is not available on this
// host.
type AvailabilityReason int

const (
	// AvailabilityReasonUnknown means availability has not been classified.
	AvailabilityReasonUnknown AvailabilityReason = iota
	// AvailabilityReasonAvailable means Wi-Fi Aware is supported and usable.
	AvailabilityReasonAvailable
	// AvailabilityReasonUnsupportedBrowser means the runtime is a web browser
	// without a Wi-Fi Aware API.
	AvailabilityReasonUnsupportedBrowser
	// AvailabilityReasonUnsupportedMacOS means macOS lacks native Wi-Fi Aware
	// support.
	AvailabilityReasonUnsupportedMacOS
	// AvailabilityReasonUnsupportedPlatform means this operating system lacks
	// a Wi-Fi Aware driver.
	AvailabilityReasonUnsupportedPlatform
	// AvailabilityReasonNoNANHardware means no Wi-Fi adapter on this Linux host
	// reports NL80211_IFTYPE_NAN support.
	AvailabilityReasonNoNANHardware
	// AvailabilityReasonNoSupplicant means the Linux wpa_supplicant NAN control
	// socket is unavailable.
	AvailabilityReasonNoSupplicant
	// AvailabilityReasonProbeFailed means probing the driver failed with an
	// unexpected error.
	AvailabilityReasonProbeFailed
)

// Capability describes whether Wi-Fi Aware nearby transport is usable on this
// host and the honest reason when it is unavailable.
type Capability struct {
	// Available reports whether Wi-Fi Aware can publish, subscribe, and open
	// NAN data paths.
	Available bool
	// Reason classifies availability or why Wi-Fi Aware is unavailable.
	Reason AvailabilityReason
	// Message is a concise, honest explanation when Available is false.
	Message string
}

// CapabilityProber is an optional Driver extension that reports a structured
// unavailability reason directly.
type CapabilityProber interface {
	// ProbeCapability reports whether Wi-Fi Aware is usable and why it is
	// unavailable when not.
	ProbeCapability(ctx context.Context) Capability
}

// ProbeCapability checks drv for Wi-Fi Aware support and returns a structured
// Capability with an honest platform-specific explanation when unavailable.
func ProbeCapability(ctx context.Context, drv Driver) Capability {
	// Use the platform default driver when the caller did not supply one.
	if drv == nil {
		drv = NewDefaultDriver(nil)
		defer func() { _ = drv.Close() }()
	}

	// Delegate to drivers that classify their own hardware or daemon state.
	if prober, ok := drv.(CapabilityProber); ok {
		return prober.ProbeCapability(ctx)
	}

	// Fall back to Available and map ErrUnsupported to an honest OS reason.
	return CapabilityFromError(drv.Available(ctx), runtime.GOOS)
}

// CapabilityFromError converts a Driver.Available result and target GOOS into a
// structured Capability.
func CapabilityFromError(err error, goos string) Capability {
	if err == nil {
		return Capability{
			Available: true,
			Reason:    AvailabilityReasonAvailable,
		}
	}
	if errors.Is(err, ErrUnsupported) {
		return UnsupportedCapabilityForGOOS(goos)
	}
	return Capability{
		Available: false,
		Reason:    AvailabilityReasonProbeFailed,
		Message:   err.Error(),
	}
}

// UnsupportedCapabilityForGOOS returns the honest unavailable Capability for
// goos when Wi-Fi Aware is not supported on that platform.
func UnsupportedCapabilityForGOOS(goos string) Capability {
	switch goos {
	case "js", "wasip1":
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonUnsupportedBrowser,
			Message:   "Wi-Fi Aware is not available in web browsers; use a pairing code or shared Wi-Fi.",
		}
	case "darwin":
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonUnsupportedMacOS,
			Message:   "Wi-Fi Aware is not supported on macOS; use shared Wi-Fi (LAN) or a pairing code.",
		}
	case "linux":
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonNoNANHardware,
			Message:   "No Wi-Fi Aware (NAN)-capable Wi-Fi adapter was detected on this Linux host.",
		}
	default:
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonUnsupportedPlatform,
			Message:   "Wi-Fi Aware is not supported on this platform; use shared Wi-Fi (LAN) or a pairing code.",
		}
	}
}
