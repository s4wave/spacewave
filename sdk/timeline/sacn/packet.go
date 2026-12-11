// Package s4wave_timeline_sacn encodes and decodes ANSI E1.31 (sACN)
// streaming DMX512 data packets and sends them over an injectable UDP or
// in-process loopback transport.
package s4wave_timeline_sacn

import (
	"bytes"
	"encoding/binary"
	"net"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

const (
	// Port is the E1.31 UDP port.
	Port = 5568
	// MaxSlots is the number of DMX512 data slots one packet carries.
	MaxSlots = s4wave_timeline.DMXUniverseSize
	// headerSize is the byte offset of the first DMX512 data slot.
	headerSize = 126
	// sourceNameSize is the fixed width of the UTF-8 source name field.
	sourceNameSize = 64
	// vectorRootData is VECTOR_ROOT_E131_DATA.
	vectorRootData = 0x00000004
	// vectorFramingData is VECTOR_E131_DATA_PACKET.
	vectorFramingData = 0x00000002
	// vectorDMPSetProperty is VECTOR_DMP_SET_PROPERTY.
	vectorDMPSetProperty = 0x02
	// dmpAddressType is the DMP address and data type for E1.31.
	dmpAddressType = 0xa1
	// flagsHigh is the PDU flags nibble set on every length field.
	flagsHigh = 0x7000
)

// Option bits carried in the framing layer options field.
const (
	// OptionPreview marks data for visualizers only.
	OptionPreview uint8 = 0x80
	// OptionStreamTerminated tells receivers the source stopped sending.
	OptionStreamTerminated uint8 = 0x40
	// OptionForceSynchronization keeps receivers synchronized when sync stops.
	OptionForceSynchronization uint8 = 0x20
)

// acnPacketIdentifier is the 12-byte ACN packet identifier "ASC-E1.17".
var acnPacketIdentifier = [12]byte{0x41, 0x53, 0x43, 0x2d, 0x45, 0x31, 0x2e, 0x31, 0x37, 0x00, 0x00, 0x00}

// DataPacket is one E1.31 data packet carrying DMX512 slots for one universe
// with the null start code.
type DataPacket struct {
	// CID is the sender's component identifier (a UUID).
	CID [16]byte
	// SourceName is the UTF-8 source name, at most 63 bytes.
	SourceName string
	// Priority is the source priority, from 0 to 200.
	Priority uint8
	// SyncAddress is the synchronization universe, or zero for none.
	SyncAddress uint16
	// Sequence is the per-universe sequence number.
	Sequence uint8
	// Options holds the preview, stream-terminated, and force-sync bits.
	Options uint8
	// Universe is the universe number, from 1 to 63999.
	Universe uint16
	// Slots holds up to 512 DMX512 data slots after the start code.
	Slots []byte
}

// MulticastAddr returns the E1.31 multicast group and port for universe.
func MulticastAddr(universe uint16) *net.UDPAddr {
	ip := net.IPv4(239, 255, 0, 0)
	binary.BigEndian.PutUint16(ip[len(ip)-2:], universe)
	return &net.UDPAddr{IP: ip, Port: Port}
}

// Validate checks the packet's universe, priority, source name, and slot count.
func (p *DataPacket) Validate() error {
	// Require a universe and priority inside the E1.31 ranges.
	if p.Universe == 0 || p.Universe > s4wave_timeline.MaxDMXUniverse {
		return errors.Errorf("sacn universe %d out of range 1-%d", p.Universe, s4wave_timeline.MaxDMXUniverse)
	}
	if p.Priority > 200 {
		return errors.Errorf("sacn priority %d out of range 0-200", p.Priority)
	}

	// Require a source name and slots that fit their fixed fields.
	if len(p.SourceName) >= sourceNameSize {
		return errors.Errorf("sacn source name is %d bytes, want at most %d", len(p.SourceName), sourceNameSize-1)
	}
	if len(p.Slots) > MaxSlots {
		return errors.Errorf("sacn packet has %d slots, want at most %d", len(p.Slots), MaxSlots)
	}
	return nil
}

// AppendBinary appends the encoded E1.31 data packet to b.
func (p *DataPacket) AppendBinary(b []byte) ([]byte, error) {
	// Validate the fields before encoding the fixed layout.
	if err := p.Validate(); err != nil {
		return b, err
	}
	total := headerSize + len(p.Slots)
	base := len(b)
	b = append(b, make([]byte, total)...)
	pkt := b[base:]

	// Encode the root layer: preamble, ACN identifier, PDU length, and CID.
	binary.BigEndian.PutUint16(pkt[0:], 0x0010)
	copy(pkt[4:16], acnPacketIdentifier[:])
	binary.BigEndian.PutUint16(pkt[16:], pduLength(total-16))
	binary.BigEndian.PutUint32(pkt[18:], vectorRootData)
	copy(pkt[22:38], p.CID[:])

	// Encode the framing layer: source name, priority, sequence, and universe.
	binary.BigEndian.PutUint16(pkt[38:], pduLength(total-38))
	binary.BigEndian.PutUint32(pkt[40:], vectorFramingData)
	copy(pkt[44:44+sourceNameSize], p.SourceName)
	pkt[108] = p.Priority
	binary.BigEndian.PutUint16(pkt[109:], p.SyncAddress)
	pkt[111] = p.Sequence
	pkt[112] = p.Options
	binary.BigEndian.PutUint16(pkt[113:], p.Universe)

	// Encode the DMP layer with the null start code and the DMX512 slots.
	binary.BigEndian.PutUint16(pkt[115:], pduLength(total-115))
	pkt[117] = vectorDMPSetProperty
	pkt[118] = dmpAddressType
	binary.BigEndian.PutUint16(pkt[121:], 0x0001)
	binary.BigEndian.PutUint16(pkt[123:], uint16(len(p.Slots)+1)) //nolint:gosec // Validate caps the slots at 512.
	copy(pkt[headerSize:], p.Slots)
	return b, nil
}

// pduLength returns a PDU flags and length field for a PDU of n bytes.
func pduLength(n int) uint16 {
	return flagsHigh | uint16(n) //nolint:gosec // Validate caps a packet at 638 bytes.
}

// MarshalBinary encodes the E1.31 data packet.
func (p *DataPacket) MarshalBinary() ([]byte, error) {
	return p.AppendBinary(nil)
}

// UnmarshalBinary decodes an E1.31 data packet with the null start code,
// checking the identifier, vectors, and PDU lengths. Slots alias b.
func (p *DataPacket) UnmarshalBinary(b []byte) error {
	// Require the full header and the ACN packet identifier.
	if len(b) < headerSize {
		return errors.Errorf("sacn packet is %d bytes, want at least %d", len(b), headerSize)
	}
	if !bytes.Equal(b[4:16], acnPacketIdentifier[:]) {
		return errors.New("sacn packet identifier mismatch")
	}

	// Require the E1.31 data vectors on every layer and the null start code.
	if binary.BigEndian.Uint32(b[18:]) != vectorRootData ||
		binary.BigEndian.Uint32(b[40:]) != vectorFramingData ||
		b[117] != vectorDMPSetProperty || b[118] != dmpAddressType {
		return errors.New("sacn packet is not an E1.31 data packet")
	}
	if b[125] != 0 {
		return errors.Errorf("sacn start code %#x is not the null start code", b[125])
	}

	// Require the DMP property count to agree with the PDU length.
	count := int(binary.BigEndian.Uint16(b[123:]))
	if count == 0 || headerSize+count-1 != len(b) || int(binary.BigEndian.Uint16(b[115:])&0x0fff) != len(b)-115 {
		return errors.New("sacn packet length mismatch")
	}

	// Decode the framing-layer fields.
	copy(p.CID[:], b[22:38])
	p.SourceName = string(bytes.TrimRight(b[44:44+sourceNameSize], "\x00"))
	p.Priority = b[108]
	p.SyncAddress = binary.BigEndian.Uint16(b[109:])
	p.Sequence = b[111]
	p.Options = b[112]
	p.Universe = binary.BigEndian.Uint16(b[113:])

	// Alias the slot data and check the decoded ranges.
	p.Slots = b[headerSize:]
	return p.Validate()
}
