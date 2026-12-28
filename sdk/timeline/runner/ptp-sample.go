package s4wave_timeline_runner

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
