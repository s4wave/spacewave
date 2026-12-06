package boot

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
)

// HotspotDriver controls the temporary on-device Wi-Fi setup hotspot or BLE
// provisioning advertiser started when a Machine boots without a working network.
type HotspotDriver interface {
	// StartHotspot brings up the temporary setup AP with the given SSID.
	StartHotspot(ssid string) error
	// StopHotspot tears down the temporary setup AP once network or enrollment succeeds.
	StopHotspot() error
}

// RecoveryController drives the Phase 16.4 on-device status screen, temporary
// Wi-Fi setup hotspot, and QR/pairing-code enrollment recovery state machine so
// a Machine never requires pulling its SD card to recover.
type RecoveryController struct {
	deviceID string
	hotspot  HotspotDriver
	out      io.Writer
	apActive bool
	screen   StatusScreen
}

// NewRecoveryController creates a controller starting in ScreenBooting for
// deviceID and revision.
func NewRecoveryController(deviceID, revision string, hotspot HotspotDriver, out io.Writer) *RecoveryController {
	// Initialize the status screen with the booting phase and deterministic code.
	return &RecoveryController{
		deviceID: deviceID,
		hotspot:  hotspot,
		out:      out,
		screen: StatusScreen{
			Phase:       ScreenBooting,
			Revision:    revision,
			PairingCode: derivePairingCode(deviceID),
		},
	}
}

// Screen returns a snapshot of the current rendered StatusScreen state.
func (c *RecoveryController) Screen() StatusScreen {
	// Return a value copy so callers cannot mutate internal controller state.
	return c.screen
}

// PairingURI returns the QR-encodable Spacewave pairing URI for on-screen
// enrollment recovery without pulling the SD card.
func (c *RecoveryController) PairingURI() string {
	// Format a compact URI carrying the device ID and short pairing code.
	return "spacewave://pair?device=" + c.deviceID + "&code=" + c.screen.PairingCode
}

// OnNetworkMissing transitions to ScreenNeedsNetwork, starts the temporary
// setup Wi-Fi hotspot, and renders setup instructions to the local screen.
func (c *RecoveryController) OnNetworkMissing() error {
	// Derive a short setup SSID and activate the temporary hotspot once.
	ssid := "Spacewave-Setup-" + shortDeviceTag(c.deviceID)
	c.screen.Phase = ScreenNeedsNetwork
	c.screen.Network = "offline"
	c.screen.HotspotSSID = ssid
	if c.hotspot != nil && !c.apActive {
		if err := c.hotspot.StartHotspot(ssid); err != nil {
			return err
		}
		c.apActive = true
	}
	return c.flush()
}

// OnNetworkConnected records network readiness, shuts down any temporary setup
// hotspot, and transitions to ScreenEnrolling with the on-screen pairing code.
func (c *RecoveryController) OnNetworkConnected(networkLabel string) error {
	// Stop the temporary setup AP now that a real network link is up.
	if err := c.stopHotspotIfActive(); err != nil {
		return err
	}
	c.screen.Phase = ScreenEnrolling
	c.screen.Network = networkLabel
	c.screen.HotspotSSID = ""
	return c.flush()
}

// OnGrantRefused transitions to ScreenGrantRefused while keeping the pairing
// code visible so the operator can recover enrollment without pulling the card.
func (c *RecoveryController) OnGrantRefused() error {
	// Display grant refusal with pairing recovery code and QR URI.
	c.screen.Phase = ScreenGrantRefused
	if c.screen.PairingCode == "" {
		c.screen.PairingCode = derivePairingCode(c.deviceID)
	}
	return c.flush()
}

// OnEnrolled shuts down any temporary setup hotspot, clears recovery prompts,
// and transitions the status screen to ScreenRunning.
func (c *RecoveryController) OnEnrolled(networkLabel string) error {
	// Ensure the temporary setup AP is shut down once enrolled.
	if err := c.stopHotspotIfActive(); err != nil {
		return err
	}
	c.screen.Phase = ScreenRunning
	if networkLabel != "" {
		c.screen.Network = networkLabel
	}
	c.screen.HotspotSSID = ""
	c.screen.PairingCode = ""
	return c.flush()
}

// OnRolledBack transitions the status screen to ScreenRolledBack with the
// operator-visible rollback reason.
func (c *RecoveryController) OnRolledBack(reason string) error {
	// Record rollback state and render the updated status card.
	c.screen.Phase = ScreenRolledBack
	c.screen.RollbackReason = reason
	return c.flush()
}

// RenderANSI formats StatusScreen with an ANSI screen clear suitable for a
// Linux framebuffer console (/dev/tty0) or serial terminal.
func (s *StatusScreen) RenderANSI() string {
	// Prepend ANSI clear-screen + cursor-home before the plain status lines.
	return "\x1b[2J\x1b[H" + s.Render()
}

// WriteFramebufferScreen renders screen to ttyPath (for example /dev/tty0),
// returning nil if the device node is absent in headless environments.
func WriteFramebufferScreen(ttyPath string, screen *StatusScreen) error {
	// Open the framebuffer console TTY and write the ANSI-formatted status card.
	f, err := os.OpenFile(ttyPath, os.O_WRONLY, 0) //nolint:gosec // explicit console TTY path
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, werr := io.WriteString(f, screen.RenderANSI())
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// stopHotspotIfActive tears down the setup hotspot when currently running.
func (c *RecoveryController) stopHotspotIfActive() error {
	// Delegate to the hotspot driver and clear the active flag.
	if c.hotspot != nil && c.apActive {
		if err := c.hotspot.StopHotspot(); err != nil {
			return err
		}
		c.apActive = false
	}
	return nil
}

// flush writes the rendered status screen to c.out when configured.
func (c *RecoveryController) flush() error {
	// Skip writing if no output sink is attached.
	if c.out == nil {
		return nil
	}
	_, err := io.WriteString(c.out, c.screen.Render())
	return err
}

// shortDeviceTag returns a 6-character uppercase suffix derived from deviceID.
func shortDeviceTag(deviceID string) string {
	// Hash deviceID so setup SSIDs stay short and printable.
	sum := sha256.Sum256([]byte(deviceID))
	return strings.ToUpper(hex.EncodeToString(sum[:3]))
}

// derivePairingCode derives a human-readable XXXX-XXXX pairing code from deviceID.
func derivePairingCode(deviceID string) string {
	// Format 4 bytes of SHA-256(deviceID) as two 4-character hex groups.
	sum := sha256.Sum256([]byte("pair:" + deviceID))
	raw := strings.ToUpper(hex.EncodeToString(sum[:4]))
	return raw[:4] + "-" + raw[4:8]
}
