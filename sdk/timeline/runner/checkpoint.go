package s4wave_timeline_runner

import "context"

// CheckpointStore persists and loads the minimal durable RunCheckpoint needed
// to preserve holds and disarm live runs across daemon restarts.
type CheckpointStore interface {
	// LoadCheckpoint returns the persisted RunCheckpoint, or nil when none exists.
	LoadCheckpoint(ctx context.Context) (*RunCheckpoint, error)
	// SaveCheckpoint atomically persists cp so a subsequent daemon restart
	// recovers the latest hold or disarmed state.
	SaveCheckpoint(ctx context.Context, cp *RunCheckpoint) error
}

// CheckpointObjectKey returns the deterministic World object key storing the
// durable RunCheckpoint for one placed timeline-runner Flowgraph node.
func CheckpointObjectKey(flowgraphKey, nodeID string) string {
	return "timeline-runner/checkpoint/" + flowgraphKey + "/" + nodeID
}
