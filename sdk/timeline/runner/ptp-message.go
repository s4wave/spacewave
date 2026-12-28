package s4wave_timeline_runner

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
