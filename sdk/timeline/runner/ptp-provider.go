package s4wave_timeline_runner

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/pkg/errors"
)

// DefaultPTPWindow is the default number of recent PTP samples retained by
// PTPClockProvider for minimum-delay filtering.
const DefaultPTPWindow = 8

// DefaultPTPStaleTimeout is the default duration after which a PTP offset
// reading expires so CompositeClockOffsetProvider falls back to RTT sync.
const DefaultPTPStaleTimeout = 5 * time.Second

// ErrPTPDisabled is returned when a PTP exchange is attempted while opt-in PTP
// synchronization is disabled.
var ErrPTPDisabled = errors.New("ptp clock provider is disabled")

// PTPConfig configures an opt-in IEEE 1588 (PTPv2) LAN clock-offset provider.
type PTPConfig struct {
	// Enabled activates IEEE 1588 PTP synchronization (opt-in; false by default).
	Enabled bool
	// Domain is the IEEE 1588 domainNumber to accept (0 is the default domain).
	Domain uint8
	// PortID identifies the local PTP slave port in Delay_Req messages.
	PortID PTPPortIdentity
	// WindowSize is the sliding window length for minimum-delay filtering.
	WindowSize int
	// StaleTimeout is the maximum age of a PTP sample before OffsetNs reports
	// unavailable so callers fall back to RTT sync. Zero uses DefaultPTPStaleTimeout;
	// negative disables expiry.
	StaleTimeout time.Duration
	// Clock supplies local timestamps in Unix nanoseconds. Nil uses DefaultClock.
	Clock ClockFunc
}

// PTPSample is one completed IEEE 1588v2 Sync/Follow_Up + Delay_Req/Delay_Resp
// clock-offset measurement.
type PTPSample struct {
	// SequenceID is the Sync sequenceId for this exchange.
	SequenceID uint16
	// T1 is the master Sync departure timestamp in master nanoseconds.
	T1 int64
	// T2 is the local Sync arrival timestamp in local nanoseconds.
	T2 int64
	// T3 is the local Delay_Req departure timestamp in local nanoseconds.
	T3 int64
	// T4 is the master Delay_Req arrival timestamp in master nanoseconds.
	T4 int64
	// MeanPathDelayNs is the estimated one-way LAN propagation delay in ns.
	MeanPathDelayNs int64
	// OffsetNs is the estimated (master - local) clock offset in nanoseconds.
	OffsetNs int64
	// UpdatedAtNs is the local timestamp when this sample completed.
	UpdatedAtNs int64
}

// ComputePTPSample computes the mean path delay and (master - local) clock
// offset from one IEEE 1588v2 four-timestamp exchange and optional transparent
// clock correction fields.
func ComputePTPSample(
	seq uint16,
	t1 int64,
	t2 int64,
	t3 int64,
	t4 int64,
	syncCorrNs int64,
	delayCorrNs int64,
	updatedAtNs int64,
) (PTPSample, error) {
	// Verify local clock monotonicity between Sync receive (t2) and Delay_Req send (t3).
	if t3 < t2 {
		return PTPSample{}, errors.Errorf("local clock moved backwards between t2 (%d) and t3 (%d)", t2, t3)
	}

	// Compute master-to-slave and slave-to-master intervals with corrections.
	tms := (t2 - t1) - syncCorrNs
	tsm := (t4 - t3) - delayCorrNs
	meanDelay := max((tms+tsm)/2, 0)
	offset := (tsm - tms) / 2
	return PTPSample{
		SequenceID:      seq,
		T1:              t1,
		T2:              t2,
		T3:              t3,
		T4:              t4,
		MeanPathDelayNs: meanDelay,
		OffsetNs:        offset,
		UpdatedAtNs:     updatedAtNs,
	}, nil
}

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

// NewPTPClockProvider constructs a PTPClockProvider from cfg.
func NewPTPClockProvider(cfg PTPConfig) *PTPClockProvider {
	// Apply defaults for window size, stale timeout, clock, and port number.
	window := cfg.WindowSize
	if window <= 0 {
		window = DefaultPTPWindow
	}
	stale := cfg.StaleTimeout
	if stale == 0 {
		stale = DefaultPTPStaleTimeout
	}
	clock := cfg.Clock
	if clock == nil {
		clock = DefaultClock
	}
	portID := cfg.PortID
	if portID.PortNumber == 0 {
		portID.PortNumber = 1
	}

	// Construct the provider with pre-allocated window capacity.
	return &PTPClockProvider{
		enabled:      cfg.Enabled,
		domain:       cfg.Domain,
		portID:       portID,
		maxSize:      window,
		staleTimeout: stale,
		clock:        clock,
		samples:      make([]PTPSample, 0, window),
	}
}

// Enabled reports whether opt-in PTP synchronization is enabled.
func (p *PTPClockProvider) Enabled() bool {
	return p.enabled
}

// Record inserts sample into the sliding window and updates the minimum-delay
// offset estimate.
func (p *PTPClockProvider) Record(sample PTPSample) {
	// Append sample into the sliding window, evicting the oldest if full.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if len(p.samples) == p.maxSize {
		copy(p.samples, p.samples[1:])
		p.samples[len(p.samples)-1] = sample
	} else {
		p.samples = append(p.samples, sample)
	}

	// Select the sample with the minimum mean path delay (newest on tie).
	best := p.samples[0]
	for _, s := range p.samples[1:] {
		if s.MeanPathDelayNs <= best.MeanPathDelayNs {
			best = s
		}
	}
	p.best = best
	p.hasBest = true
	p.lastUpdateNs = sample.UpdatedAtNs
}

// OffsetNs returns the estimated (master - local) clock offset in nanoseconds,
// or (0, false) when PTP is disabled, unsynced, or stale.
func (p *PTPClockProvider) OffsetNs() (int64, bool) {
	// Return unavailable when PTP is disabled or has no fresh sample.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if !p.isFreshLocked() {
		return 0, false
	}
	return p.best.OffsetNs, true
}

// RemoteTimeNs converts localNs into the master clock domain using the current
// PTP offset.
func (p *PTPClockProvider) RemoteTimeNs(localNs int64) (int64, bool) {
	offset, ok := p.OffsetNs()
	if !ok {
		return 0, false
	}
	return localNs + offset, true
}

// Source returns ClockOffsetSourcePTP when PTP holds a fresh offset, or
// ClockOffsetSourceNone otherwise.
func (p *PTPClockProvider) Source() ClockOffsetSource {
	// Report PTP only while enabled and within the freshness window.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if !p.isFreshLocked() {
		return ClockOffsetSourceNone
	}
	return ClockOffsetSourcePTP
}

// MeanPathDelayNs returns the minimum observed one-way path delay in
// nanoseconds within the current window.
func (p *PTPClockProvider) MeanPathDelayNs() (int64, bool) {
	// Return unavailable when PTP is disabled or stale.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if !p.isFreshLocked() {
		return 0, false
	}
	return p.best.MeanPathDelayNs, true
}

// SampleCount returns the number of samples currently retained in the window.
func (p *PTPClockProvider) SampleCount() int {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return len(p.samples)
}

// ExchangeOnce completes one IEEE 1588v2 Sync/(Follow_Up) + Delay_Req/Delay_Resp
// cycle over transport, records the resulting sample, and returns it.
func (p *PTPClockProvider) ExchangeOnce(
	ctx context.Context,
	transport PTPTransport,
	masterEventDst net.Addr,
) (PTPSample, error) {
	// Refuse exchanges when opt-in PTP is disabled.
	if !p.enabled {
		return PTPSample{}, ErrPTPDisabled
	}

	// Receive Sync (and matching Follow_Up when two-step) to obtain t1 and t2.
	syncMsg, syncSrc, t2, err := p.recvSync(ctx, transport)
	if err != nil {
		return PTPSample{}, err
	}
	t1 := syncMsg.TimestampNs
	syncCorr := syncMsg.CorrectionNs
	if syncMsg.Flags&PTPFlagTwoStep != 0 {
		fuMsg, fuErr := p.recvFollowUp(ctx, transport, syncMsg.SequenceID)
		if fuErr != nil {
			return PTPSample{}, fuErr
		}
		t1 = fuMsg.TimestampNs
		syncCorr += fuMsg.CorrectionNs
	}

	// Send Delay_Req to the master's event endpoint and stamp t3 locally.
	delayDst := masterEventDst
	if delayDst == nil {
		delayDst = syncSrc
	}
	delaySeq, t3, err := p.sendDelayReq(ctx, transport, delayDst)
	if err != nil {
		return PTPSample{}, err
	}

	// Receive the matching Delay_Resp carrying t4 and record the sample.
	respMsg, err := p.recvDelayResp(ctx, transport, delaySeq)
	if err != nil {
		return PTPSample{}, err
	}
	sample, err := ComputePTPSample(
		syncMsg.SequenceID,
		t1,
		t2,
		t3,
		respMsg.TimestampNs,
		syncCorr,
		respMsg.CorrectionNs,
		p.clock(),
	)
	if err != nil {
		return PTPSample{}, err
	}
	p.Record(sample)
	return sample, nil
}

// recvSync reads event packets until a Sync for this domain arrives.
func (p *PTPClockProvider) recvSync(ctx context.Context, transport PTPTransport) (PTPMessage, net.Addr, int64, error) {
	// Filter event packets by domain and Sync messageType.
	var buf [128]byte
	for {
		n, src, recvNs, err := transport.RecvEvent(ctx, buf[:])
		if err != nil {
			return PTPMessage{}, nil, 0, err
		}
		msg, err := DecodePTPPacket(buf[:n])
		if err != nil {
			continue
		}
		if msg.Domain == p.domain && msg.Type == PTPMessageSync {
			return msg, src, recvNs, nil
		}
	}
}

// recvFollowUp reads general packets until the Follow_Up matching seq arrives.
func (p *PTPClockProvider) recvFollowUp(ctx context.Context, transport PTPTransport, seq uint16) (PTPMessage, error) {
	// Match Follow_Up by domain and Sync sequenceId.
	var buf [128]byte
	for {
		n, _, _, err := transport.RecvGeneral(ctx, buf[:])
		if err != nil {
			return PTPMessage{}, err
		}
		msg, err := DecodePTPPacket(buf[:n])
		if err != nil {
			continue
		}
		if msg.Domain == p.domain && msg.Type == PTPMessageFollowUp && msg.SequenceID == seq {
			return msg, nil
		}
	}
}

// sendDelayReq transmits one Delay_Req event packet and returns its sequenceId
// and local departure timestamp t3.
func (p *PTPClockProvider) sendDelayReq(ctx context.Context, transport PTPTransport, dst net.Addr) (uint16, int64, error) {
	// Allocate the next Delay_Req sequenceId under the mutex.
	p.mtx.Lock()
	p.delayReqSeq++
	seq := p.delayReqSeq
	p.mtx.Unlock()

	// Stamp t3 and transmit the Delay_Req packet on the event channel.
	t3 := p.clock()
	pkt, err := EncodePTPPacket(PTPMessage{
		Type:        PTPMessageDelayReq,
		Domain:      p.domain,
		SourcePort:  p.portID,
		SequenceID:  seq,
		TimestampNs: t3,
	})
	if err != nil {
		return 0, 0, err
	}
	if err := transport.SendEvent(ctx, pkt, dst); err != nil {
		return 0, 0, err
	}
	return seq, t3, nil
}

// recvDelayResp reads general packets until the Delay_Resp matching seq and
// this slave's PortID arrives.
func (p *PTPClockProvider) recvDelayResp(ctx context.Context, transport PTPTransport, seq uint16) (PTPMessage, error) {
	// Match Delay_Resp by domain, sequenceId, and requestingPortIdentity.
	var buf [128]byte
	for {
		n, _, _, err := transport.RecvGeneral(ctx, buf[:])
		if err != nil {
			return PTPMessage{}, err
		}
		msg, err := DecodePTPPacket(buf[:n])
		if err != nil {
			continue
		}
		if msg.Domain == p.domain &&
			msg.Type == PTPMessageDelayResp &&
			msg.SequenceID == seq &&
			msg.RequestingPort == p.portID {
			return msg, nil
		}
	}
}

// isFreshLocked reports whether PTP is enabled, has at least one sample, and
// has not exceeded staleTimeout under p.mtx.
func (p *PTPClockProvider) isFreshLocked() bool {
	if !p.enabled || !p.hasBest {
		return false
	}
	if p.staleTimeout > 0 && p.clock()-p.lastUpdateNs > p.staleTimeout.Nanoseconds() {
		return false
	}
	return true
}

// _ is a type assertion.
var _ ClockOffsetProvider = (*PTPClockProvider)(nil)
