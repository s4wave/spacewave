package virtual

import (
	"sync"
	"time"

	"github.com/s4wave/spacewave/core/frametrack"
)

const (
	// defaultTargetBitrateKbps is the baseline H.264 bitrate for crisp 1440p desktop text.
	defaultTargetBitrateKbps uint32 = 12000
	// minTargetBitrateKbps is the floor bitrate under severe viewer backpressure.
	minTargetBitrateKbps uint32 = 1200
	// maxTargetBitrateKbps caps adaptive H.264 bitrate on high-DPI displays.
	maxTargetBitrateKbps uint32 = 20000
	// highViewerWaitUs is the viewer queue delay threshold (35 ms) that triggers
	// bitrate/FPS backoff to eliminate frame lag.
	highViewerWaitUs uint32 = 35_000
	// lowViewerWaitUs is the healthy viewer queue delay threshold (12 ms) under
	// which the pacer ramps bitrate back toward baseTargetBitrateKbps.
	lowViewerWaitUs uint32 = 12_000
	// maxInFlightFrames caps unacknowledged frames before closed-loop pacing
	// seals the group and asks the encoder to recover with a fresh IDR.
	// At 60 fps (16.67 ms/frame) over a 15-25 ms LAN encode+RTT+decode ACK loop,
	// 2 frames are routinely in flight without congestion; 4 allows normal BDP
	// while still cutting stalls well under 70 ms.
	maxInFlightFrames uint64 = 4
	// ackLivenessWindow expires closed-loop pacing when no viewer ACK has
	// arrived recently (for example after a viewer disconnects).
	ackLivenessWindow = 2 * time.Second
)

// FramePacer implements closed-loop frame-ACK pacing inspired by low-latency
// desktop relays: it tracks in-flight frames and viewer decode/queue delay to
// adapt H.264 bitrate and FPS without bufferbloat.
type FramePacer struct {
	// baseBitrateKbps is the steady-state target H.264 bitrate in kbps.
	baseBitrateKbps uint32
	// baseFPS is the steady-state target frame rate.
	baseFPS uint32

	// mtx guards all mutable pacing counters.
	mtx sync.Mutex
	// lastSentSeq is the highest frame sequence sent to the viewer.
	lastSentSeq uint64
	// lastAckedSeq is the highest frame sequence acknowledged by the viewer.
	lastAckedSeq uint64
	// targetBitrateKbps is the current adaptive bitrate target.
	targetBitrateKbps uint32
	// targetFPS is the current adaptive frame rate target.
	targetFPS uint32
	// lastViewerWaitUs records the most recent viewer wait delay.
	lastViewerWaitUs uint32
	// totalAcks counts all received ACKs.
	totalAcks uint64
	// droppedAcks counts ACKs marked dropped by the viewer.
	droppedAcks uint64
	// lastAckAt records when the most recent FrameAck arrived.
	lastAckAt time.Time
	// onTargetChange optionally notifies the active encoder when adaptive
	// bitrate or FPS targets change.
	onTargetChange func(bitrateKbps, fps uint32)
}

// NewFramePacer constructs a closed-loop FramePacer starting at baseBitrateKbps
// and baseFPS (defaulting to 8000 kbps and DefaultRefreshHz when zero).
func NewFramePacer(baseBitrateKbps, baseFPS uint32) *FramePacer {
	if baseBitrateKbps == 0 {
		baseBitrateKbps = defaultTargetBitrateKbps
	}
	if baseFPS == 0 {
		baseFPS = DefaultRefreshHz
	}
	return &FramePacer{
		baseBitrateKbps:   baseBitrateKbps,
		baseFPS:           baseFPS,
		targetBitrateKbps: baseBitrateKbps,
		targetFPS:         baseFPS,
	}
}

// NextFrameSequence advances and returns the monotonic frame sequence sent to
// the viewer, updating the in-flight window.
func (p *FramePacer) NextFrameSequence() uint64 {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.lastSentSeq++
	return p.lastSentSeq
}

// SetTargetCallback registers a non-blocking callback invoked whenever adaptive
// target bitrate or FPS changes.
func (p *FramePacer) SetTargetCallback(cb func(bitrateKbps, fps uint32)) {
	p.mtx.Lock()
	p.onTargetChange = cb
	p.mtx.Unlock()
}

// SetBaseFPS configures the steady-state maximum FPS target for this pacer
// (for example 60 Hz on hardware VA-API displays vs 30 Hz default).
func (p *FramePacer) SetBaseFPS(fps uint32) {
	// Update the steady-state FPS ceiling and raise the active target to match.
	if fps == 0 {
		return
	}
	p.mtx.Lock()
	p.baseFPS = fps
	if p.targetFPS < fps {
		p.targetFPS = fps
	}
	p.mtx.Unlock()
}

// ResetInFlight aligns lastAckedSeq with lastSentSeq when a new keyframe or
// viewer opens so prior unacknowledged frames do not starve recovery.
func (p *FramePacer) ResetInFlight() {
	p.mtx.Lock()
	p.lastAckedSeq = p.lastSentSeq
	p.mtx.Unlock()
}

// ShouldPaceBack reports whether an actively acknowledging viewer has reached
// the in-flight frame credit limit. Detached or view-only tracks never stall.
func (p *FramePacer) ShouldPaceBack() bool {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.totalAcks == 0 || p.lastAckAt.IsZero() || time.Since(p.lastAckAt) > ackLivenessWindow {
		return false
	}
	return p.lastSentSeq > p.lastAckedSeq && (p.lastSentSeq-p.lastAckedSeq) >= maxInFlightFrames
}

// RecordAck incorporates one viewer FrameAck and adjusts target bitrate and FPS
// based on viewer queue delay and frame drops.
func (p *FramePacer) RecordAck(ack *frametrack.FrameAck) PacerState {
	// Ignore nil ACKs and advance the acknowledged sequence monotonically.
	if ack == nil {
		return p.Snapshot()
	}
	p.mtx.Lock()
	if seq := ack.GetFrameSequence(); seq > p.lastAckedSeq {
		if seq > p.lastSentSeq {
			seq = p.lastSentSeq
		}
		p.lastAckedSeq = seq
	}
	p.totalAcks++
	p.lastAckAt = time.Now()
	p.lastViewerWaitUs = ack.GetViewerWaitUs()
	if ack.GetDropped() {
		p.droppedAcks++
	}

	// Back off bitrate and FPS on dropped frames or high viewer wait; ramp back smoothly when healthy.
	prevBitrate, prevFPS := p.targetBitrateKbps, p.targetFPS
	if ack.GetDropped() || ack.GetViewerWaitUs() >= highViewerWaitUs {
		nextBitrate := max((p.targetBitrateKbps*3)/4, minTargetBitrateKbps)
		p.targetBitrateKbps = nextBitrate
		if p.targetFPS > 15 {
			p.targetFPS = max(15, (p.targetFPS*3)/4)
		}
	} else if ack.GetViewerWaitUs() <= lowViewerWaitUs {
		nextBitrate := min(min(p.targetBitrateKbps+max(250, p.baseBitrateKbps/16), p.baseBitrateKbps), maxTargetBitrateKbps)
		p.targetBitrateKbps = nextBitrate
		if p.targetFPS < p.baseFPS {
			p.targetFPS = min(p.baseFPS, p.targetFPS+5)
		}
	}
	cb := p.onTargetChange
	nextBitrate, nextFPS := p.targetBitrateKbps, p.targetFPS
	changed := nextBitrate != prevBitrate || nextFPS != prevFPS
	snap := p.snapshotLocked()
	p.mtx.Unlock()

	// Notify the encoder outside p.mtx so encoder I/O never blocks ACK intake.
	if changed && cb != nil {
		cb(nextBitrate, nextFPS)
	}
	return snap
}

// Snapshot returns a thread-safe copy of the current pacing state.
func (p *FramePacer) Snapshot() PacerState {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return p.snapshotLocked()
}

func (p *FramePacer) snapshotLocked() PacerState {
	var inFlight uint64
	if p.lastSentSeq > p.lastAckedSeq {
		inFlight = p.lastSentSeq - p.lastAckedSeq
	}
	return PacerState{
		TargetBitrateKbps: p.targetBitrateKbps,
		TargetFPS:         p.targetFPS,
		InFlightFrames:    inFlight,
		LastViewerWaitUs:  p.lastViewerWaitUs,
		TotalAcks:         p.totalAcks,
		DroppedAcks:       p.droppedAcks,
	}
}
