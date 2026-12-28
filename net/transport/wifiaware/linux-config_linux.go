//go:build linux

package wifiaware

import (
	"time"
)

// LinuxConfig configures the Linux nl80211 / wpa_supplicant Wi-Fi Aware driver.
type LinuxConfig struct {
	// ControlSocketPath overrides the wpa_supplicant UNIX datagram control
	// socket path (e.g. /var/run/wpa_supplicant/wlan0). When empty, standard
	// runtime directories are probed.
	ControlSocketPath string
	// DataInterface is the NAN Data Interface name (default "nan0").
	DataInterface string
	// ControlTimeout bounds wpa_supplicant command/reply exchanges.
	ControlTimeout time.Duration
}
