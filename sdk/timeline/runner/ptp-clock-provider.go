package s4wave_timeline_runner

import (
	"sync"
	"time"
)

// PTPClockProvider is an opt-in IEEE 1588 (PTPv2) LAN ClockOffsetProvider that
// filters Sync/Follow_Up and Delay_Req/Delay_Resp samples by minimum path delay
// to achieve sub-millisecond offset convergence.
type PTPClockProvider struct {
	// enabled reports whether opt-in PTP sync is active.
	enabled bool
	// domain is the accepted IEEE 1588 domainNumber.
	domain uint8
	// portID identifies this local slave port.
	portID PTPPortIdentity
	// maxSize is the sliding window capacity.
	maxSize int
	// staleTimeout expires old PTP readings so callers fall back to RTT sync.
	staleTimeout time.Duration
	// clock supplies local timestamps in nanoseconds.
	clock ClockFunc

	// mtx guards samples, best, hasBest, lastUpdateNs, and delayReqSeq.
	mtx sync.Mutex
	// samples holds the sliding window of recent PTPSample measurements.
	samples []PTPSample
	// best is the minimum-path-delay sample in samples.
	best PTPSample
	// hasBest reports whether at least one sample has been recorded.
	hasBest bool
	// lastUpdateNs is the local timestamp of the most recent recorded sample.
	lastUpdateNs int64
	// delayReqSeq is the monotonically increasing Delay_Req sequenceId.
	delayReqSeq uint16
}
