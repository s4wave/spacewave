package boot

import (
	"os"
	"strings"
)

// WifiConfig holds the SSID and optional passphrase parsed from a Spacewave OS
// install card's wifi.conf file.
type WifiConfig struct {
	// SSID is the Wi-Fi network name.
	SSID string
	// PSK is the WPA2/WPA3 passphrase (empty for open networks).
	PSK string
}

// ParseWifiConf parses key=value lines ("ssid=..." and "psk=...") from raw.
func ParseWifiConf(raw string) (WifiConfig, bool) {
	// Scan line by line for ssid and psk keys.
	var cfg WifiConfig
	for _, line := range strings.Split(raw, "\n") {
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
		}
	}
	return cfg, cfg.SSID != ""
}

// FormatWPASupplicantConf renders a wpa_supplicant.conf body for cfg.
func FormatWPASupplicantConf(cfg WifiConfig) string {
	// Emit a standard WPA-PSK or open-network block with escaped quotes.
	esc := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		return strings.ReplaceAll(s, `"`, `\"`)
	}
	var b strings.Builder
	b.WriteString("ctrl_interface=/var/run/wpa_supplicant\nupdate_config=1\nnetwork={\n")
	b.WriteString("    ssid=\"" + esc(cfg.SSID) + "\"\n")
	if cfg.PSK != "" {
		b.WriteString("    psk=\"" + esc(cfg.PSK) + "\"\n")
	} else {
		b.WriteString("    key_mgmt=NONE\n")
	}
	b.WriteString("}\n")
	return b.String()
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
