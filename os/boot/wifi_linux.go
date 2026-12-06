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
	// Wait briefly for brcmfmac/wlan0; if absent, re-bind SDIO functions so
	// brcmfmac_cyw (loaded without modprobe) attaches cleanly on Pi 4.
	rebound := false
	for i := range 100 {
		if _, err := os.Stat("/sys/class/net/" + wifiInterface); err == nil {
			break
		}
		if i == 10 && !rebound {
			rebound = true
			rebindBrcmfmacSDIO()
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

// rebindBrcmfmacSDIO re-binds the Raspberry Pi 4 SDIO Wi-Fi functions once both
// brcmfmac and brcmfmac_cyw are loaded without modprobe.
func rebindBrcmfmacSDIO() {
	// Only attempt re-bind when the brcmfmac SDIO driver and function 2 exist.
	const driverDir = "/sys/bus/sdio/drivers/brcmfmac"
	if _, err := os.Stat("/sys/bus/sdio/devices/mmc1:0001:2"); err != nil {
		return
	}
	if _, err := os.Stat(driverDir); err != nil {
		return
	}

	// Re-bind both SDIO functions so brcmf_sdio_probe sees brcmfmac_cyw.
	_ = os.WriteFile(filepath.Join(driverDir, "unbind"), []byte("mmc1:0001:1"), 0o200) //nolint:gosec // fixed sysfs path
	_ = os.WriteFile(filepath.Join(driverDir, "bind"), []byte("mmc1:0001:1"), 0o200)   //nolint:gosec // fixed sysfs path
	_ = os.WriteFile(filepath.Join(driverDir, "bind"), []byte("mmc1:0001:2"), 0o200)   //nolint:gosec // fixed sysfs path
}
