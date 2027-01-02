package boot

import (
	"encoding/hex"
	"os"
	"strings"
)

// WifiConfig holds the SSID, optional passphrase, and opt-in interactive
// Wi-Fi Aware bootstrap flag parsed from a Spacewave OS install card's
// wifi.conf file.
type WifiConfig struct {
	// SSID is the Wi-Fi network name.
	SSID string
	// PSK is the WPA2/WPA3 passphrase (empty for open networks).
	PSK string
	// WiFiAwareBootstrap enables the opt-in interactive Wi-Fi Aware nearby
	// pairing beacon on first boot when set to 1 or true.
	WiFiAwareBootstrap bool
}

// ParseWifiConf parses key=value lines ("ssid=..." and "psk=...") from raw.
func ParseWifiConf(raw string) (WifiConfig, bool) {
	// Scan line by line for ssid and psk keys.
	var cfg WifiConfig
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "ssid":
			cfg.SSID = strings.TrimSpace(v)
		case "psk":
			cfg.PSK = strings.TrimSpace(v)
		case "wifiaware_bootstrap":
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "1", "true", "yes", "on":
				cfg.WiFiAwareBootstrap = true
			}
		}
	}
	return cfg, cfg.SSID != ""
}

// FormatWPASupplicantConf renders a wpa_supplicant.conf body for cfg.
func FormatWPASupplicantConf(cfg WifiConfig) string {
	// Name the network; wpa_supplicant takes the bytes between the first and
	// last quote as they are, so a quote or backslash stays unescaped.
	var b strings.Builder
	b.WriteString("ctrl_interface=/var/run/wpa_supplicant\nupdate_config=1\nnetwork={\n")
	b.WriteString("    ssid=\"" + cfg.SSID + "\"\n")

	// Write a raw 256-bit key bare, a passphrase in quotes, or an open network.
	switch {
	case isRawPSK(cfg.PSK):
		b.WriteString("    psk=" + cfg.PSK + "\n")
	case cfg.PSK != "":
		b.WriteString("    psk=\"" + cfg.PSK + "\"\n")
	default:
		b.WriteString("    key_mgmt=NONE\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// isRawPSK reports whether psk is a 256-bit key in hex, which is one digit
// longer than any passphrase.
func isRawPSK(psk string) bool {
	key, err := hex.DecodeString(psk)
	return err == nil && len(key) == 32
}

// LoadWifiConfFile reads and parses path if it exists.
func LoadWifiConfFile(path string) (WifiConfig, bool) {
	// Ignore missing files; wifi.conf is optional on install cards.
	raw, err := os.ReadFile(path) //nolint:gosec // boot card wifi.conf path
	if err != nil {
		return WifiConfig{}, false
	}
	return ParseWifiConf(string(raw))
}
