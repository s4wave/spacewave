package wifiaware

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// customProberDriver tests the CapabilityProber extension hook on ProbeCapability.
type customProberDriver struct {
	Driver
	cap Capability
}

// ProbeCapability returns the test's configured Capability.
func (d customProberDriver) ProbeCapability(context.Context) Capability {
	return d.cap
}

// TestProbeCapabilitySimulatedDriverAvailable verifies that SimDriver reports
// Wi-Fi Aware as available with no unavailability message.
func TestProbeCapabilitySimulatedDriverAvailable(t *testing.T) {
	// Probe a simulated NAN driver.
	radio := NewSimRadio()
	drv := radio.NewDriver("peer-a")
	t.Cleanup(func() { _ = drv.Close() })
	cap := ProbeCapability(t.Context(), drv)

	// Confirm the capability is available and carries no error text.
	if !cap.Available {
		t.Fatalf("Available = false, want true (reason=%v msg=%q)", cap.Reason, cap.Message)
	}
	if cap.Reason != AvailabilityReasonAvailable {
		t.Fatalf("Reason = %v, want %v", cap.Reason, AvailabilityReasonAvailable)
	}
	if cap.Message != "" {
		t.Fatalf("Message = %q, want empty", cap.Message)
	}
}

// TestCapabilityFromErrorHonestPlatformReasons verifies honest unavailable
// reasons for macOS, browser, Linux without NAN hardware, other OSes, and probe errors.
func TestCapabilityFromErrorHonestPlatformReasons(t *testing.T) {
	// Define expected capability classifications across target platforms.
	cases := []struct {
		name        string
		err         error
		goos        string
		wantAvail   bool
		wantReason  AvailabilityReason
		wantContain string
	}{
		{
			name:       "available",
			err:        nil,
			goos:       "linux",
			wantAvail:  true,
			wantReason: AvailabilityReasonAvailable,
		},
		{
			name:        "macos_unsupported",
			err:         ErrUnsupported,
			goos:        "darwin",
			wantAvail:   false,
			wantReason:  AvailabilityReasonUnsupportedMacOS,
			wantContain: "macOS",
		},
		{
			name:        "browser_unsupported",
			err:         ErrUnsupported,
			goos:        "js",
			wantAvail:   false,
			wantReason:  AvailabilityReasonUnsupportedBrowser,
			wantContain: "browser",
		},
		{
			name:        "linux_no_nan_hardware",
			err:         ErrUnsupported,
			goos:        "linux",
			wantAvail:   false,
			wantReason:  AvailabilityReasonNoNANHardware,
			wantContain: "NAN",
		},
		{
			name:        "windows_unsupported",
			err:         ErrUnsupported,
			goos:        "windows",
			wantAvail:   false,
			wantReason:  AvailabilityReasonUnsupportedPlatform,
			wantContain: "not supported",
		},
		{
			name:        "unexpected_probe_error",
			err:         errors.New("netlink permission denied"),
			goos:        "linux",
			wantAvail:   false,
			wantReason:  AvailabilityReasonProbeFailed,
			wantContain: "netlink permission denied",
		},
	}

	// Verify each platform/error combination produces the expected honest state.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Verify capability classification matches the platform expectation.
			got := CapabilityFromError(tc.err, tc.goos)
			if got.Available != tc.wantAvail {
				t.Fatalf("Available = %v, want %v", got.Available, tc.wantAvail)
			}
			if got.Reason != tc.wantReason {
				t.Fatalf("Reason = %v, want %v", got.Reason, tc.wantReason)
			}
			if tc.wantContain != "" && !strings.Contains(got.Message, tc.wantContain) {
				t.Fatalf("Message = %q, want substring %q", got.Message, tc.wantContain)
			}
		})
	}
}

// TestProbeCapabilityCustomProber verifies ProbeCapability delegates to
// drivers implementing CapabilityProber.
func TestProbeCapabilityCustomProber(t *testing.T) {
	// Wrap a driver that reports missing wpa_supplicant explicitly.
	want := Capability{
		Available: false,
		Reason:    AvailabilityReasonNoSupplicant,
		Message:   "wpa_supplicant NAN control socket is not available on this Linux host.",
	}
	got := ProbeCapability(t.Context(), customProberDriver{cap: want})
	if got != want {
		t.Fatalf("ProbeCapability = %+v, want %+v", got, want)
	}
}
