package boot

import (
	"bytes"
	"strings"
	"testing"
)

// fakeHotspot records hotspot start/stop transitions for unit tests.
type fakeHotspot struct {
	startedSSID string
	active      bool
	stopCount   int
}

func (f *fakeHotspot) StartHotspot(ssid string) error {
	f.startedSSID = ssid
	f.active = true
	return nil
}

func (f *fakeHotspot) StopHotspot() error {
	f.active = false
	f.stopCount++
	return nil
}

// TestRecoveryControllerLifecycle verifies the full Phase 16.4 recovery flow:
// missing network -> setup hotspot -> network up (hotspot stopped) -> grant
// refused (QR/pairing code shown) -> enrolled (running, hotspot off).
func TestRecoveryControllerLifecycle(t *testing.T) {
	// Start in booting state and transition to missing network.
	var out bytes.Buffer
	ap := &fakeHotspot{}
	rc := NewRecoveryController("dev-steamdeck-01", "rev-42", ap, &out)
	if err := rc.OnNetworkMissing(); err != nil {
		t.Fatalf("OnNetworkMissing failed: %v", err)
	}
	if !ap.active || !strings.HasPrefix(ap.startedSSID, "Spacewave-Setup-") {
		t.Fatalf("expected active setup hotspot, got active=%v ssid=%q", ap.active, ap.startedSSID)
	}
	if !strings.Contains(out.String(), ap.startedSSID) {
		t.Fatalf("expected hotspot SSID in rendered screen:\n%s", out.String())
	}

	// Connecting to network must stop the temporary setup hotspot automatically.
	out.Reset()
	if err := rc.OnNetworkConnected("wlan0 (192.168.1.40)"); err != nil {
		t.Fatalf("OnNetworkConnected failed: %v", err)
	}
	if ap.active || ap.stopCount != 1 {
		t.Fatalf("expected hotspot stopped after network connect, active=%v stops=%d", ap.active, ap.stopCount)
	}

	// Grant refusal must show the pairing code and QR URI without card pull.
	out.Reset()
	if err := rc.OnGrantRefused(); err != nil {
		t.Fatalf("OnGrantRefused failed: %v", err)
	}
	if !strings.Contains(rc.PairingURI(), "spacewave://pair?device=dev-steamdeck-01&code=") {
		t.Fatalf("unexpected pairing URI: %s", rc.PairingURI())
	}
	if !strings.Contains(out.String(), "no card pull needed") {
		t.Fatalf("expected pairing guidance on grant refusal:\n%s", out.String())
	}

	// Enrollment must move to Running and clear the pairing code.
	out.Reset()
	if err := rc.OnEnrolled("wlan0 (192.168.1.40)"); err != nil {
		t.Fatalf("OnEnrolled failed: %v", err)
	}
	if rc.Screen().Phase != ScreenRunning || rc.Screen().PairingCode != "" {
		t.Fatalf("expected ScreenRunning with cleared pairing code, got %+v", rc.Screen())
	}
}
