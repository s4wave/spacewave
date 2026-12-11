package s4wave_timeline_runner

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"gotest.tools/v3/assert"
)

// injectedPTPAddr is a dummy net.Addr used by injectedPTPTransport in tests.
type injectedPTPAddr string

// Network returns the synthetic network name.
func (a injectedPTPAddr) Network() string {
	return "injected-ptp"
}

// String returns the synthetic endpoint label.
func (a injectedPTPAddr) String() string {
	return string(a)
}

// injectedPTPPacket carries one datagram and its simulated arrival timestamp.
type injectedPTPPacket struct {
	// data is the raw IEEE 1588v2 packet bytes.
	data []byte
	// src is the sender's synthetic address.
	src net.Addr
	// recvNs is the receiver's local timestamp when the packet arrives.
	recvNs int64
}

// injectedPTPTransport connects two endpoints in memory with deterministic
// one-way link delays and independent master/slave clocks.
type injectedPTPTransport struct {
	// localAddr is this endpoint's address.
	localAddr net.Addr
	// rxEvent receives event datagrams sent by the peer.
	rxEvent chan injectedPTPPacket
	// rxGeneral receives general datagrams sent by the peer.
	rxGeneral chan injectedPTPPacket
	// txEvent delivers event datagrams to the peer.
	txEvent chan injectedPTPPacket
	// txGeneral delivers general datagrams to the peer.
	txGeneral chan injectedPTPPacket
	// peerClock returns the peer's current clock timestamp in nanoseconds.
	peerClock ClockFunc
	// linkDelayNs returns the simulated one-way propagation delay for each send.
	linkDelayNs func() int64
}

// newInjectedPTPPair builds a connected (master, slave) pair of in-memory
// PTPTransports with controllable clocks and one-way link delays.
func newInjectedPTPPair(
	masterClock ClockFunc,
	slaveClock ClockFunc,
	masterToSlaveDelay func() int64,
	slaveToMasterDelay func() int64,
) (*injectedPTPTransport, *injectedPTPTransport) {
	// Allocate bidirectional event and general channels.
	m2sEvent := make(chan injectedPTPPacket, 16)
	m2sGeneral := make(chan injectedPTPPacket, 16)
	s2mEvent := make(chan injectedPTPPacket, 16)
	s2mGeneral := make(chan injectedPTPPacket, 16)

	// Wire master and slave endpoints with opposite channel directions.
	master := &injectedPTPTransport{
		localAddr:   injectedPTPAddr("master"),
		rxEvent:     s2mEvent,
		rxGeneral:   s2mGeneral,
		txEvent:     m2sEvent,
		txGeneral:   m2sGeneral,
		peerClock:   slaveClock,
		linkDelayNs: masterToSlaveDelay,
	}
	slave := &injectedPTPTransport{
		localAddr:   injectedPTPAddr("slave"),
		rxEvent:     m2sEvent,
		rxGeneral:   m2sGeneral,
		txEvent:     s2mEvent,
		txGeneral:   s2mGeneral,
		peerClock:   masterClock,
		linkDelayNs: slaveToMasterDelay,
	}
	return master, slave
}

// SendEvent queues pkt on the peer's event channel with simulated link delay.
func (t *injectedPTPTransport) SendEvent(ctx context.Context, pkt []byte, _ net.Addr) error {
	// Copy the packet and stamp the peer's arrival time including link delay.
	cp := append([]byte(nil), pkt...)
	item := injectedPTPPacket{
		data:   cp,
		src:    t.localAddr,
		recvNs: t.peerClock() + t.linkDelayNs(),
	}
	select {
	case t.txEvent <- item:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecvEvent pops the next event packet from rxEvent.
func (t *injectedPTPTransport) RecvEvent(ctx context.Context, buf []byte) (int, net.Addr, int64, error) {
	select {
	case item := <-t.rxEvent:
		n := copy(buf, item.data)
		return n, item.src, item.recvNs, nil
	case <-ctx.Done():
		return 0, nil, 0, ctx.Err()
	}
}

// SendGeneral queues pkt on the peer's general channel.
func (t *injectedPTPTransport) SendGeneral(ctx context.Context, pkt []byte, _ net.Addr) error {
	// Copy the packet and deliver it to the peer's general channel.
	cp := append([]byte(nil), pkt...)
	item := injectedPTPPacket{
		data:   cp,
		src:    t.localAddr,
		recvNs: t.peerClock() + t.linkDelayNs(),
	}
	select {
	case t.txGeneral <- item:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecvGeneral pops the next general packet from rxGeneral.
func (t *injectedPTPTransport) RecvGeneral(ctx context.Context, buf []byte) (int, net.Addr, int64, error) {
	select {
	case item := <-t.rxGeneral:
		n := copy(buf, item.data)
		return n, item.src, item.recvNs, nil
	case <-ctx.Done():
		return 0, nil, 0, ctx.Err()
	}
}

// Close is a no-op for the in-memory transport.
func (t *injectedPTPTransport) Close() error {
	return nil
}

// _ is a type assertion.
var _ PTPTransport = (*injectedPTPTransport)(nil)

// TestPTPPacketRoundtrip verifies IEEE 1588v2 Sync, Follow_Up, Delay_Req, and
// Delay_Resp wire serialization and validation.
func TestPTPPacketRoundtrip(t *testing.T) {
	// Encode a two-step Sync message carrying a transparent-clock correction.
	masterPort := PTPPortIdentity{ClockID: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}, PortNumber: 1}
	slavePort := PTPPortIdentity{ClockID: [8]byte{9, 8, 7, 6, 5, 4, 3, 2}, PortNumber: 2}
	syncMsg := PTPMessage{
		Type:         PTPMessageSync,
		Domain:       4,
		Flags:        PTPFlagTwoStep,
		CorrectionNs: 1250,
		SourcePort:   masterPort,
		SequenceID:   42,
		TimestampNs:  1_700_000_000_123_456_789,
	}
	rawSync, err := EncodePTPPacket(syncMsg)
	assert.NilError(t, err)

	// Verify the Sync wire length and decoded fields match exactly.
	assert.Equal(t, len(rawSync), PTPSyncPacketSize)
	gotSync, err := DecodePTPPacket(rawSync)
	assert.NilError(t, err)
	assert.Equal(t, gotSync, syncMsg)

	// Round-trip a 54-byte Delay_Resp packet with requestingPortIdentity.
	respMsg := PTPMessage{
		Type:           PTPMessageDelayResp,
		Domain:         4,
		CorrectionNs:   -350,
		SourcePort:     masterPort,
		SequenceID:     7,
		TimestampNs:    1_700_000_000_987_654_321,
		RequestingPort: slavePort,
	}
	rawResp, err := EncodePTPPacket(respMsg)
	assert.NilError(t, err)
	assert.Equal(t, len(rawResp), PTPDelayRespPacketSize)
	gotResp, err := DecodePTPPacket(rawResp)
	assert.NilError(t, err)
	assert.Equal(t, gotResp, respMsg)

	// Reject truncated packets and unsupported PTP versions.
	_, err = DecodePTPPacket(rawSync[:10])
	assert.Assert(t, err != nil)
	badVer := append([]byte(nil), rawSync...)
	badVer[1] = 1
	_, err = DecodePTPPacket(badVer)
	assert.Assert(t, err != nil)
}

// TestPTPInjectedTransportSubMillisecondConvergence proves sub-millisecond
// offset convergence across positive and negative clock skews and verifies
// queueing-jitter rejection over an injected transport.
func TestPTPInjectedTransportSubMillisecondConvergence(t *testing.T) {
	// Exercise both positive (+42.5 ms) and negative (-18.25 ms) master skews.
	cases := []struct {
		name   string
		skewNs int64
	}{
		{name: "positive-skew", skewNs: 42_500_000},
		{name: "negative-skew", skewNs: -18_250_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Configure simulated clocks with exact skewNs and physical time advancing with link delay.
			var baseNs atomic.Int64
			baseNs.Store(int64(100 * time.Second))
			slaveClock := func() int64 { return baseNs.Add(5_000) }
			masterClock := func() int64 { return baseNs.Load() + tc.skewNs }

			// Inject asymmetric queueing spikes on odd rounds and clean 120 us delay on even rounds.
			var round atomic.Int32
			m2sDelay := func() int64 {
				d := int64(120 * time.Microsecond)
				if round.Load()%2 == 1 {
					d = int64(3_500 * time.Microsecond)
				}
				baseNs.Add(d)
				return 0
			}
			s2mDelay := func() int64 {
				d := int64(120 * time.Microsecond)
				baseNs.Add(d)
				return 0
			}
			masterTx, slaveTx := newInjectedPTPPair(masterClock, slaveClock, m2sDelay, s2mDelay)

			// Start master Delay_Req responder and run 6 PTP exchanges.
			master := NewPTPMaster(PTPMasterConfig{
				Domain: 0,
				PortID: PTPPortIdentity{ClockID: [8]byte{0xaa, 0xbb}, PortNumber: 1},
				Clock:  masterClock,
			})
			provider := NewPTPClockProvider(PTPConfig{
				Enabled:    true,
				Domain:     0,
				PortID:     PTPPortIdentity{ClockID: [8]byte{0x11, 0x22}, PortNumber: 1},
				WindowSize: 6,
				Clock:      slaveClock,
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				_ = master.ServeDelayRequests(ctx, masterTx, nil)
			}()

			// Run exchanges mixing noisy and clean rounds.
			for i := range int32(6) {
				round.Store(i)
				_, _, err := master.SendSync(ctx, masterTx, nil, nil)
				assert.NilError(t, err)
				_, err = provider.ExchangeOnce(ctx, slaveTx, nil)
				assert.NilError(t, err)
			}

			// Verify min-delay filtering converges well within 1 ms of true skew.
			offset, ok := provider.OffsetNs()
			assert.Assert(t, ok)
			assert.Equal(t, provider.Source(), ClockOffsetSourcePTP)
			errNs := offset - tc.skewNs
			if errNs < 0 {
				errNs = -errNs
			}
			assert.Assert(t, errNs < int64(time.Millisecond), "offset error %d ns exceeds 1 ms", errNs)

			// Confirm the filtered one-way mean path delay stays sub-millisecond.
			delayNs, ok := provider.MeanPathDelayNs()
			assert.Assert(t, ok)
			assert.Assert(t, delayNs < int64(time.Millisecond), "mean path delay %d ns exceeds 1 ms", delayNs)
		})
	}
}

// TestPTPUDPLoopbackSubMillisecondConvergence runs PTPMaster and
// PTPClockProvider over real UDP loopback sockets (127.0.0.1:0) with a known
// +75 ms master clock offset and verifies sub-millisecond convergence under -race.
func TestPTPUDPLoopbackSubMillisecondConvergence(t *testing.T) {
	// Bind ephemeral loopback UDP sockets for the master clock.
	const targetSkewNs = int64(75 * time.Millisecond)
	slaveClock := DefaultClock
	masterClock := func() int64 { return DefaultClock() + targetSkewNs }
	masterTx, err := ListenPTPUDPTransport("127.0.0.1:0", "127.0.0.1:0", masterClock)
	assert.NilError(t, err)
	defer masterTx.Close()

	// Bind ephemeral loopback UDP sockets for the slave clock.
	slaveTx, err := ListenPTPUDPTransport("127.0.0.1:0", "127.0.0.1:0", slaveClock)
	assert.NilError(t, err)
	defer slaveTx.Close()

	// Start the master Delay_Req responder targeting the slave's general socket.
	master := NewPTPMaster(PTPMasterConfig{
		Domain: 0,
		PortID: PTPPortIdentity{ClockID: [8]byte{0x01, 0x02, 0x03}, PortNumber: 1},
		Clock:  masterClock,
	})
	provider := NewPTPClockProvider(PTPConfig{
		Enabled:    true,
		Domain:     0,
		PortID:     PTPPortIdentity{ClockID: [8]byte{0x04, 0x05, 0x06}, PortNumber: 1},
		WindowSize: 8,
		Clock:      slaveClock,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = master.ServeDelayRequests(ctx, masterTx, slaveTx.GeneralAddr())
	})

	// Perform 8 two-step UDP loopback PTP exchanges.
	for range 8 {
		_, _, sendErr := master.SendSync(ctx, masterTx, slaveTx.EventAddr(), slaveTx.GeneralAddr())
		assert.NilError(t, sendErr)
		_, exErr := provider.ExchangeOnce(ctx, slaveTx, masterTx.EventAddr())
		assert.NilError(t, exErr)
	}
	cancel()
	wg.Wait()

	// Confirm the estimated offset converges within < 1 ms of targetSkewNs.
	offset, ok := provider.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, provider.SampleCount(), 8)
	assert.Equal(t, provider.Source(), ClockOffsetSourcePTP)
	diffNs := offset - targetSkewNs
	if diffNs < 0 {
		diffNs = -diffNs
	}
	assert.Assert(t, diffNs < int64(time.Millisecond), "UDP loopback PTP offset error %d ns >= 1 ms", diffNs)

	// Confirm RemoteTimeNs applies the converged PTP offset.
	remote, ok := provider.RemoteTimeNs(1_000_000_000)
	assert.Assert(t, ok)
	assert.Equal(t, remote, 1_000_000_000+offset)
}

// TestPTPDisabledAndUnavailableFallbackToRTT verifies that
// CompositeClockOffsetProvider falls back cleanly to Bifrost RTT sync when PTP
// is disabled, unavailable, or stale, and promotes to PTP once synced.
func TestPTPDisabledAndUnavailableFallbackToRTT(t *testing.T) {
	// Seed a Bifrost RTT estimator with a valid +30 ms offset.
	const rttOffsetNs = int64(30 * time.Millisecond)
	rttEst := NewClockSyncEstimator(4)
	rttEst.Record(ClockSyncSample{Seq: 1, RTTNs: int64(4 * time.Millisecond), OffsetNs: rttOffsetNs})
	assert.Equal(t, rttEst.Source(), ClockOffsetSourceRTT)

	// Case 1: Opt-in PTP disabled refuses ExchangeOnce and falls back to RTT.
	disabledPTP := NewPTPClockProvider(PTPConfig{Enabled: false})
	_, err := disabledPTP.ExchangeOnce(t.Context(), nil, nil)
	assert.Assert(t, errors.Is(err, ErrPTPDisabled))
	compDisabled := NewCompositeClockOffsetProvider(disabledPTP, rttEst, false)
	off, ok := compDisabled.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, off, rttOffsetNs)
	assert.Equal(t, compDisabled.Source(), ClockOffsetSourceRTT)

	// Case 2: PTP enabled but no LAN master available yet falls back to RTT.
	var nowNs atomic.Int64
	nowNs.Store(int64(10 * time.Second))
	ptpProv := NewPTPClockProvider(PTPConfig{
		Enabled:      true,
		StaleTimeout: 500 * time.Millisecond,
		Clock:        func() int64 { return nowNs.Load() },
	})
	comp := NewCompositeClockOffsetProvider(ptpProv, rttEst, true)
	off, ok = comp.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, off, rttOffsetNs)
	assert.Equal(t, comp.Source(), ClockOffsetSourceRTT)

	// Case 3: Once PTP acquires a fresh sample, Composite promotes to PTP.
	const ptpOffsetNs = int64(30_120_000)
	ptpProv.Record(PTPSample{
		SequenceID:      1,
		MeanPathDelayNs: int64(80 * time.Microsecond),
		OffsetNs:        ptpOffsetNs,
		UpdatedAtNs:     nowNs.Load(),
	})
	off, ok = comp.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, off, ptpOffsetNs)
	assert.Equal(t, comp.Source(), ClockOffsetSourcePTP)

	// Case 4: When PTP goes stale (LAN master lost), Composite falls back to RTT.
	nowNs.Add(int64(time.Second))
	off, ok = comp.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, off, rttOffsetNs)
	assert.Equal(t, comp.Source(), ClockOffsetSourceRTT)
}
