package s4wave_timeline_runner

import (
	"context"
	"encoding/binary"
	"io"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/stream"
)

// maxClockSyncFrameBytes caps one framed ClockSync protobuf message on the
// wire to prevent unbounded allocations.
const maxClockSyncFrameBytes = 64 * 1024

// DefaultClockSyncWindow is the default number of recent RTT samples retained
// by ClockSyncEstimator.
const DefaultClockSyncWindow = 8

// ClockFunc returns the current local timestamp in nanoseconds.
type ClockFunc func() int64

// DefaultClock returns the current wall-clock Unix time in nanoseconds.
func DefaultClock() int64 {
	return time.Now().UnixNano()
}

// ClockSyncSample is one completed 4-timestamp Bifrost RTT clock sync exchange.
type ClockSyncSample struct {
	// Seq is the probe sequence number.
	Seq uint64
	// T1 is client send timestamp in client clock nanoseconds.
	T1 int64
	// T2 is server receive timestamp in server clock nanoseconds.
	T2 int64
	// T3 is server send timestamp in server clock nanoseconds.
	T3 int64
	// T4 is client receive timestamp in client clock nanoseconds.
	T4 int64
	// RTTNs is the measured round-trip network delay: (T4-T1) - (T3-T2).
	RTTNs int64
	// OffsetNs is the estimated (server - client) clock offset:
	// ((T2 - T1) + (T3 - T4)) / 2.
	OffsetNs int64
	// RunState is the runner state reported in the response.
	RunState TimelineRunState
	// TimelineNs is the timeline playhead reported in the response.
	TimelineNs uint64
	// HoldingSegmentID is the gate segment ID when holding.
	HoldingSegmentID string
}

// ComputeClockSyncSample validates a 4-timestamp exchange and computes its RTT
// and (server - client) clock offset using the NTP/PTP midpoint estimator.
func ComputeClockSyncSample(req *ClockSyncRequest, resp *ClockSyncResponse, t4 int64) (ClockSyncSample, error) {
	// Verify sequence numbers and timestamp monotonicity.
	if req.SizeVT() == 0 || resp.SizeVT() == 0 {
		return ClockSyncSample{}, errors.New("clock sync request and response must be non-empty")
	}
	if resp.GetSeq() != req.GetSeq() {
		return ClockSyncSample{}, errors.Errorf("clock sync seq mismatch: got %d, want %d", resp.GetSeq(), req.GetSeq())
	}
	t1 := req.GetClientSendNs()
	t2 := resp.GetServerRecvNs()
	t3 := resp.GetServerSendNs()
	if t4 < t1 {
		return ClockSyncSample{}, errors.Errorf("client clock moved backwards: T4 (%d) < T1 (%d)", t4, t1)
	}
	if t3 < t2 {
		return ClockSyncSample{}, errors.Errorf("server clock moved backwards: T3 (%d) < T2 (%d)", t3, t2)
	}

	// Compute RTT excluding server residence time and midpoint clock offset.
	rtt := max((t4-t1)-(t3-t2), 0)
	offset := ((t2 - t1) + (t3 - t4)) / 2
	return ClockSyncSample{
		Seq:              resp.GetSeq(),
		T1:               t1,
		T2:               t2,
		T3:               t3,
		T4:               t4,
		RTTNs:            rtt,
		OffsetNs:         offset,
		RunState:         resp.GetRunState(),
		TimelineNs:       resp.GetTimelineNs(),
		HoldingSegmentID: resp.GetHoldingSegmentId(),
	}, nil
}

// NewClockSyncEstimator creates a ClockSyncEstimator retaining up to
// windowSize samples (or DefaultClockSyncWindow when windowSize <= 0).
func NewClockSyncEstimator(windowSize int) *ClockSyncEstimator {
	if windowSize <= 0 {
		windowSize = DefaultClockSyncWindow
	}
	return &ClockSyncEstimator{
		maxSize: windowSize,
		samples: make([]ClockSyncSample, 0, windowSize),
	}
}

// Record inserts sample into the sliding window and recomputes the minimum-RTT
// offset estimate.
func (e *ClockSyncEstimator) Record(sample ClockSyncSample) {
	// Append sample, evicting the oldest entry if the window is full.
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.samples) == e.maxSize {
		copy(e.samples, e.samples[1:])
		e.samples[len(e.samples)-1] = sample
	} else {
		e.samples = append(e.samples, sample)
	}

	// Pick the sample with the smallest RTT (breaking ties in favor of newer).
	best := e.samples[0]
	for _, s := range e.samples[1:] {
		if s.RTTNs <= best.RTTNs {
			best = s
		}
	}
	e.best = best
	e.hasBest = true
}

// OffsetNs returns the estimated (server - client) clock offset in nanoseconds.
func (e *ClockSyncEstimator) OffsetNs() (int64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasBest {
		return 0, false
	}
	return e.best.OffsetNs, true
}

// MinRTTNs returns the minimum RTT in nanoseconds within the current window.
func (e *ClockSyncEstimator) MinRTTNs() (int64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasBest {
		return 0, false
	}
	return e.best.RTTNs, true
}

// RemoteTimeNs converts a local timestamp to the estimated remote clock
// authority timestamp (localNs + offsetNs).
func (e *ClockSyncEstimator) RemoteTimeNs(localNs int64) (int64, bool) {
	offset, ok := e.OffsetNs()
	if !ok {
		return 0, false
	}
	return localNs + offset, true
}

// SampleCount returns the number of samples currently in the estimator window.
func (e *ClockSyncEstimator) SampleCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.samples)
}

// Source returns ClockOffsetSourceRTT when the estimator holds a valid sample,
// or ClockOffsetSourceNone otherwise.
func (e *ClockSyncEstimator) Source() ClockOffsetSource {
	// Report RTT only after at least one valid sample has been recorded.
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasBest {
		return ClockOffsetSourceNone
	}
	return ClockOffsetSourceRTT
}

// ServeClockSyncStream answers ClockSyncRequest probes on rw until EOF or
// context cancellation, stamping T2/T3 with clock and embedding the current
// TimelineRun snapshot.
func ServeClockSyncStream(ctx context.Context, rw io.ReadWriter, run *TimelineRun, clock ClockFunc) error {
	return ServeClockSyncStreamWithSnapshot(ctx, rw, run.Snapshot, clock)
}

// ServeClockSyncStreamWithSnapshot answers ClockSyncRequest probes on rw until
// EOF or context cancellation, reading the live run state and playhead from
// snapshotFn on every probe.
func ServeClockSyncStreamWithSnapshot(
	ctx context.Context,
	rw io.ReadWriter,
	snapshotFn func() TimelineRunSnapshot,
	clock ClockFunc,
) error {
	// Require a snapshot provider and default the wall clock when nil.
	if snapshotFn == nil {
		return errors.New("clock sync snapshot provider is nil")
	}
	if clock == nil {
		clock = DefaultClock
	}

	// Serve probe frames until EOF or context cancellation.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		req := &ClockSyncRequest{}
		if err := readFramedProto(rw, req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		t2 := clock()
		snap := snapshotFn()
		resp := &ClockSyncResponse{
			Seq:              req.GetSeq(),
			ClientSendNs:     req.GetClientSendNs(),
			ServerRecvNs:     t2,
			ServerSendNs:     clock(),
			RunState:         snap.State,
			TimelineNs:       snap.TimelineNs,
			HoldingSegmentId: snap.HoldingSegmentID,
		}
		if err := writeFramedProto(rw, resp); err != nil {
			return err
		}
	}
}

// ProbeClockSync performs one RTT clock sync probe on rw using clock and
// returns the computed ClockSyncSample.
func ProbeClockSync(rw io.ReadWriter, seq uint64, clock ClockFunc) (ClockSyncSample, error) {
	// Stamp T1 and write the request frame.
	if clock == nil {
		clock = DefaultClock
	}
	req := &ClockSyncRequest{
		Seq:          seq,
		ClientSendNs: clock(),
	}
	if err := writeFramedProto(rw, req); err != nil {
		return ClockSyncSample{}, err
	}

	// Read the response frame, stamp T4, and compute RTT and clock offset.
	resp := &ClockSyncResponse{}
	if err := readFramedProto(rw, resp); err != nil {
		return ClockSyncSample{}, err
	}
	t4 := clock()
	return ComputeClockSyncSample(req, resp, t4)
}

// FollowClock probes the track/clock stream rw immediately and then every
// interval, passing each completed sample to apply, until rw fails or ctx is
// canceled. It returns the probe error, or the context error on cancel.
func FollowClock(ctx context.Context, rw io.ReadWriter, interval time.Duration, clock ClockFunc, apply func(ClockSyncSample)) error {
	// Pace probes on a ticker owned by this loop.
	//gostyle:timer external
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for seq := uint64(1); ; seq++ {
		// Probe the runner and apply the sample.
		sample, err := ProbeClockSync(rw, seq, clock)
		if err != nil {
			return err
		}
		apply(sample)

		// Wait for the next probe or cancellation.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
	}
}

// NewBifrostStreamHandler returns a Bifrost stream handler that serves RTT
// clock sync probes for run on each incoming stream.
func NewBifrostStreamHandler(run *TimelineRun, clock ClockFunc) func(ctx context.Context, strm stream.Stream) {
	return func(ctx context.Context, strm stream.Stream) {
		defer strm.Close()
		_ = ServeClockSyncStream(ctx, strm, run, clock)
	}
}

// protoMarshaler is the VT marshal subset used for length-prefixed framing.
type protoMarshaler interface {
	// MarshalVT encodes the message in protobuf wire format.
	MarshalVT() ([]byte, error)
}

// protoUnmarshaler is the VT unmarshal subset used for length-prefixed framing.
type protoUnmarshaler interface {
	// UnmarshalVT decodes the message from protobuf wire format.
	UnmarshalVT([]byte) error
}

// writeFramedProto writes a big-endian uint32 length prefix followed by the
// marshaled protobuf payload.
func writeFramedProto(w io.Writer, msg protoMarshaler) error {
	// Marshal the message and verify it fits within the wire frame limit.
	body, err := msg.MarshalVT()
	if err != nil {
		return err
	}
	bodyLen := len(body)
	if bodyLen < 0 || bodyLen > maxClockSyncFrameBytes {
		return errors.Errorf("clock sync frame size %d exceeds %d", bodyLen, maxClockSyncFrameBytes)
	}

	// Write the 4-byte length header and payload.
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(bodyLen))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	_, err = w.Write(body)
	return err
}

// readFramedProto reads a big-endian uint32 length-prefixed protobuf payload
// and unmarshals it into msg.
func readFramedProto(r io.Reader, msg protoUnmarshaler) error {
	// Read the 4-byte length header.
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > maxClockSyncFrameBytes {
		return errors.Errorf("clock sync frame size %d exceeds %d", n, maxClockSyncFrameBytes)
	}

	// Read and unmarshal the payload bytes.
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	return msg.UnmarshalVT(buf)
}

// _ is a type assertion.
var _ ClockOffsetProvider = (*ClockSyncEstimator)(nil)
