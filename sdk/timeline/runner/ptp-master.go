package s4wave_timeline_runner

import (
	"context"
	"net"
	"sync"

	"github.com/pkg/errors"
)

// PTPMasterConfig configures an IEEE 1588v2 two-step PTP master clock.
type PTPMasterConfig struct {
	// Domain is the IEEE 1588 domainNumber served by this master.
	Domain uint8
	// PortID is the master's sourcePortIdentity.
	PortID PTPPortIdentity
	// Clock supplies master timestamps in Unix nanoseconds. Nil uses DefaultClock.
	Clock ClockFunc
}

// PTPMaster emits two-step IEEE 1588v2 Sync/Follow_Up pairs and answers
// Delay_Req messages with Delay_Resp over a PTPTransport.
type PTPMaster struct {
	// domain is the configured IEEE 1588 domainNumber.
	domain uint8
	// portID is the master's sourcePortIdentity.
	portID PTPPortIdentity
	// clock supplies master timestamps in nanoseconds.
	clock ClockFunc

	// mtx guards seq.
	mtx sync.Mutex
	// seq is the monotonically increasing Sync sequenceId.
	seq uint16
}

// NewPTPMaster constructs a PTPMaster from cfg.
func NewPTPMaster(cfg PTPMasterConfig) *PTPMaster {
	// Default the master clock and port number when unset.
	clock := cfg.Clock
	if clock == nil {
		clock = DefaultClock
	}
	portID := cfg.PortID
	if portID.PortNumber == 0 {
		portID.PortNumber = 1
	}
	return &PTPMaster{
		domain: cfg.Domain,
		portID: portID,
		clock:  clock,
	}
}

// SendSync transmits a two-step Sync on the event channel followed by a
// Follow_Up carrying the precise departure timestamp t1 on the general channel.
func (m *PTPMaster) SendSync(
	ctx context.Context,
	transport PTPTransport,
	eventDst net.Addr,
	generalDst net.Addr,
) (uint16, int64, error) {
	// Allocate the next Sync sequenceId under the mutex.
	m.mtx.Lock()
	m.seq++
	seq := m.seq
	m.mtx.Unlock()

	// Encode and transmit the two-step Sync event packet, capturing t1.
	t1 := m.clock()
	syncPkt, err := EncodePTPPacket(PTPMessage{
		Type:        PTPMessageSync,
		Domain:      m.domain,
		Flags:       PTPFlagTwoStep,
		SourcePort:  m.portID,
		SequenceID:  seq,
		TimestampNs: t1,
	})
	if err != nil {
		return 0, 0, err
	}
	if err := transport.SendEvent(ctx, syncPkt, eventDst); err != nil {
		return 0, 0, err
	}

	// Encode and transmit the matching Follow_Up carrying precise t1.
	followUpPkt, err := EncodePTPPacket(PTPMessage{
		Type:        PTPMessageFollowUp,
		Domain:      m.domain,
		SourcePort:  m.portID,
		SequenceID:  seq,
		TimestampNs: t1,
	})
	if err != nil {
		return 0, 0, err
	}
	if err := transport.SendGeneral(ctx, followUpPkt, generalDst); err != nil {
		return 0, 0, err
	}
	return seq, t1, nil
}

// HandleDelayReqOnce reads one Delay_Req packet from transport's event channel
// and replies with a Delay_Resp carrying the master receive timestamp t4.
func (m *PTPMaster) HandleDelayReqOnce(
	ctx context.Context,
	transport PTPTransport,
	replyGeneralDst net.Addr,
) error {
	// Read the next event datagram and decode it as a PTPv2 packet.
	var buf [128]byte
	n, src, recvNs, err := transport.RecvEvent(ctx, buf[:])
	if err != nil {
		return err
	}
	req, err := DecodePTPPacket(buf[:n])
	if err != nil {
		return err
	}
	if req.Type != PTPMessageDelayReq || req.Domain != m.domain {
		return nil
	}

	// Resolve the general reply destination when not explicitly overridden.
	dst := replyGeneralDst
	if dst == nil {
		if udpSrc, ok := src.(*net.UDPAddr); ok {
			dst = &net.UDPAddr{IP: udpSrc.IP, Port: PTPGeneralPort, Zone: udpSrc.Zone}
		} else {
			dst = src
		}
	}

	// Encode and send Delay_Resp carrying t4 and the requestingPortIdentity.
	respPkt, err := EncodePTPPacket(PTPMessage{
		Type:           PTPMessageDelayResp,
		Domain:         m.domain,
		SourcePort:     m.portID,
		SequenceID:     req.SequenceID,
		TimestampNs:    recvNs,
		RequestingPort: req.SourcePort,
	})
	if err != nil {
		return err
	}
	return transport.SendGeneral(ctx, respPkt, dst)
}

// ServeDelayRequests answers incoming Delay_Req packets until ctx is canceled
// or transport returns a non-context error.
func (m *PTPMaster) ServeDelayRequests(
	ctx context.Context,
	transport PTPTransport,
	replyGeneralDst net.Addr,
) error {
	// Process Delay_Req messages in a loop until cancellation or transport error.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.HandleDelayReqOnce(ctx, transport, replyGeneralDst); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return err
		}
	}
}
