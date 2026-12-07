//go:build linux

package argon1

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/s4wave/spacewave/os/hw"
	"golang.org/x/sys/unix"
)

const (
	// i2cBus is the Raspberry Pi 4 user I2C bus connected to the Argon One MCU.
	i2cBus = "/dev/i2c-1"
	// i2cAddr is the Argon One fan/power controller 7-bit I2C address.
	i2cAddr = 0x1a
	// i2cSlaveIoctl is Linux I2C_SLAVE (0x0703).
	i2cSlaveIoctl = 0x0703
	// cpuThermalPath reports SoC temperature in millidegrees Celsius.
	cpuThermalPath = "/sys/class/thermal/thermal_zone0/temp"
	// irDevice is the gpio-ir receiver character device when dtoverlay=gpio-ir is enabled.
	irDevice = "/dev/lirc0"
)

func init() {
	hw.Register(Module{})
}

// Module implements hw.Module for the Raspberry Pi 4 Argon One enclosure.
type Module struct{}

// Name returns the module identifier.
func (Module) Name() string {
	return "argon1"
}

// Start probes for an Argon One MCU on /dev/i2c-1 (0x1a) and, when present,
// regulates the enclosure fan and reports any attached IR receiver until ctx
// is cancelled.
func (Module) Start(ctx context.Context) {
	// Skip silently when I2C bus 1 is not enabled on this board.
	if _, err := os.Stat(i2cBus); err != nil {
		return
	}

	// Probe in the background so boot never blocks on I2C timeouts.
	go runLoop(ctx)
}

// runLoop verifies the Argon One MCU at 0x1a and regulates fan speed until ctx ends.
func runLoop(ctx context.Context) {
	// Open /dev/i2c-1 and select the Argon One MCU address 0x1a.
	f, err := os.OpenFile(i2cBus, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), i2cSlaveIoctl, i2cAddr); errno != 0 {
		return
	}

	// Probe by writing 0% (quiet idle); absent hardware returns EREMOTEIO/ENXIO.
	if _, err := f.Write([]byte{0}); err != nil {
		return
	}
	println("SPACEWAVE_OS_ARGON1_DETECTED bus=" + i2cBus + " addr=0x1a")
	if _, err := os.Stat(irDevice); err == nil {
		println("SPACEWAVE_OS_ARGON1_IR device=" + irDevice)
	}

	// Regulate fan speed every 5 seconds according to CPU temperature.
	//gostyle:timer external
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var current byte
	for {
		if tempC, ok := readCPUTempC(); ok {
			next := FanSpeed(tempC, current)
			if next != current {
				if _, err := f.Write([]byte{next}); err == nil {
					current = next
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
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
