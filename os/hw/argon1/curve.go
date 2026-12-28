// Package argon1 provides optional Raspberry Pi 4 Argon One enclosure fan and
// IR receiver support. Link it into spacewave-init with -tags os_hw_argon1.
package argon1

// FanStep maps a minimum CPU temperature in Celsius to a fan duty cycle (0..100).
type FanStep struct {
	// MinTempC is the minimum CPU temperature in Celsius for this step.
	MinTempC int
	// SpeedPct is the fan duty cycle from 0 to 100.
	SpeedPct byte
}

// DefaultCurve is the standard Argon One Pi 4 thermal curve (quiet below 55 C).
var DefaultCurve = []FanStep{
	{MinTempC: 65, SpeedPct: 100},
	{MinTempC: 60, SpeedPct: 55},
	{MinTempC: 55, SpeedPct: 10},
}

// HysteresisC prevents rapid fan speed oscillation near step thresholds.
const HysteresisC = 3

// FanSpeed computes the next fan duty cycle (0..100) for tempC given the
// current speed and hysteresis band.
func FanSpeed(tempC int, currentPct byte) byte {
	// Step up immediately when temperature crosses a higher threshold.
	for _, step := range DefaultCurve {
		if tempC >= step.MinTempC {
			if step.SpeedPct >= currentPct {
				return step.SpeedPct
			}
			break
		}
	}

	// Step down only once temperature drops by HysteresisC below the active threshold.
	for _, step := range DefaultCurve {
		if tempC >= step.MinTempC-HysteresisC {
			if currentPct > step.SpeedPct {
				return step.SpeedPct
			}
			return currentPct
		}
	}
	return 0
}
