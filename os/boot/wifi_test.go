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
	if !strings.Contains(rendered, "ssid=\"StewartN\"") || !strings.Contains(rendered, "psk=\"testpass123\"") {
		t.Fatalf("unexpected wpa_supplicant.conf:\n%s", rendered)
	}
	if cfg.WiFiAwareBootstrap {
		t.Fatal("expected WiFiAwareBootstrap to default to false when omitted")
	}
}

// TestParseWifiConfWiFiAwareBootstrapOptIn verifies that wifiaware_bootstrap=1
// opts into the interactive Wi-Fi Aware bootstrap beacon even without an SSID.
func TestParseWifiConfWiFiAwareBootstrapOptIn(t *testing.T) {
	// Parse a routerless card config that opts in to Wi-Fi Aware bootstrap only.
	cfg, hasStation := ParseWifiConf("wifiaware_bootstrap=1\n")
	if hasStation {
		t.Fatal("expected hasStation=false when ssid is omitted")
	}
	if !cfg.WiFiAwareBootstrap {
		t.Fatal("expected WiFiAwareBootstrap=true for wifiaware_bootstrap=1")
	}

	// Verify explicit 0/false keeps Wi-Fi Aware bootstrap disabled.
	disabled, _ := ParseWifiConf("ssid=LabNet\nwifiaware_bootstrap=0\n")
	if disabled.WiFiAwareBootstrap {
		t.Fatal("expected WiFiAwareBootstrap=false for wifiaware_bootstrap=0")
	}
}

// TestFormatWPASupplicantConfKeepsCredentialBytes verifies that quotes and
// backslashes reach wpa_supplicant unchanged and a raw key is not quoted.
func TestFormatWPASupplicantConfKeepsCredentialBytes(t *testing.T) {
	// Render a network whose name and passphrase hold both characters.
	rendered := FormatWPASupplicantConf(WifiConfig{SSID: `Bob's "5\G"`, PSK: `pa\ss"word`})
	for _, want := range []string{"    ssid=\"Bob's \"5\\G\"\"\n", "    psk=\"pa\\ss\"word\"\n"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %q in:\n%s", want, rendered)
		}
	}

	// Render a raw 256-bit key.
	key := strings.Repeat("0a", 32)
	rendered = FormatWPASupplicantConf(WifiConfig{SSID: "lab", PSK: key})
	if !strings.Contains(rendered, "    psk="+key+"\n") {
		t.Fatalf("raw key is quoted:\n%s", rendered)
	}
}
