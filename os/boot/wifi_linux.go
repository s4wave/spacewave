//go:build linux

package boot

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	wpaConfPath   = "/tmp/wpa_supplicant.conf"
	udhcpcScript  = "/tmp/udhcpc.script"
	wifiInterface = "wlan0"
)

// startWifiFromCard brings up wlan0 with wpa_supplicant + udhcpc in the
// background when cardDir/wifi.conf exists. Returns true when Wi-Fi bring-up
// was started so bindResolver keeps /etc/resolv.conf writable for DHCP updates.
func startWifiFromCard(cardDir string) bool {
	// Parse wifi.conf from the card; do nothing when absent.
	cfg, ok := LoadWifiConfFile(filepath.Join(cardDir, "wifi.conf"))
	if !ok {
		return false
	}
	if err := os.WriteFile(wpaConfPath, []byte(FormatWPASupplicantConf(cfg)), 0o600); err != nil {
		return false
	}
	script := "#!/bin/busybox sh\n" +
		"case \"$1\" in\n" +
		"  bound|renew)\n" +
		"    /bin/busybox ip addr flush dev \"$interface\"\n" +
		"    /bin/busybox ip addr add \"$ip/$mask\" dev \"$interface\"\n" +
		"    [ -n \"$router\" ] && /bin/busybox ip route replace default via \"$router\" dev \"$interface\"\n" +
		"    if [ -n \"$dns\" ]; then\n" +
		"      : > " + resolverCopy + "\n" +
		"      for d in $dns; do echo \"nameserver $d\" >> " + resolverCopy + "; done\n" +
		"    fi\n" +
		"    ;;\n" +
		"esac\n"
	_ = os.WriteFile(udhcpcScript, []byte(script), 0o700) //nolint:gosec // initramfs dhcp script

	// Launch Wi-Fi bring-up asynchronously so boot never blocks on WLAN association.
	println("SPACEWAVE_OS_WIFI_START ssid=" + cfg.SSID)
	go bringUpWifiAsync()
	return true
}

// bringUpWifiAsync waits briefly for wlan0 to appear, starts wpa_supplicant,
// and starts udhcpc to acquire an IPv4 lease and DNS resolvers.
func bringUpWifiAsync() {
	// Wait up to 10s for brcmfmac/wlan0 firmware initialization.
	for range 100 {
		if _, err := os.Stat("/sys/class/net/" + wifiInterface); err == nil {
			break
		}
		//gostyle:timer external
		time.Sleep(100 * time.Millisecond)
	}
	_ = exec.Command("/bin/busybox", "ip", "link", "set", wifiInterface, "up").Run()

	// Start wpa_supplicant and udhcpc from known initramfs paths.
	for _, candidate := range []string{
		"/usr/sbin/wpa_supplicant",
		"/sbin/wpa_supplicant",
		"/usr/bin/wpa_supplicant",
		"/bin/wpa_supplicant",
	} {
		if _, err := os.Stat(candidate); err == nil {
			_ = exec.Command(candidate, "-B", "-i", wifiInterface, "-c", wpaConfPath).Run() //nolint:gosec // fixed candidate path
			break
		}
	}
	_ = exec.Command("/bin/busybox", "udhcpc", "-i", wifiInterface, "-b", "-s", udhcpcScript).Start()
}
