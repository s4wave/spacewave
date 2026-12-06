//go:build linux

package boot

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// argon1I2CBus is the Raspberry Pi 4 user I2C bus connected to the Argon One MCU.
	argon1I2CBus = "/dev/i2c-1"
	// argon1I2CAddr is the Argon One fan/power controller 7-bit I2C address.
	argon1I2CAddr = 0x1a
	// i2cSlaveIoctl is Linux I2C_SLAVE (0x0703).
	i2cSlaveIoctl = 0x0703
	// cpuThermalPath reports SoC temperature in millidegrees Celsius.
	cpuThermalPath = "/sys/class/thermal/thermal_zone0/temp"
	// argon1IRDevice is the gpio-ir receiver character device when dtoverlay=gpio-ir is enabled.
	argon1IRDevice = "/dev/lirc0"
)

// startArgon1Async probes for an Argon One Pi 4 case on /dev/i2c-1 (0x1a) and,
// when present, runs a thermal fan-control loop and reports any IR receiver.
func startArgon1Async() {
	// Skip silently when I2C bus 1 is not enabled on this board.
	if _, err := os.Stat(argon1I2CBus); err != nil {
		return
	}

	// Probe in the background so boot never blocks on I2C timeouts.
	go runArgon1Loop()
}

// runArgon1Loop verifies the Argon One MCU at 0x1a and regulates fan speed.
func runArgon1Loop() {
	// Open /dev/i2c-1 and select the Argon One MCU address 0x1a.
	f, err := os.OpenFile(argon1I2CBus, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), i2cSlaveIoctl, argon1I2CAddr); errno != 0 {
		return
	}

	// Probe by writing 0% (quiet idle); absent hardware returns EREMOTEIO/ENXIO.
	if _, err := f.Write([]byte{0}); err != nil {
		return
	}
	println("SPACEWAVE_OS_ARGON1_DETECTED bus=" + argon1I2CBus + " addr=0x1a")
	if _, err := os.Stat(argon1IRDevice); err == nil {
		println("SPACEWAVE_OS_ARGON1_IR device=" + argon1IRDevice)
	}

	// Regulate fan speed every 5 seconds according to CPU temperature.
	var current byte
	for {
		if tempC, ok := readCPUTempC(); ok {
			next := argon1FanSpeed(tempC, current)
			if next != current {
				if _, err := f.Write([]byte{next}); err == nil {
					current = next
				}
			}
		}
		//gostyle:timer external
		time.Sleep(5 * time.Second)
	}
}

// readCPUTempC reads the SoC temperature in whole degrees Celsius.
func readCPUTempC() (int, bool) {
	// Parse millidegrees from thermal_zone0.
	data, err := os.ReadFile(cpuThermalPath)
	if err != nil {
		return 0, false
	}
	milli, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false
	}
	return milli / 1000, true
}
