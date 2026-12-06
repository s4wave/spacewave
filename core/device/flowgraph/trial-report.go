package device_flowgraph

import "time"

// TrialRollbackReport records a device-local rollback to report on reconnect.
type TrialRollbackReport struct {
	// FlowgraphKey identifies the Flowgraph whose trial rolled back.
	FlowgraphKey string
	// TrialID identifies the trial revision that expired unconfirmed.
	TrialID string
	// AcceptedRevision is the confirmed base revision restored locally.
	AcceptedRevision uint64
	// RolledBackAt is when the local deadline triggered restoration.
	RolledBackAt time.Time
	// Reported becomes true once the Device publishes this rollback after reconnecting.
	Reported bool
}
