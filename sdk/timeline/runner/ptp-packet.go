package s4wave_timeline_runner

import (
	"encoding/binary"
	"math"

	"github.com/pkg/errors"
)

// IEEE 1588-2008 (PTPv2) UDP transport and wire-format constants.
const (
	// PTPEventPort is the IEEE 1588 UDP port for timed event messages (Sync,
	// Delay_Req).
	PTPEventPort = 319
	// PTPGeneralPort is the IEEE 1588 UDP port for general messages (Follow_Up,
	// Delay_Resp).
	PTPGeneralPort = 320
	// PTPPrimaryMulticastIP is the IEEE 1588 primary IPv4 multicast address.
	PTPPrimaryMulticastIP = "224.0.1.129"
	// PTPVersion2 is the PTPv2 protocol version field value.
	PTPVersion2 uint8 = 2
	// PTPHeaderSize is the fixed IEEE 1588v2 common message header length.
	PTPHeaderSize = 34
	// PTPTimestampSize is the IEEE 1588v2 timestamp length (48-bit s + 32-bit ns).
	PTPTimestampSize = 10
	// PTPSyncPacketSize is the encoded length of a Sync, Follow_Up, or Delay_Req
	// message in bytes.
	PTPSyncPacketSize = PTPHeaderSize + PTPTimestampSize
	// PTPDelayRespPacketSize is the encoded length of a Delay_Resp message in
	// bytes (header + receiveTimestamp + requestingPortIdentity).
	PTPDelayRespPacketSize = PTPHeaderSize + PTPTimestampSize + 10
	// PTPFlagTwoStep indicates a two-step Sync followed by a Follow_Up message.
	PTPFlagTwoStep uint16 = 0x0200
)

// PTPMessageType identifies the IEEE 1588v2 messageType field.
type PTPMessageType uint8

const (
	// PTPMessageSync is the master-to-slave event timestamp message.
	PTPMessageSync PTPMessageType = 0x0
	// PTPMessageDelayReq is the slave-to-master delay measurement request.
	PTPMessageDelayReq PTPMessageType = 0x1
	// PTPMessageFollowUp carries the precise Sync departure timestamp t1.
	PTPMessageFollowUp PTPMessageType = 0x8
	// PTPMessageDelayResp carries the master receive timestamp t4 for Delay_Req.
	PTPMessageDelayResp PTPMessageType = 0x9
)

// PTPPortIdentity uniquely identifies a PTP clock port (IEEE 1588-2008 5.3.5).
type PTPPortIdentity struct {
	// ClockID is the 8-byte IEEE EUI-64 clock identity.
	ClockID [8]byte
	// PortNumber is the 1-based port number on the clock.
	PortNumber uint16
}

// PTPMessage is a decoded IEEE 1588-2008 (PTPv2) Sync, Follow_Up, Delay_Req,
// or Delay_Resp packet.
type PTPMessage struct {
	// Type is the PTPv2 messageType nibble.
	Type PTPMessageType
	// Domain is the IEEE 1588 domainNumber (0 is the default domain).
	Domain uint8
	// Flags is the 16-bit PTPv2 flagField (for example PTPFlagTwoStep).
	Flags uint16
	// CorrectionNs is the integer nanosecond part of correctionField.
	CorrectionNs int64
	// SourcePort identifies the sending clock port.
	SourcePort PTPPortIdentity
	// SequenceID correlates Sync/Follow_Up and Delay_Req/Delay_Resp pairs.
	SequenceID uint16
	// LogMessageInterval is the signed log2 message interval field.
	LogMessageInterval int8
	// TimestampNs is the originTimestamp or receiveTimestamp in Unix nanoseconds.
	TimestampNs int64
	// RequestingPort identifies the slave port in a Delay_Resp message.
	RequestingPort PTPPortIdentity
}

// EncodePTPTimestamp encodes Unix nanoseconds into a 10-byte IEEE 1588v2
// timestamp (48-bit big-endian seconds + 32-bit big-endian nanoseconds).
func EncodePTPTimestamp(ns int64, dst []byte) error {
	// Reject negative timestamps and buffers smaller than 10 bytes.
	if len(dst) < PTPTimestampSize {
		return errors.Errorf("ptp timestamp buffer too short: %d", len(dst))
	}
	if ns < 0 {
		return errors.Errorf("ptp timestamp cannot be negative: %d", ns)
	}

	// Write the 48-bit big-endian seconds prefix.
	secs := uint64(ns) / 1_000_000_000
	dst[0] = byte((secs >> 40) & 0xff)
	dst[1] = byte((secs >> 32) & 0xff)
	dst[2] = byte((secs >> 24) & 0xff)
	dst[3] = byte((secs >> 16) & 0xff)
	dst[4] = byte((secs >> 8) & 0xff)
	dst[5] = byte(secs & 0xff)

	// Write the 32-bit big-endian sub-second nanoseconds suffix.
	subNs := uint32(uint64(ns) % 1_000_000_000)
	binary.BigEndian.PutUint32(dst[6:10], subNs)
	return nil
}

// DecodePTPTimestamp decodes a 10-byte IEEE 1588v2 timestamp into Unix
// nanoseconds.
func DecodePTPTimestamp(src []byte) (int64, error) {
	// Require a full 10-byte timestamp slice.
	if len(src) < PTPTimestampSize {
		return 0, errors.Errorf("ptp timestamp too short: %d", len(src))
	}

	// Reconstruct 48-bit seconds and validate the sub-second nanosecond field.
	secs := uint64(src[0])<<40 |
		uint64(src[1])<<32 |
		uint64(src[2])<<24 |
		uint64(src[3])<<16 |
		uint64(src[4])<<8 |
		uint64(src[5])
	subNs := binary.BigEndian.Uint32(src[6:10])
	if subNs >= 1_000_000_000 {
		return 0, errors.Errorf("ptp timestamp nanoseconds out of range: %d", subNs)
	}
	if secs > math.MaxInt64/1_000_000_000 {
		return 0, errors.Errorf("ptp timestamp seconds overflow int64 ns: %d", secs)
	}
	return int64(secs)*1_000_000_000 + int64(subNs), nil
}

// EncodePTPPacket serializes msg into IEEE 1588-2008 wire bytes.
func EncodePTPPacket(msg PTPMessage) ([]byte, error) {
	// Determine message length and controlField from messageType.
	msgLen := PTPSyncPacketSize
	var controlField uint8
	switch msg.Type {
	case PTPMessageSync:
		controlField = 0x00
	case PTPMessageDelayReq:
		controlField = 0x01
	case PTPMessageFollowUp:
		controlField = 0x02
	case PTPMessageDelayResp:
		controlField = 0x03
		msgLen = PTPDelayRespPacketSize
	default:
		return nil, errors.Errorf("unsupported ptp message type: 0x%x", uint8(msg.Type))
	}

	// Populate the version, length, domain, flags, and correction header fields.
	pkt := make([]byte, msgLen)
	pkt[0] = uint8(msg.Type) & 0x0f
	pkt[1] = PTPVersion2 & 0x0f
	binary.BigEndian.PutUint16(pkt[2:4], uint16(msgLen))
	pkt[4] = msg.Domain
	binary.BigEndian.PutUint16(pkt[6:8], msg.Flags)
	binary.BigEndian.PutUint64(pkt[8:16], uint64(msg.CorrectionNs<<16)) //nolint:gosec // IEEE 1588v2 encodes correctionField as signed big-endian int64.

	// Populate the sourcePortIdentity, sequenceId, controlField, and interval.
	copy(pkt[20:28], msg.SourcePort.ClockID[:])
	binary.BigEndian.PutUint16(pkt[28:30], msg.SourcePort.PortNumber)
	binary.BigEndian.PutUint16(pkt[30:32], msg.SequenceID)
	pkt[32] = controlField
	pkt[33] = byte(msg.LogMessageInterval) //nolint:gosec // IEEE 1588v2 encodes logMessageInterval as signed int8 wire byte.

	// Encode the 10-byte timestamp and optional Delay_Resp requesting port ID.
	if err := EncodePTPTimestamp(msg.TimestampNs, pkt[34:44]); err != nil {
		return nil, err
	}
	if msg.Type == PTPMessageDelayResp {
		copy(pkt[44:52], msg.RequestingPort.ClockID[:])
		binary.BigEndian.PutUint16(pkt[52:54], msg.RequestingPort.PortNumber)
	}
	return pkt, nil
}

// DecodePTPPacket parses IEEE 1588-2008 wire bytes into a PTPMessage.
func DecodePTPPacket(pkt []byte) (PTPMessage, error) {
	// Verify header size, PTPv2 version nibble, and declared message length.
	if len(pkt) < PTPSyncPacketSize {
		return PTPMessage{}, errors.Errorf("ptp packet too short: %d", len(pkt))
	}
	if version := pkt[1] & 0x0f; version != PTPVersion2 {
		return PTPMessage{}, errors.Errorf("unsupported ptp version: %d", version)
	}
	declaredLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	if declaredLen < PTPSyncPacketSize || declaredLen > len(pkt) {
		return PTPMessage{}, errors.Errorf("invalid ptp message length %d for packet size %d", declaredLen, len(pkt))
	}

	// Decode the common header fields and 10-byte timestamp.
	msgType := PTPMessageType(pkt[0] & 0x0f)
	ts, err := DecodePTPTimestamp(pkt[34:44])
	if err != nil {
		return PTPMessage{}, err
	}
	msg := PTPMessage{
		Type:               msgType,
		Domain:             pkt[4],
		Flags:              binary.BigEndian.Uint16(pkt[6:8]),
		CorrectionNs:       int64(binary.BigEndian.Uint64(pkt[8:16])) >> 16, //nolint:gosec // IEEE 1588v2 encodes correctionField as signed big-endian int64.
		SequenceID:         binary.BigEndian.Uint16(pkt[30:32]),
		LogMessageInterval: int8(pkt[33]), //nolint:gosec // IEEE 1588v2 encodes logMessageInterval as signed int8 wire byte.
		TimestampNs:        ts,
	}
	copy(msg.SourcePort.ClockID[:], pkt[20:28])
	msg.SourcePort.PortNumber = binary.BigEndian.Uint16(pkt[28:30])

	// Decode the requestingPortIdentity on Delay_Resp packets.
	if msgType == PTPMessageDelayResp {
		if declaredLen < PTPDelayRespPacketSize {
			return PTPMessage{}, errors.Errorf("ptp delay_resp too short: %d", declaredLen)
		}
		copy(msg.RequestingPort.ClockID[:], pkt[44:52])
		msg.RequestingPort.PortNumber = binary.BigEndian.Uint16(pkt[52:54])
	}
	return msg, nil
}
