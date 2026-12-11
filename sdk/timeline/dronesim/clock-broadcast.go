package s4wave_timeline_dronesim

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
)

// ClockBroadcastFrameSize is the fixed wire length in bytes of one compact
// clock-only broadcast packet (Seq + RunState + Flags + TimelineNs + EpochNs).
const ClockBroadcastFrameSize = 32

// ClockBroadcastFrame is the compact clock-only radio packet broadcast by
// timeline-runner during live flight so 50+ agents evaluate cached onboard
// curves locally without per-frame trajectory bytes on the radio.
type ClockBroadcastFrame struct {
	// Seq is the monotonically increasing broadcast sequence number.
	Seq uint64
	// RunState is the current TimelineRunState of the runner.
	RunState s4wave_timeline_runner.TimelineRunState
	// Flags carries reserved bit flags for clock broadcast control.
	Flags uint32
	// TimelineNs is the current timeline playhead position in nanoseconds.
	TimelineNs uint64
	// EpochNs is the master wall/PTP timestamp in nanoseconds.
	EpochNs int64
}

// MarshalClockBroadcast serializes frame into a fixed 32-byte big-endian wire
// packet with zero heap allocations.
func MarshalClockBroadcast(frame ClockBroadcastFrame) [ClockBroadcastFrameSize]byte {
	// Encode each fixed-width header field in big-endian network byte order.
	var out [ClockBroadcastFrameSize]byte
	binary.BigEndian.PutUint64(out[0:8], frame.Seq)
	binary.BigEndian.PutUint32(out[8:12], uint32(frame.RunState)) //nolint:gosec // Wire format preserves two's-complement enum bits.
	binary.BigEndian.PutUint32(out[12:16], frame.Flags)
	binary.BigEndian.PutUint64(out[16:24], frame.TimelineNs)
	binary.BigEndian.PutUint64(out[24:32], uint64(frame.EpochNs)) //nolint:gosec // Wire format preserves two's-complement int64 bits.
	return out
}

// UnmarshalClockBroadcast decodes a 32-byte wire packet into a
// ClockBroadcastFrame.
func UnmarshalClockBroadcast(buf []byte) (ClockBroadcastFrame, error) {
	// Require the full fixed-width frame size.
	if len(buf) < ClockBroadcastFrameSize {
		return ClockBroadcastFrame{}, errors.Errorf("clock broadcast frame too short: %d", len(buf))
	}
	return ClockBroadcastFrame{
		Seq:        binary.BigEndian.Uint64(buf[0:8]),
		RunState:   s4wave_timeline_runner.TimelineRunState(binary.BigEndian.Uint32(buf[8:12])), //nolint:gosec // Wire format preserves two's-complement enum bits.
		Flags:      binary.BigEndian.Uint32(buf[12:16]),
		TimelineNs: binary.BigEndian.Uint64(buf[16:24]),
		EpochNs:    int64(binary.BigEndian.Uint64(buf[24:32])), //nolint:gosec // Wire format preserves two's-complement int64 bits.
	}, nil
}

// RadioBudgetStats tracks radio wire usage separated into one-time pre-flight
// curve cache loading and live per-frame clock vs trajectory bytes.
type RadioBudgetStats struct {
	// CacheLoadBytes is the one-time pre-arm curve cache bytes uploaded.
	CacheLoadBytes uint64
	// ClockFramesSent is the count of clock-only broadcast frames sent live.
	ClockFramesSent uint64
	// ClockBytesSent is the total clock broadcast wire bytes sent live.
	ClockBytesSent uint64
	// TrajectoryBytesSent is the total per-frame trajectory bytes sent live
	// (zero when operating in onboard curve cache clock-only broadcast mode).
	TrajectoryBytesSent uint64
}

// ClockBytesPerSecond returns the average live clock broadcast throughput in
// bytes per second over duration.
func (s RadioBudgetStats) ClockBytesPerSecond(duration time.Duration) float64 {
	if duration <= 0 {
		return 0
	}
	return float64(s.ClockBytesSent) / duration.Seconds()
}

// ClockBroadcastBus models a shared LAN/Wi-Fi/UWB broadcast medium carrying
// compact 32-byte clock-only frames to any number of onboard-cached agents
// while accounting for one-time cache load bytes and live radio bytes.
type ClockBroadcastBus struct {
	// cacheLoadBytes counts one-time pre-flight curve cache load bytes.
	cacheLoadBytes atomic.Uint64
	// clockFramesSent counts live clock broadcast frames transmitted.
	clockFramesSent atomic.Uint64
	// clockBytesSent counts live clock broadcast wire bytes transmitted.
	clockBytesSent atomic.Uint64
	// trajectoryBytesSent counts any per-frame trajectory bytes transmitted.
	trajectoryBytesSent atomic.Uint64
}

// NewClockBroadcastBus constructs a zeroed ClockBroadcastBus.
func NewClockBroadcastBus() *ClockBroadcastBus {
	return &ClockBroadcastBus{}
}

// RecordCacheLoad adds n bytes to the one-time pre-flight curve cache load
// counter.
func (b *ClockBroadcastBus) RecordCacheLoad(n int) {
	if n > 0 {
		b.cacheLoadBytes.Add(uint64(n))
	}
}

// Broadcast serializes one compact 32-byte ClockBroadcastFrame onto the shared
// radio medium in O(1) wire bytes regardless of swarm size.
func (b *ClockBroadcastBus) Broadcast(frame ClockBroadcastFrame) [ClockBroadcastFrameSize]byte {
	// Encode once and account for the single 32-byte broadcast packet.
	wire := MarshalClockBroadcast(frame)
	b.clockFramesSent.Add(1)
	b.clockBytesSent.Add(ClockBroadcastFrameSize)
	return wire
}

// Stats returns a point-in-time snapshot of radio bandwidth counters.
func (b *ClockBroadcastBus) Stats() RadioBudgetStats {
	return RadioBudgetStats{
		CacheLoadBytes:      b.cacheLoadBytes.Load(),
		ClockFramesSent:     b.clockFramesSent.Load(),
		ClockBytesSent:      b.clockBytesSent.Load(),
		TrajectoryBytesSent: b.trajectoryBytesSent.Load(),
	}
}
