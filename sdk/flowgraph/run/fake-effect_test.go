package flowgraph_run_test

import (
	"bytes"
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	forge_target "github.com/s4wave/spacewave/forge/target"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	"github.com/sirupsen/logrus"
)

// fakeEffectID is the controller ID of the fake external effect exec.
const fakeEffectID = "test/fake-effect"

// fakeEffectConfig identifies one fake external effect Step target.
type fakeEffectConfig struct {
	*flowgraph_run.Config
}

// GetConfigID returns the fake effect config ID.
func (c *fakeEffectConfig) GetConfigID() string {
	return fakeEffectID
}

// EqualsConfig reports whether other matches c.
func (c *fakeEffectConfig) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*fakeEffectConfig)
	return ok && c.EqualVT(oc.Config)
}

// fakeEffect simulates an external side effect that increments calls on every
// execution and loses its reply (returning an error after acting) while
// loseReply is true.
type fakeEffect struct {
	// calls counts how many times the external side effect actually executed.
	calls atomic.Int32
	// loseReply makes Execute fail after incrementing calls to simulate a lost reply.
	loseReply atomic.Bool
}

// GetConfigID returns the fake effect config ID.
func (f *fakeEffect) GetConfigID() string {
	return fakeEffectID
}

// GetControllerID returns the fake effect controller ID.
func (f *fakeEffect) GetControllerID() string {
	return fakeEffectID
}

// ConstructConfig constructs an empty fakeEffectConfig.
func (f *fakeEffect) ConstructConfig() config.Config {
	return &fakeEffectConfig{Config: &flowgraph_run.Config{}}
}

// Construct constructs one fake effect execution controller.
func (f *fakeEffect) Construct(
	_ context.Context,
	_ config.Config,
	_ controller.ConstructOpts,
) (controller.Controller, error) {
	return &fakeEffectExec{fx: f}, nil
}

// GetVersion returns the fake effect factory version.
func (f *fakeEffect) GetVersion() controller.Version {
	return flowgraph_run.Version
}

// step constructs an effectful Step node wired to fakeEffect.
func (f *fakeEffect) step(
	e *env,
	inputs []string,
	effect *s4wave_flowgraph.FlowgraphEffect,
	bound *s4wave_flowgraph.FlowgraphBound,
) *s4wave_flowgraph.FlowgraphNode {
	// Resolve the Forge Target invoking test/fake-effect with a "done" output.
	target, err := target_json.ResolveYAML(e.ctx, e.tb.Bus, []byte(`
outputs:
  - name: "done"
    outputType: OutputType_EXEC
    execOutput: "done"
exec:
  controller:
    id: test/fake-effect
    config:
      engineId: "test"
      objectKey: "effect"
`))
	if err != nil {
		e.t.Fatal(err)
	}

	// Build the Step node with its declared inputs, "done" output, and effect metadata.
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
			Target: target,
			Bound:  bound,
			Effect: effect,
		}},
	}
	for _, name := range inputs {
		node.Ports = append(node.Ports, port(name, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	node.Ports = append(node.Ports, port("done", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT))
	return node
}

// fakeEffectExec runs one activation of fakeEffect.
type fakeEffectExec struct {
	// fx is the owning fakeEffect state.
	fx *fakeEffect
	// handle publishes outputs on a confirmed reply.
	handle forge_target.ExecControllerHandle
}

// GetControllerInfo returns the fake effect exec info.
func (c *fakeEffectExec) GetControllerInfo() *controller.Info {
	return controller.NewInfo(fakeEffectID, flowgraph_run.Version, "fake effect exec")
}

// InitForgeExecController stores the Forge exec handle.
func (c *fakeEffectExec) InitForgeExecController(
	_ context.Context,
	_ forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	c.handle = handle
	return nil
}

// Execute performs the fake external side effect and either drops the reply or
// publishes the "done" output.
func (c *fakeEffectExec) Execute(ctx context.Context) error {
	// Perform the external side effect first, then optionally lose the reply.
	c.fx.calls.Add(1)
	if c.fx.loseReply.Load() {
		return errors.New("connection reset while waiting for external reply")
	}

	// Publish the confirmed "done" output blob.
	seed := forge_value.NewValueWithBlockRef("", nil)
	val, err := forge_target.AccessValue(ctx, c.handle, seed, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlob(ctx, 2, bytes.NewReader([]byte("ok")), bcs, nil)
		return err
	})
	if err != nil {
		return err
	}
	val.Name = "done"
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{val}, true)
}

// HandleDirective resolves no directives.
func (c *fakeEffectExec) HandleDirective(_ context.Context, _ directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases nothing.
func (c *fakeEffectExec) Close() error {
	return nil
}

// _ is a type assertion.
var (
	_ config.Config               = (*fakeEffectConfig)(nil)
	_ controller.Factory          = (*fakeEffect)(nil)
	_ forge_target.ExecController = (*fakeEffectExec)(nil)
	_ *logrus.Entry               = nil
)
