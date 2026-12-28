package s4wave_timeline_runner

import "sync"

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
