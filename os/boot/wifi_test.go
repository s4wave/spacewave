package boot

import (
	"strings"
	"testing"
)

// TestParseAndFormatWifiConf verifies card wifi.conf parsing and
// wpa_supplicant.conf rendering.
func TestParseAndFormatWifiConf(t *testing.T) {
	// Parse a standard WPA-PSK wifi.conf block.
	cfg, ok := ParseWifiConf("ssid=StewartN\npsk=testpass123\n")
	if !ok || cfg.SSID != "StewartN" || cfg.PSK != "testpass123" {
		t.Fatalf("unexpected parsed wifi config: ok=%v cfg=%+v", ok, cfg)
	}

	// Render wpa_supplicant.conf and verify SSID and PSK lines.
	rendered := FormatWPASupplicantConf(cfg)
	if !strings.Contains(rendered, `ssid="StewartN"`) || !strings.Contains(rendered, `psk="testpass123"`) {
		t.Fatalf("unexpected wpa_supplicant.conf:\n%s", rendered)
	}
}
