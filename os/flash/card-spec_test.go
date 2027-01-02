package os_flash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteCardWithWifiAndNoDeviceKey verifies that WriteCard writes signers,
// grant, optional wifi.conf, and authorization, and refuses any card containing
// a Device identity key.
func TestWriteCardWithWifiAndNoDeviceKey(t *testing.T) {
	// Write a valid card with optional Wi-Fi pre-fill.
	dir := t.TempDir()
	spec := &CardSpec{
		Signers:       []byte("signer-peer-1\n"),
		Authorization: []byte("signed-auth"),
		Grant:         []byte("bootstrap-invite"),
		WifiSSID:      "GarageWiFi",
		WifiPSK:       "secret-pass",
	}
	if err := WriteCard(dir, spec); err != nil {
		t.Fatal(err)
	}
	wifi, err := os.ReadFile(filepath.Join(dir, "wifi.conf"))
	if err != nil || !strings.Contains(string(wifi), "ssid=GarageWiFi") {
		t.Fatalf("unexpected wifi.conf: %q err=%v", string(wifi), err)
	}

	// Refuse writing onto a directory that holds a Device identity key.
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "device.key"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteCard(badDir, spec); err == nil {
		t.Fatal("expected WriteCard to refuse a directory with device.key")
	}
}

// TestWriteCardRejectsWifiLineBreaks requires a Wi-Fi name or passphrase to
// add no further setting to wifi.conf.
func TestWriteCardRejectsWifiLineBreaks(t *testing.T) {
	for _, tc := range []struct{ name, ssid, psk string }{
		{name: "ssid", ssid: "Garage\nwifiaware_bootstrap=1", psk: "secret-pass"},
		{name: "psk", ssid: "Garage", psk: "secret-pass\r\nssid=Other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := WriteCard(t.TempDir(), &CardSpec{
				Signers:       []byte("signer-peer-1\n"),
				Authorization: []byte("signed-auth"),
				Grant:         []byte("bootstrap-invite"),
				WifiSSID:      tc.ssid,
				WifiPSK:       tc.psk,
			})
			if err == nil {
				t.Fatal("expected a line break to be refused")
			}
		})
	}
}
