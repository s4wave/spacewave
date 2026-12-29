package s4wave_timeline_runner

import s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"

// nsPerMs is the number of nanoseconds in one millisecond.
const nsPerMs int64 = 1_000_000

// EvaluateConditionGate checks whether sig satisfies gate at nowUnixMs. It
// returns (true, GATE_HOLD_REASON_UNKNOWN, "") only when the source is
// connected, the reading is within max_age_ns, and the value is true.
func EvaluateConditionGate(
	gate *s4wave_timeline.ConditionGate,
	sig *ConditionSignal,
	nowUnixMs int64,
) (bool, GateHoldReason, string) {
	// Require a connected signal source for the gate port.
	port := gate.GetPortName()
	if sig.SizeVT() == 0 || !sig.GetSourceConnected() {
		return false, GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST, "source lost on " + port
	}

	// Reject missing or stale observations relative to max_age_ns.
	maxAgeMs := gate.GetMaxAgeNs() / nsPerMs
	if sig.GetObservedAtUnixMs() <= 0 || nowUnixMs-sig.GetObservedAtUnixMs() > maxAgeMs {
		return false, GateHoldReason_GATE_HOLD_REASON_SIGNAL_STALE, "signal stale on " + port
	}

	// Hold when the fresh, connected condition reading is false.
	if !sig.GetValue() {
		return false, GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE, "condition false on " + port
	}
	return true, GateHoldReason_GATE_HOLD_REASON_UNKNOWN, ""
}
