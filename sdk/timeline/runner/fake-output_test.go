package s4wave_timeline_runner

import (
	"context"
	"slices"
	"sync"
)

// fakeOutput records every live command, stop request, and readiness probe
// received from RunService so tests can count calls and simulate silent stops
// or blocking arm/stop hooks.
type fakeOutput struct {
	// mtx guards all counters, command history, and response flags.
	mtx sync.Mutex
	// confirmStop controls whether StopOutput confirms stopped or stays silent.
	confirmStop bool
	// stopDetail is the detail returned on StopOutput when confirmStop is true.
	stopDetail string
	// ready controls whether CheckReadiness confirms ready or stays silent.
	ready bool
	// readyDetail is the detail returned on CheckReadiness when ready is true.
	readyDetail string
	// armErr optionally causes OutputCommandArm to fail.
	armErr error
	// onArm optionally runs outside mtx before SendLiveCommand returns for Arm.
	onArm func(ctx context.Context)
	// onStop optionally runs outside mtx before StopOutput returns.
	onStop func(ctx context.Context)
	// liveCommands records every SendLiveCommand received in order.
	liveCommands []OutputCommand
	// stopCommands records every StopOutput received in order.
	stopCommands []OutputCommand
	// readinessChecks counts CheckReadiness calls.
	readinessChecks int
}

// newFakeOutput constructs a responsive fakeOutput that confirms stops and
// reports ready by default.
func newFakeOutput() *fakeOutput {
	return &fakeOutput{
		confirmStop: true,
		stopDetail:  "Stopped cleanly",
		ready:       true,
		readyDetail: "Ready",
	}
}

// SetConfirmStop configures whether StopOutput confirms or stays silent.
func (f *fakeOutput) SetConfirmStop(confirm bool, detail string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.confirmStop = confirm
	f.stopDetail = detail
}

// SetReady configures whether CheckReadiness confirms ready or stays silent.
func (f *fakeOutput) SetReady(ready bool, detail string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.ready = ready
	f.readyDetail = detail
}

// SetArmError configures an error returned when OutputCommandArm is delivered.
func (f *fakeOutput) SetArmError(err error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.armErr = err
}

// SetOnArm installs an optional hook executed outside f.mtx on OutputCommandArm.
func (f *fakeOutput) SetOnArm(fn func(ctx context.Context)) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.onArm = fn
}

// SetOnStop installs an optional hook executed outside f.mtx on StopOutput.
func (f *fakeOutput) SetOnStop(fn func(ctx context.Context)) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.onStop = fn
}

// SendLiveCommand records cmd and returns armErr when arming is configured to fail.
func (f *fakeOutput) SendLiveCommand(ctx context.Context, cmd OutputCommand) error {
	// Capture the optional arm hook and arm error under f.mtx.
	f.mtx.Lock()
	f.liveCommands = append(f.liveCommands, cmd)
	onArm := f.onArm
	armErr := f.armErr
	f.mtx.Unlock()

	// Run any blocking arm hook outside f.mtx before returning.
	if cmd.Kind == OutputCommandArm && onArm != nil {
		onArm(ctx)
	}
	if cmd.Kind == OutputCommandArm && armErr != nil {
		return armErr
	}
	return nil
}

// StopOutput records cmd and either confirms stopped or stays silent.
func (f *fakeOutput) StopOutput(ctx context.Context, cmd OutputCommand) (OutputStopResult, error) {
	// Capture the optional stop hook under f.mtx before running it outside lock.
	f.mtx.Lock()
	onStop := f.onStop
	f.mtx.Unlock()
	if onStop != nil {
		onStop(ctx)
	}

	// Record the stop command and return the configured confirmation result.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.stopCommands = append(f.stopCommands, cmd)
	if !f.confirmStop {
		return OutputStopResult{Confirmed: false}, nil
	}
	return OutputStopResult{Confirmed: true, Detail: f.stopDetail}, nil
}

// CheckReadiness records one readiness probe and returns the configured status.
func (f *fakeOutput) CheckReadiness(_ context.Context, _ string) (OutputStopResult, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.readinessChecks++
	if !f.ready {
		return OutputStopResult{Confirmed: false}, nil
	}
	return OutputStopResult{Confirmed: true, Detail: f.readyDetail}, nil
}

// TotalCalls returns the combined count of live commands, stop requests, and
// readiness probes received by this fake output.
func (f *fakeOutput) TotalCalls() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return len(f.liveCommands) + len(f.stopCommands) + f.readinessChecks
}

// LiveAndStopCalls returns the count of live and stop commands received.
func (f *fakeOutput) LiveAndStopCalls() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return len(f.liveCommands) + len(f.stopCommands)
}

// LiveKinds returns the ordered kinds of SendLiveCommand calls received.
func (f *fakeOutput) LiveKinds() []OutputCommandKind {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	out := make([]OutputCommandKind, 0, len(f.liveCommands))
	for _, cmd := range f.liveCommands {
		out = append(out, cmd.Kind)
	}
	return out
}

// StopCommands returns a snapshot of all StopOutput commands received.
func (f *fakeOutput) StopCommands() []OutputCommand {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return slices.Clone(f.stopCommands)
}

// ReadinessCalls returns the count of CheckReadiness calls received.
func (f *fakeOutput) ReadinessCalls() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.readinessChecks
}

// _ is a type assertion.
var _ Output = (*fakeOutput)(nil)
