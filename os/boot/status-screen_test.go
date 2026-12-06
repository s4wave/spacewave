package boot

import (
	"strings"
	"testing"
)

// TestStatusScreenRender verifies that the on-device status screen renders
// Wi-Fi setup hotspot, QR/pairing code recovery, and rollback reasons cleanly.
func TestStatusScreenRender(t *testing.T) {
	// NeedsNetwork displays temporary setup hotspot instructions.
	netScreen := (&StatusScreen{
		Phase:       ScreenNeedsNetwork,
		Revision:    "rev-42",
		Network:     "offline",
		HotspotSSID: "Spacewave-Setup-A1B2",
	}).Render()
	if !strings.Contains(netScreen, "Spacewave-Setup-A1B2") {
		t.Fatalf("missing hotspot instructions: %q", netScreen)
	}

	// GrantRefused displays pairing code recovery without pulling the SD card.
	pairScreen := (&StatusScreen{
		Phase:       ScreenGrantRefused,
		Revision:    "rev-42",
		PairingCode: "PAIR-9482",
	}).Render()
	if !strings.Contains(pairScreen, "PAIR-9482") || !strings.Contains(pairScreen, "no card pull needed") {
		t.Fatalf("missing pairing recovery: %q", pairScreen)
	}

	// RolledBack displays the rollback reason.
	rbScreen := (&StatusScreen{
		Phase:          ScreenRolledBack,
		Revision:       "rev-41",
		RollbackReason: "trial rev-42 timed out before daemon health",
	}).Render()
	if !strings.Contains(rbScreen, "trial rev-42 timed out") {
		t.Fatalf("missing rollback reason: %q", rbScreen)
	}
}
