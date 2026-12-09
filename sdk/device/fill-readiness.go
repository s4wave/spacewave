package s4wave_device

// DefaultMaxFillQueueDepth caps active and queued Forge Worker jobs before
// background fill pauses when a Device leaves max_fill_queue_depth unset.
const DefaultMaxFillQueueDepth uint32 = 2

// FillReadinessFromPolicy builds a daemon-authored DeviceFillReadiness summary
// from daemon-local fill settings and live host backpressure signals.
func FillReadinessFromPolicy(
	fillEnabled bool,
	maxQueueDepth, activeQueueDepth uint32,
	interactiveActive bool,
) *DeviceFillReadiness {
	// Resolve the effective queue depth limit before populating readiness.
	if maxQueueDepth == 0 {
		maxQueueDepth = DefaultMaxFillQueueDepth
	}
	return &DeviceFillReadiness{
		FillEnabled:            fillEnabled,
		MaxFillQueueDepth:      maxQueueDepth,
		ActiveWorkerQueueDepth: activeQueueDepth,
		InteractiveActive:      interactiveActive,
	}
}

// IsEmpty reports whether readiness carries no non-default proto fields.
func (r *DeviceFillReadiness) IsEmpty() bool {
	return r.SizeVT() == 0
}

// SameFillReadiness compares two DeviceFillReadiness values while preserving
// proto3 nil-vs-empty sub-message equivalence.
func SameFillReadiness(a, b *DeviceFillReadiness) bool {
	if a.IsEmpty() && b.IsEmpty() {
		return true
	}
	return a.EqualVT(b)
}

// FillEligible reports whether this Device can currently accept background fill
// work without competing with interactive use or exceeding its queue cap.
func (d *Device) FillEligible() (bool, string) {
	// Require a selectable Device opted into fill by its daemon-local policy.
	if !d.IsSelectable() {
		return false, "device not selectable"
	}
	readiness := d.GetLastStatus().GetFillReadiness()
	if !readiness.GetFillEnabled() {
		return false, "device fill disabled by local policy"
	}

	// Pause background fill whenever an interactive session or worker queue cap applies.
	if readiness.GetInteractiveActive() {
		return false, "device interactive session active"
	}
	limit := readiness.GetMaxFillQueueDepth()
	if limit == 0 {
		limit = DefaultMaxFillQueueDepth
	}
	if readiness.GetActiveWorkerQueueDepth() >= limit {
		return false, "device worker queue depth at cap"
	}
	return true, ""
}

// EvaluateFillBackpressure partitions devices into currently fill-eligible
// Devices and per-peer block reasons.
func EvaluateFillBackpressure(devices []*Device) (eligible []*Device, blocked map[string]string) {
	// Classify each Device solely from its generic daemon-authored readiness.
	blocked = make(map[string]string)
	for _, dev := range devices {
		if dev == nil {
			continue
		}
		ok, reason := dev.FillEligible()
		if ok {
			eligible = append(eligible, dev)
			continue
		}
		key := dev.GetPeerId()
		if key == "" {
			key = dev.GetLabel()
		}
		blocked[key] = reason
	}
	return eligible, blocked
}
