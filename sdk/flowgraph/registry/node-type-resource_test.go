package flowgraph_registry

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestExecControllerGeneration holds a send across a real loader failure and
// replacement. The old RPC must finish instead of following the replacement.
func TestExecControllerGeneration(t *testing.T) {
	// Open the real registry RPC and retain the same loader independently so
	// it retries even after the failing RPC drops its own reference.
	ctx, b, factory, client, gate, req := setupStatusStream(t, &statusStreamFactory{events: make(chan statusLifecycleEvent, 6)})
	oldStream := openStatusStream(t, ctx, client, req)
	old := expectStatusLifecycle(t, ctx, factory, false)
	expectStatusDetail(t, oldStream, "running")
	ctrl, instance, ref, err := loader.WaitExecControllerRunning(ctx, b, resolver.NewLoadControllerWithConfig(&config.Placeholder{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	if ctrl != old || len(instance.GetReferences()) != 2 {
		t.Fatal("the RPC and observer must hold the same loader")
	}

	// Block status I/O, then let the loader close the old instance and start
	// its retry before the status writer can consume any more notifications.
	old.setDetail("blocked")
	awaitStatusEvent(t, ctx, gate.blocked)
	close(old.fail)
	if closed := expectStatusLifecycle(t, ctx, factory, true); closed != old {
		t.Fatal("the loader did not close the failed instance")
	}
	next := expectStatusLifecycle(t, ctx, factory, false)
	if next == old {
		t.Fatal("the loader did not replace the failed instance")
	}
	next.setDetail("successor")

	// Allow the old in-flight frame through. The next result must be the
	// terminal disposition, never the successful retry's status.
	close(gate.resume)
	expectStatusDetail(t, oldStream, "blocked")
	if resp, err := oldStream.Recv(); err == nil || err.Error() != "plugin controller stopped running" {
		t.Fatalf("old stream after replacement = %v, %v", resp, err)
	}
	if got := len(instance.GetReferences()); got != 1 {
		t.Fatalf("loader references after old stream completed = %d, want only the observer", got)
	}

	// A fresh RPC selects the retry. The old instance cannot update it.
	newStream := openStatusStream(t, ctx, client, req)
	expectStatusDetail(t, newStream, "successor")
	old.setDetail("stale")
	next.setDetail("successor updated")
	expectStatusDetail(t, newStream, "successor updated")
}

// TestExecControllerCancellation verifies the loader closes and a successor
// starts while the canceled handler's status writer is still blocked.
func TestExecControllerCancellation(t *testing.T) {
	// Open a call, then stall its next write before canceling the client.
	ctx, _, factory, client, gate, req := setupStatusStream(t, &statusStreamFactory{events: make(chan statusLifecycleEvent, 6)})
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := openStatusStream(t, callCtx, client, req)
	old := expectStatusLifecycle(t, ctx, factory, false)
	expectStatusDetail(t, stream, "running")
	old.setDetail("blocked")
	awaitStatusEvent(t, ctx, gate.blocked)
	cancel()
	if _, err := stream.Recv(); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled stream = %v", err)
	}

	// Closure must precede the next start without opening the blocked gate.
	if closed := expectStatusLifecycle(t, ctx, factory, true); closed != old {
		t.Fatal("cancellation did not close the selected controller")
	}
	newStream := openStatusStream(t, ctx, client, req)
	if next := expectStatusLifecycle(t, ctx, factory, false); next == old {
		t.Fatal("new call started before the old generation released")
	}
	expectStatusDetail(t, newStream, "running")
	close(gate.resume)
	awaitStatusEvent(t, ctx, gate.exited)
}

// TestExecControllerCancelBeforeRunning cancels while the loader constructs.
func TestExecControllerCancelBeforeRunning(t *testing.T) {
	// Hold construction so cancellation must release the initial loader wait.
	constructing, stopped := make(chan struct{}), make(chan struct{})
	factory := &statusStreamFactory{constructing: constructing, constructStopped: stopped}
	ctx, _, _, client, gate, req := setupStatusStream(t, factory)
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := openStatusStream(t, callCtx, client, req)
	awaitStatusEvent(t, ctx, constructing)

	// The client and the loader both stop before any running frame is sent.
	cancel()
	if _, err := stream.Recv(); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled startup = %v", err)
	}
	awaitStatusEvent(t, ctx, stopped)
	awaitStatusEvent(t, ctx, gate.exited)
}

// TestExecControllerStatusWire checks the exact old and new protobuf codecs.
func TestExecControllerStatusWire(t *testing.T) {
	// An old host still reads running from the new plugin's status frame.
	running := controller_exec.ControllerStatus_ControllerStatus_RUNNING
	state := s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	data, err := (&ExecControllerResponse{Status: running, NodeState: state, NodeDetail: "failed"}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	var old controller_exec.ExecControllerResponse
	if err := old.UnmarshalVT(data); err != nil || old.GetStatus() != running {
		t.Fatalf("old codec = %v, %v", &old, err)
	}

	// A new host still opens the old plugin's frame with no custom status.
	data, err = (&controller_exec.ExecControllerResponse{Id: "legacy/config", Status: running}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	var next ExecControllerResponse
	if err := next.UnmarshalVT(data); err != nil || next.GetStatus() != running || next.GetNodeState() != 0 || next.GetNodeDetail() != "" {
		t.Fatalf("new codec = %v, %v", &next, err)
	}
}

// setupStatusStream starts the real plugin loader and registry over an SRPC
// pipe. Only the send of one named snapshot is gated by the fixture.
func setupStatusStream(t *testing.T, factory *statusStreamFactory) (context.Context, bus.Bus, *statusStreamFactory, SRPCNodeTypeResourceServiceClient, *statusSendGate, *ExecControllerRequest) {
	// Keep the controller lifetimes inside a bounded test context.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	b, _, err := controllerbus_core.NewCoreBus(ctx, nil, controllerbus_core.WithControllerFactories(factory))
	if err != nil {
		t.Fatal(err)
	}

	// Wrap the real server so one status write can be held across a retry.
	id := factory.GetConfigID()
	r := NewNodeTypeResource(b, &NodeType{PluginConfigIds: []string{id}}, nil)
	gate := &statusSendGate{SRPCNodeTypeResourceServiceServer: r, testCtx: ctx, blocked: make(chan struct{}), resume: make(chan struct{}), exited: make(chan struct{}, 3)}
	mux := srpc.NewMux()
	if err := SRPCRegisterNodeTypeResourceService(mux, gate); err != nil {
		t.Fatal(err)
	}
	client := NewSRPCNodeTypeResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	return ctx, b, factory, client, gate, &ExecControllerRequest{Config: &configset_proto.ControllerConfig{Id: id}}
}

// openStatusStream invokes the registry over the fixture's real client.
func openStatusStream(t *testing.T, ctx context.Context, client SRPCNodeTypeResourceServiceClient, req *ExecControllerRequest) SRPCNodeTypeResourceService_ExecControllerClient {
	// The call remains held until the context ends or the test closes it.
	t.Helper()
	stream, err := client.ExecController(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// expectStatusDetail verifies the next running frame, without skipping frames.
func expectStatusDetail(t *testing.T, stream SRPCNodeTypeResourceService_ExecControllerClient, detail string) {
	// Check the very next frame, including its controller detail.
	t.Helper()
	resp, err := stream.Recv()
	if err != nil || resp.GetStatus() != controller_exec.ControllerStatus_ControllerStatus_RUNNING || resp.GetNodeDetail() != detail {
		t.Fatalf("running frame = %v, %v; want detail %q", resp, err, detail)
	}
}

// awaitStatusEvent waits for the fixture's next event in channel order.
func awaitStatusEvent[T any](t *testing.T, ctx context.Context, events <-chan T) T {
	// Use the fixture deadline to report a missing lifecycle event.
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

// statusSendGate wraps the registry solely to delay forwarding a frame.
type statusSendGate struct {
	SRPCNodeTypeResourceServiceServer
	testCtx context.Context
	blocked chan struct{}
	resume  chan struct{}
	exited  chan struct{}
}

// ExecController holds the test gate around the real loader and stream handler.
func (g *statusSendGate) ExecController(req *ExecControllerRequest, stream SRPCNodeTypeResourceService_ExecControllerStream) error {
	// Record when the real handler has released its reference and returned.
	defer func() { g.exited <- struct{}{} }()
	return g.SRPCNodeTypeResourceServiceServer.ExecController(req, &statusGatedStream{SRPCNodeTypeResourceService_ExecControllerStream: stream, gate: g})
}

// statusGatedStream delays the named frame independently of client cancellation.
type statusGatedStream struct {
	SRPCNodeTypeResourceService_ExecControllerStream
	gate *statusSendGate
}

// Send waits at the fixture gate only for the chosen snapshot.
func (s *statusGatedStream) Send(response *ExecControllerResponse) error {
	// Keep the handler stalled even if the caller cancels meanwhile.
	if response.GetNodeDetail() == "blocked" {
		close(s.gate.blocked)
		select {
		case <-s.gate.resume:
		case <-s.gate.testCtx.Done():
			return io.ErrClosedPipe
		}
	}

	// Send through the real SRPC stream once the gate opens.
	return s.SRPCNodeTypeResourceService_ExecControllerStream.Send(response)
}

// expectStatusLifecycle checks the next start or close in the loader's order.
func expectStatusLifecycle(t *testing.T, ctx context.Context, factory *statusStreamFactory, closed bool) *statusStreamController {
	// Keep start and close in one channel so an early start cannot pass.
	t.Helper()
	event := awaitStatusEvent(t, ctx, factory.events)
	if event.closed != closed {
		t.Fatalf("controller closed = %v, want %v", event.closed, closed)
	}
	return event.ctrl
}

// statusLifecycleEvent records one controller start or close.
type statusLifecycleEvent struct {
	// ctrl is the controller that started or closed.
	ctrl *statusStreamController
	// closed distinguishes Close from the start of Execute.
	closed bool
}

// statusStreamFactory supplies fresh instances for the loader to retry.
type statusStreamFactory struct {
	// events receives starts and closes in their actual order.
	events chan statusLifecycleEvent
	// constructing and constructStopped bracket a blocked startup when set.
	constructing     chan struct{}
	constructStopped chan struct{}
}

// GetConfigID returns the fixture configuration ID.
func (f *statusStreamFactory) GetConfigID() string { return (&config.Placeholder{}).GetConfigID() }

// ConstructConfig returns an empty fixture config.
func (f *statusStreamFactory) ConstructConfig() config.Config { return &config.Placeholder{} }

// GetVersion returns the fixture factory version.
func (f *statusStreamFactory) GetVersion() controller.Version {
	return controller.MustParseVersion("0.0.1")
}

// Construct builds one controller for the retrying plugin loader.
func (f *statusStreamFactory) Construct(ctx context.Context, _ config.Config, _ controller.ConstructOpts) (controller.Controller, error) {
	// Hold startup until cancellation when the test supplies a gate.
	if f.constructing != nil {
		close(f.constructing)
		<-ctx.Done()
		close(f.constructStopped)
		return nil, ctx.Err()
	}

	// A running instance reports its own status and exit.
	return &statusStreamController{factory: f, fail: make(chan struct{}), detail: "running"}, nil
}

// statusStreamController reports one generation's status and lifetime.
type statusStreamController struct {
	factory *statusStreamFactory
	fail    chan struct{}
	changed broadcast.Broadcast
	detail  string
}

// GetControllerInfo identifies the fixture on the plugin bus.
func (c *statusStreamController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(c.factory.GetConfigID(), c.factory.GetVersion(), "reports one fixture generation")
}

// HandleDirective resolves nothing.
func (c *statusStreamController) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Execute reports start, then waits for failure or cancellation.
func (c *statusStreamController) Execute(ctx context.Context) error {
	// Expose the actual loader start and await the test's chosen exit.
	c.factory.events <- statusLifecycleEvent{ctrl: c}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.fail:
		return errors.New("fixture controller failed")
	}
}

// Close reports that the loader has joined this controller's Execute.
func (c *statusStreamController) Close() error {
	// Record closure before the loader starts a retry.
	c.factory.events <- statusLifecycleEvent{ctrl: c, closed: true}
	return nil
}

// GetNodeStatus reads the fixture status and its change channel together.
func (c *statusStreamController) GetNodeStatus() (s4wave_device.DeviceCapabilityState, string, <-chan struct{}) {
	// Read the detail in the broadcast hold that protects it.
	l := c.changed.Lock()
	defer l.Unlock()
	return s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE, c.detail, l.WaitCh()
}

// setDetail changes only this controller's status.
func (c *statusStreamController) setDetail(detail string) {
	// Publish detail and wake the stream in one broadcast hold.
	l := c.changed.Lock()
	defer l.Unlock()
	c.detail = detail
	l.Broadcast()
}
