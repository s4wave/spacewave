package s4wave_timeline_sacn

import (
	"context"
	"sync"

	"github.com/pkg/errors"
)

// DefaultPriority is the E1.31 default source priority.
const DefaultPriority uint8 = 100

// DefaultSourceName is the source name used when none is configured.
const DefaultSourceName = "spacewave"

// Sender encodes DMX512 universes as E1.31 data packets with per-universe
// sequence numbers and sends them on a Transport. It is safe for concurrent
// use.
type Sender struct {
	// transport carries encoded packets.
	transport Transport
	// cid is the component identifier stamped on every packet.
	cid [16]byte
	// sourceName is the source name stamped on every packet.
	sourceName string
	// priority is the priority stamped on every packet.
	priority uint8

	// mtx guards the fields below.
	mtx sync.Mutex
	// seq is the next sequence number by universe.
	seq map[uint16]uint8
	// buf is the reused encode buffer.
	buf []byte
}

// NewSender builds a Sender on transport. An empty sourceName defaults to
// DefaultSourceName and a zero priority defaults to DefaultPriority.
func NewSender(transport Transport, cid [16]byte, sourceName string, priority uint8) (*Sender, error) {
	// Default the source name and priority, then check them.
	if transport == nil {
		return nil, errors.New("sacn sender transport is nil")
	}
	if sourceName == "" {
		sourceName = DefaultSourceName
	}
	if priority == 0 {
		priority = DefaultPriority
	}
	probe := &DataPacket{SourceName: sourceName, Priority: priority, Universe: 1}
	if err := probe.Validate(); err != nil {
		return nil, err
	}
	return &Sender{
		transport:  transport,
		cid:        cid,
		sourceName: sourceName,
		priority:   priority,
		seq:        make(map[uint16]uint8),
	}, nil
}

// Send encodes slots as the next packet for universe and sends it. Holding
// the lock across the send keeps each universe's packets in sequence order.
func (s *Sender) Send(ctx context.Context, universe uint16, slots []byte, options uint8) error {
	// Serialize encoding and sending under the sender lock.
	s.mtx.Lock()
	defer s.mtx.Unlock()

	// Encode the next sequence number for the universe into the shared buffer.
	pkt := &DataPacket{
		CID:        s.cid,
		SourceName: s.sourceName,
		Priority:   s.priority,
		Sequence:   s.seq[universe],
		Options:    options,
		Universe:   universe,
		Slots:      slots,
	}
	buf, err := pkt.AppendBinary(s.buf[:0])
	if err != nil {
		return err
	}
	s.buf = buf
	s.seq[universe]++

	// Send the encoded packet on the transport.
	return s.transport.SendPacket(ctx, universe, buf)
}
