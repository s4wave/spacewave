package boot

import "strings"

// ScreenPhase names the user-visible state shown on the on-device status screen.
type ScreenPhase string

const (
	// ScreenBooting indicates the system is starting.
	ScreenBooting ScreenPhase = "Booting"
	// ScreenNeedsNetwork indicates no working network; setup hotspot/BLE is active.
	ScreenNeedsNetwork ScreenPhase = "Needs network"
	// ScreenEnrolling indicates the machine is waiting for Space approval.
	ScreenEnrolling ScreenPhase = "Waiting to enroll"
	// ScreenGrantRefused indicates the bootstrap grant expired or was refused.
	ScreenGrantRefused ScreenPhase = "Grant refused"
	// ScreenRunning indicates the machine is healthy and running.
	ScreenRunning ScreenPhase = "Running"
	// ScreenRolledBack indicates a trial failed and the last good OS booted.
	ScreenRolledBack ScreenPhase = "Rolled back"
)

// StatusScreen holds the state rendered to the local framebuffer/console
// screen by spacewave-init (Phase 16.4).
type StatusScreen struct {
	// Phase is the current user-visible machine state.
	Phase ScreenPhase
	// Revision identifies the currently booted OS revision.
	Revision string
	// Network describes the active network interface or Wi-Fi status.
	Network string
	// HotspotSSID is the temporary Wi-Fi setup hotspot name when NeedsNetwork.
	HotspotSSID string
	// PairingCode is the short pairing code / QR payload for on-screen enrollment.
	PairingCode string
	// RollbackReason explains why the last trial revision rolled back.
	RollbackReason string
}

// Render formats StatusScreen into plain, scannable lines for a local monitor
// or serial console.
func (s *StatusScreen) Render() string {
	// Always show header, state, revision, and network status.
	var b strings.Builder
	b.WriteString("Spacewave OS\n")
	b.WriteString("State:    " + string(s.Phase) + "\n")
	if s.Revision != "" {
		b.WriteString("Revision: " + s.Revision + "\n")
	}
	if s.Network != "" {
		b.WriteString("Network:  " + s.Network + "\n")
	}

	// Render recovery guidance for Wi-Fi setup, pairing, or rollback.
	if s.Phase == ScreenNeedsNetwork && s.HotspotSSID != "" {
		b.WriteString("Setup:    Connect to Wi-Fi \"" + s.HotspotSSID + "\" to configure network\n")
	}
	if (s.Phase == ScreenEnrolling || s.Phase == ScreenGrantRefused) && s.PairingCode != "" {
		b.WriteString("Pair:     Enter or scan code " + s.PairingCode + " in Spacewave (no card pull needed)\n")
	}
	if s.Phase == ScreenRolledBack && s.RollbackReason != "" {
		b.WriteString("Reason:   " + s.RollbackReason + "\n")
	}
	return b.String()
}
