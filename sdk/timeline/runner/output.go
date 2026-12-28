package s4wave_timeline_runner

import "context"

// OutputCommandKind identifies one live directive sent from RunService to a
// named armed Output target.
type OutputCommandKind int

const (
	// OutputCommandArm loads safety bounds and arms the named output.
	OutputCommandArm OutputCommandKind = iota + 1
	// OutputCommandPlay starts or resumes live execution on the named output.
	OutputCommandPlay
	// OutputCommandHold pauses live motion cleanly at a gate or operator hold.
	OutputCommandHold
	// OutputCommandStop commands a safe stop and requests stop confirmation.
	OutputCommandStop
	// OutputCommandEStop commands an immediate emergency halt.
	OutputCommandEStop
)

// OutputCommand carries one live directive delivered to a named Output target.
type OutputCommand struct {
	// OutputID identifies the target output.
	OutputID string
	// Kind selects the live command being delivered.
	Kind OutputCommandKind
	// TimelineNs is the run playhead position in nanoseconds.
	TimelineNs uint64
	// SegmentID is the gate segment ID for Hold commands when applicable.
	SegmentID string
	// Reason describes why Stop or E-stop was issued when present.
	Reason string
}

// Output is one physical or logical output target driven only by an armed live
// TimelineRun. Simulation, replay, scrubbing, looping, and editing never invoke
// Output methods.
type Output interface {
	// SendLiveCommand delivers an arm, play, or hold directive to this output.
	SendLiveCommand(ctx context.Context, cmd OutputCommand) error
	// StopOutput commands a safe stop or E-stop and reports whether the output
	// confirmed stopped. Returning Confirmed=false or a non-nil error leaves the
	// output status UNKNOWN and blocks rearming until readiness is checked again.
	StopOutput(ctx context.Context, cmd OutputCommand) (OutputStopResult, error)
	// CheckReadiness probes whether this output is safe and ready to arm again.
	CheckReadiness(ctx context.Context, outputID string) (OutputStopResult, error)
}
