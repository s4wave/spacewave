package s4wave_timeline_runner

// ClockOffsetSource identifies which synchronization mechanism produced a
// clock-offset estimate.
type ClockOffsetSource string

const (
	// ClockOffsetSourceNone indicates no valid clock-offset sample is available.
	ClockOffsetSourceNone ClockOffsetSource = "none"
	// ClockOffsetSourceRTT indicates Bifrost 4-timestamp RTT offset estimation.
	ClockOffsetSourceRTT ClockOffsetSource = "rtt"
	// ClockOffsetSourcePTP indicates IEEE 1588 (PTPv2) LAN offset estimation.
	ClockOffsetSourcePTP ClockOffsetSource = "ptp"
)

// ClockOffsetSnapshot captures one point-in-time clock-offset reading and its
// active source.
type ClockOffsetSnapshot struct {
	// OffsetNs is the estimated (master - local) clock offset in nanoseconds.
	OffsetNs int64
	// Source identifies which synchronization provider produced OffsetNs.
	Source ClockOffsetSource
	// Valid reports whether OffsetNs contains a usable offset estimate.
	Valid bool
}

// ClockOffsetProvider supplies the estimated (master - local) clock offset so
// subscribers convert local timestamps into the timeline clock authority's
// time domain without changing track/clock wire frames.
type ClockOffsetProvider interface {
	// OffsetNs returns the estimated (master - local) clock offset in
	// nanoseconds and true when a valid estimate is available.
	OffsetNs() (int64, bool)
	// RemoteTimeNs converts localNs into the master clock domain
	// (localNs + offsetNs) and returns false when no estimate is available.
	RemoteTimeNs(localNs int64) (int64, bool)
	// Source returns the synchronization mechanism supplying the active offset.
	Source() ClockOffsetSource
}
