package boot

// argon1FanStep maps a minimum CPU temperature in Celsius to a fan duty cycle (0..100).
type argon1FanStep struct {
	minTempC int
	speedPct byte
}

// defaultArgon1Curve is the standard Argon One Pi 4 thermal curve (quiet below 55 C).
var defaultArgon1Curve = []argon1FanStep{
	{minTempC: 65, speedPct: 100},
	{minTempC: 60, speedPct: 55},
	{minTempC: 55, speedPct: 10},
}

// argon1HysteresisC prevents rapid fan speed oscillation near step thresholds.
const argon1HysteresisC = 3

// argon1FanSpeed computes the next fan duty cycle (0..100) for tempC given the
// current speed and hysteresis band.
func argon1FanSpeed(tempC int, currentPct byte) byte {
	// Step up immediately when temperature crosses a higher threshold.
	for _, step := range defaultArgon1Curve {
		if tempC >= step.minTempC {
			if step.speedPct >= currentPct {
				return step.speedPct
			}
			break
		}
	}

	// Step down only once temperature drops by argon1HysteresisC below the active threshold.
	for _, step := range defaultArgon1Curve {
		if tempC >= step.minTempC-argon1HysteresisC {
			if currentPct > step.speedPct {
				return step.speedPct
			}
			return currentPct
		}
	}
	return 0
}
