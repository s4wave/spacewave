package s4wave_timeline_runner

// CompositeClockOffsetProvider selects an opt-in primary ClockOffsetProvider
// (such as IEEE 1588 PTP on LAN) when enabled and available, falling back
// cleanly to a secondary provider (such as Bifrost RTT sync) whenever the
// primary is disabled, nil, or has no valid offset.
type CompositeClockOffsetProvider struct {
	// primary is the optional high-precision provider (for example PTPv2).
	primary ClockOffsetProvider
	// fallback is the baseline provider (for example Bifrost RTT sync).
	fallback ClockOffsetProvider
	// primaryEnabled controls whether primary is queried before fallback.
	primaryEnabled bool
}

// NewCompositeClockOffsetProvider constructs a CompositeClockOffsetProvider
// that queries primary when primaryEnabled is true and falls back to fallback
// whenever primary is disabled, nil, or unavailable.
func NewCompositeClockOffsetProvider(
	primary ClockOffsetProvider,
	fallback ClockOffsetProvider,
	primaryEnabled bool,
) *CompositeClockOffsetProvider {
	return &CompositeClockOffsetProvider{
		primary:        primary,
		fallback:       fallback,
		primaryEnabled: primaryEnabled,
	}
}

// OffsetNs returns the active (master - local) clock offset in nanoseconds.
func (c *CompositeClockOffsetProvider) OffsetNs() (int64, bool) {
	snap := c.Snapshot()
	return snap.OffsetNs, snap.Valid
}

// RemoteTimeNs converts localNs into the master clock domain using the active
// provider's offset.
func (c *CompositeClockOffsetProvider) RemoteTimeNs(localNs int64) (int64, bool) {
	offset, ok := c.OffsetNs()
	if !ok {
		return 0, false
	}
	return localNs + offset, true
}

// Source returns the ClockOffsetSource of the currently active provider.
func (c *CompositeClockOffsetProvider) Source() ClockOffsetSource {
	return c.Snapshot().Source
}

// Snapshot returns the current offset, validity, and active ClockOffsetSource.
func (c *CompositeClockOffsetProvider) Snapshot() ClockOffsetSnapshot {
	// Prefer the opt-in primary provider when enabled and holding a valid offset.
	if c.primaryEnabled && c.primary != nil {
		if offset, ok := c.primary.OffsetNs(); ok {
			return ClockOffsetSnapshot{
				OffsetNs: offset,
				Source:   c.primary.Source(),
				Valid:    true,
			}
		}
	}

	// Fall back to the secondary provider when primary is disabled or unavailable.
	if c.fallback != nil {
		if offset, ok := c.fallback.OffsetNs(); ok {
			return ClockOffsetSnapshot{
				OffsetNs: offset,
				Source:   c.fallback.Source(),
				Valid:    true,
			}
		}
	}
	return ClockOffsetSnapshot{Source: ClockOffsetSourceNone}
}

// _ is a type assertion.
var _ ClockOffsetProvider = (*CompositeClockOffsetProvider)(nil)
