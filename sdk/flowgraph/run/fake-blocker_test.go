package flowgraph_run_test

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	forge_target "github.com/s4wave/spacewave/forge/target"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// fakeBlockerID is the controller ID of the controllable blocking Step exec.
const fakeBlockerID = "test/fake-blocker"

// fakeBlockerConfig identifies one fake blocking Step target.
type fakeBlockerConfig struct {
	*flowgraph_run.Config
}

// GetConfigID returns the fake blocker config ID.
func (c *fakeBlockerConfig) GetConfigID() string {
	return fakeBlockerID
}

// EqualsConfig reports whether other matches c.
func (c *fakeBlockerConfig) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*fakeBlockerConfig)
	return ok && c.EqualVT(oc.Config)
}

// fakeBlocker blocks Step executions until release is closed or ctx is
// canceled, allowing tests to observe and pause in-flight activations cleanly.
type fakeBlocker struct {
	// calls counts how many executions started.
	calls atomic.Int32
	// canceled counts how many executions observed context cancellation.
	canceled atomic.Int32
	// startedCh notifies once per started execution.
	startedCh chan struct{}
	// mtx guards releaseCh.
	mtx sync.Mutex
	// releaseCh unblocks waiting executions when closed.
	releaseCh chan struct{}
}

// newFakeBlocker constructs a fakeBlocker whose executions block until release.
func newFakeBlocker() *fakeBlocker {
	return &fakeBlocker{
		startedCh: make(chan struct{}, 16),
		releaseCh: make(chan struct{}),
	}
}

// release unblocks every current and future execution.
func (f *fakeBlocker) release() {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	select {
	case <-f.releaseCh:
	default:
		close(f.releaseCh)
	}
}

// releaseChannel returns the current release channel under lock.
func (f *fakeBlocker) releaseChannel() <-chan struct{} {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.releaseCh
}

// GetConfigID returns the fake blocker config ID.
func (f *fakeBlocker) GetConfigID() string {
	return fakeBlockerID
}

// GetControllerID returns the fake blocker controller ID.
func (f *fakeBlocker) GetControllerID() string {
	return fakeBlockerID
}

// ConstructConfig constructs an empty fakeBlockerConfig.
func (f *fakeBlocker) ConstructConfig() config.Config {
	return &fakeBlockerConfig{Config: &flowgraph_run.Config{}}
}

// Construct constructs one fake blocker execution controller.
func (f *fakeBlocker) Construct(
	_ context.Context,
	_ config.Config,
	_ controller.ConstructOpts,
) (controller.Controller, error) {
	return &fakeBlockerExec{blocker: f}, nil
}

// GetVersion returns the fake blocker factory version.
func (f *fakeBlocker) GetVersion() controller.Version {
	return flowgraph_run.Version
}

// step constructs a Step node wired to fakeBlocker.
func (f *fakeBlocker) step(
	e *env,
	inputs []string,
	effect *s4wave_flowgraph.FlowgraphEffect,
) *s4wave_flowgraph.FlowgraphNode {
	// Resolve the Forge Target invoking test/fake-blocker with a "done" output.
	target, err := target_json.ResolveYAML(e.ctx, e.tb.Bus, []byte(`
outputs:
  - name: "done"
    outputType: OutputType_EXEC
    execOutput: "done"
exec:
  controller:
    id: test/fake-blocker
    config:
      engineId: "test"
      objectKey: "blocker"
`))
	if err != nil {
		e.t.Fatal(err)
	}

	// Build the Step node with its declared inputs, "done" output, and optional effect.
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
			Target: target,
			Effect: effect,
		}},
	}
	for _, in := range inputs {
		node.Ports = append(node.Ports, port(in, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	node.Ports = append(node.Ports, port("done", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT))
	return node
}

// fakeBlockerExec runs one activation of fakeBlocker.
type fakeBlockerExec struct {
	// blocker holds the shared blocking channels and counters.
	blocker *fakeBlocker
	// handle publishes outputs once unblocked.
	handle forge_target.ExecControllerHandle
}

// GetControllerInfo returns controller metadata.
func (e *fakeBlockerExec) GetControllerInfo() *controller.Info {
	return controller.NewInfo(fakeBlockerID, flowgraph_run.Version, "fake blocker step exec")
}

// InitForgeExecController stores the Forge exec handle.
func (e *fakeBlockerExec) InitForgeExecController(
	_ context.Context,
	_ forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	e.handle = handle
	return nil
}

// Execute blocks until the blocker is released or ctx is canceled, then writes
// the "done" blob output.
func (e *fakeBlockerExec) Execute(ctx context.Context) error {
	// Announce startup and wait for either release or cancellation.
	e.blocker.calls.Add(1)
	select {
	case e.blocker.startedCh <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		e.blocker.canceled.Add(1)
		return context.Canceled
	case <-e.blocker.releaseChannel():
	}

	// Publish the confirmed "done" output blob.
	seed := forge_value.NewValueWithBlockRef("", nil)
	val, err := forge_target.AccessValue(ctx, e.handle, seed, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlob(ctx, 2, bytes.NewReader([]byte("ok")), bcs, nil)
		return err
	})
	if err != nil {
		return err
	}
	val.Name = "done"
	return e.handle.SetOutputs(ctx, forge_value.ValueSlice{val}, true)
}

// HandleDirective resolves no directives.
func (e *fakeBlockerExec) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases nothing.
func (e *fakeBlockerExec) Close() error {
	return nil
}

// _ is a type assertion.
var (
	_ config.Config               = (*fakeBlockerConfig)(nil)
	_ controller.Factory          = (*fakeBlocker)(nil)
	_ forge_target.ExecController = (*fakeBlockerExec)(nil)
)
