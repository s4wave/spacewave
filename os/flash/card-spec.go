// Package os_flash prepares Spacewave OS install cards (in-app flasher and
// image export) with signed authorization, pinned signers, reusable bootstrap
// grant, and optional pre-filled Wi-Fi credentials.
package os_flash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// CardSpec describes the files written onto a Spacewave OS install card.
// A card never carries a Device identity key.
type CardSpec struct {
	// Signers holds the packed signers file pinned on first boot.
	Signers []byte
	// Authorization holds the signed image authorization (packedmsg).
	Authorization []byte
	// Grant holds the reusable bootstrap Space invite.
	Grant []byte
	// WifiSSID is an optional pre-filled Wi-Fi network name.
	WifiSSID string
	// WifiPSK is the passphrase for WifiSSID when set.
	WifiPSK string
}

// Validate checks that CardSpec carries required trust material and never
// embeds a private Device identity key.
func (c *CardSpec) Validate() error {
	// Require signers, authorization, and bootstrap grant.
	if c == nil {
		return errors.New("flash: card spec cannot be nil")
	}
	if len(c.Signers) == 0 {
		return errors.New("flash: signers are required")
	}
	if len(c.Authorization) == 0 {
		return errors.New("flash: image authorization is required")
	}
	if len(c.Grant) == 0 {
		return errors.New("flash: bootstrap grant is required")
	}
	if c.WifiPSK != "" && strings.TrimSpace(c.WifiSSID) == "" {
		return errors.New("flash: wifi SSID is required when wifi PSK is set")
	}

	// Refuse a line break, which would add another setting to wifi.conf.
	if strings.ContainsAny(c.WifiSSID+c.WifiPSK, "\r\n") {
		return errors.New("flash: wifi SSID and PSK cannot contain a line break")
	}
	return nil
}

// WriteCard writes signers, grant, optional wifi.conf, and authorization (last)
// into targetDir, ensuring no Device key file exists on the card.
func WriteCard(targetDir string, spec *CardSpec) error {
	// Validate inputs and ensure the card directory exists.
	if err := spec.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil { //nolint:gosec // flash target dir
		return err
	}
	if _, err := os.Stat(filepath.Join(targetDir, "device.key")); err == nil {
		return errors.New("flash: refusing to write card containing a Device identity key")
	}

	// Write signers, grant, optional Wi-Fi config, and authorization last.
	if err := os.WriteFile(filepath.Join(targetDir, "signers"), spec.Signers, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(targetDir, "grant"), spec.Grant, 0o600); err != nil {
		return err
	}
	if strings.TrimSpace(spec.WifiSSID) != "" {
		wifiConf := "ssid=" + spec.WifiSSID + "\npsk=" + spec.WifiPSK + "\n"
		if err := os.WriteFile(filepath.Join(targetDir, "wifi.conf"), []byte(wifiConf), 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(targetDir, "authorization"), spec.Authorization, 0o600)
}
