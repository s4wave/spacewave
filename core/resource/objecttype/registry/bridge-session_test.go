package resource_objecttype_registry

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// stalledPluginLoad accepts plugin loads and never finishes one.
type stalledPluginLoad struct {
	// loading receives a value for each load that begins.
	loading chan struct{}
}

// GetControllerInfo returns information about the controller.
func (c *stalledPluginLoad) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/stalled-plugin-load", controller.MustParseVersion("0.0.1"), "never loads a plugin")
}

// Execute does nothing.
func (c *stalledPluginLoad) Execute(ctx context.Context) error {
	return nil
}

// HandleDirective resolves LoadPlugin with a resolver that never ends.
func (c *stalledPluginLoad) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	if _, ok := inst.GetDirective().(bldr_plugin.LoadPlugin); !ok {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, _ directive.ResolverHandler) error {
		c.loading <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}), nil)
}

// Close does nothing.
func (c *stalledPluginLoad) Close() error {
	return nil
}

// newStalledInvoker returns an invoker whose plugin never finishes loading. Its
// Resource client stays connected until the test ends.
func newStalledInvoker(t *testing.T) (*pluginObjectTypeInvoker, *stalledPluginLoad) {
	// Serve plugin loads that never finish.
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	t.Cleanup(cancel)
	load := &stalledPluginLoad{loading: make(chan struct{}, 16)}
	release, err := tb.Bus.AddController(ctx, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Build the invoker without connecting.
	return newPluginObjectTypeInvoker(
		ctx,
		&s4wave_objecttype_registry.ObjectTypeRegistration{TypeId: "test/type", RegistrationId: 1, PluginId: "test-plugin"},
		"", "test/object", nil, "", objecttype.Caller{}, tb.Bus, logrus.NewEntry(logrus.New()),
	), load
}

// waitStalled fails the test unless done receives a result.
func waitStalled(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal(what)
		return nil
	}
}

// TestPluginInvokerCallsEndWithTheirContext checks that a call that is loading
// the plugin, and a call that waits behind it, end when their clients leave.
func TestPluginInvokerCallsEndWithTheirContext(t *testing.T) {
	// Block one call on the plugin load and queue a second behind it.
	invoker, load := newStalledInvoker(t)
	callCtx, callCancel := context.WithCancel(context.Background())
	defer callCancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := invoker.session.currentClient(callCtx)
			done <- err
		}()
	}
	<-load.loading

	// Cancel both while their Resource client stays connected.
	callCancel()
	for range 2 {
		if err := waitStalled(t, "a canceled call still waits for the plugin", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call returned %v", err)
		}
	}
	invoker.Close()
}

// TestPluginInvokerCloseEndsConnect checks that Close ends a connect that is
// loading the plugin, and that no later call opens a generation.
func TestPluginInvokerCloseEndsConnect(t *testing.T) {
	// Block a connect on the plugin load.
	invoker, load := newStalledInvoker(t)
	connected := make(chan error, 1)
	go func() { connected <- invoker.connect(context.Background()) }()
	<-load.loading

	// Close the invoker, which must not wait for the plugin.
	closed := make(chan error, 1)
	go func() {
		invoker.Close()
		closed <- nil
	}()
	_ = waitStalled(t, "Close still waits for the plugin", closed)
	if err := waitStalled(t, "the connect outlived Close", connected); !errors.Is(err, resource.ErrResourceOrClientReleased) {
		t.Fatalf("connect during Close returned %v", err)
	}

	// A call after Close is refused.
	if _, err := invoker.session.currentClient(context.Background()); !errors.Is(err, resource.ErrResourceOrClientReleased) {
		t.Fatalf("call after Close returned %v", err)
	}
}

// stalledAttachHandler serves an object type to a session, then stops the
// session from sending on its attach stream, as a stalled handler does.
type stalledAttachHandler struct {
	srpc.Client
	// stalled blocks each send on an attach stream until the stream ends.
	stalled atomic.Bool
	// refusal is the error of InvokeObjectType, if any.
	refusal error
}

// InvokeObjectType stalls the attach stream, then returns a child or refusal.
func (h *stalledAttachHandler) InvokeObjectType(ctx context.Context, _ *s4wave_objecttype_registry.InvokeObjectTypeRequest) (*s4wave_objecttype_registry.InvokeObjectTypeResponse, error) {
	// Stop accepting messages before the session learns the result.
	h.stalled.Store(true)
	if h.refusal != nil {
		return nil, h.refusal
	}

	// Return a child that serves nothing.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := resourceCtx.AddResource(srpc.NewMux(), func() {})
	return &s4wave_objecttype_registry.InvokeObjectTypeResponse{ResourceId: id}, err
}

// NewStream opens a stream to the handler. An attach stream can stall.
func (h *stalledAttachHandler) NewStream(ctx context.Context, service, method string, firstMsg srpc.Message) (srpc.Stream, error) {
	strm, err := h.Client.NewStream(ctx, service, method, firstMsg)
	if err != nil || method != "ResourceAttach" {
		return strm, err
	}
	return &stalledAttachStream{Stream: strm, handler: h}, nil
}

// stalledAttachStream is an attach stream that stalls with its handler.
type stalledAttachStream struct {
	srpc.Stream
	// handler decides when the stream stalls.
	handler *stalledAttachHandler
}

// MsgSend sends msg, or blocks until the stream ends once the handler stalled.
func (s *stalledAttachStream) MsgSend(msg srpc.Message) error {
	if s.handler.stalled.Load() {
		<-s.Context().Done()
		return s.Context().Err()
	}
	return s.Stream.MsgSend(msg)
}

// newAttachedTestInvoker returns an invoker that lends a World engine to the
// handler behind client. The caller of the handler stays until the test ends.
func newAttachedTestInvoker(t *testing.T, client srpc.Client) *attachedObjectTypeInvoker {
	// Start the World whose engine the invoker lends.
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	t.Cleanup(cancel)

	// Build the invoker without connecting.
	return newAttachedObjectTypeInvoker(
		&attachedObjectTypeHandler{client: client, ctx: ctx},
		&s4wave_objecttype_registry.ObjectTypeRegistration{TypeId: "test/type", RegistrationId: 1, PluginId: "test-plugin"},
		"test/object", tb.Engine, "", objecttype.Caller{}, tb.Bus, logrus.NewEntry(logrus.New()),
	)
}

// newStalledAttachInvoker returns an invoker whose handler stalls the attach
// stream once invoked, and answers with refusal if it is set.
func newStalledAttachInvoker(t *testing.T, refusal error) *attachedObjectTypeInvoker {
	// Serve the handler over a Resource server.
	t.Helper()
	handler := &stalledAttachHandler{refusal: refusal}
	root, service := srpc.NewMux(), srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(root, handler); err != nil {
		t.Fatal(err)
	}
	if err := resource_server.NewResourceServer(root, "").Register(service); err != nil {
		t.Fatal(err)
	}
	handler.Client = srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(service)))
	return newAttachedTestInvoker(t, handler)
}

// TestInvokerCloseWithStalledAttachStream checks that Close does not wait for a
// handler that stopped reading the stream that lends it the World engine.
func TestInvokerCloseWithStalledAttachStream(t *testing.T) {
	// Connect to a handler that then stalls.
	invoker := newStalledAttachInvoker(t, nil)
	if err := invoker.connect(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Close the invoker, which must not wait for the handler.
	closed := make(chan error, 1)
	go func() {
		invoker.Close()
		closed <- nil
	}()
	_ = waitStalled(t, "Close waits for the stalled handler", closed)
}

// TestInvokerFailedConnectWithStalledAttachStream checks that a connect the
// handler refuses returns although the handler stopped reading.
func TestInvokerFailedConnectWithStalledAttachStream(t *testing.T) {
	// Connect to a handler that stalls and refuses.
	invoker := newStalledAttachInvoker(t, errors.New("refused by the test"))
	connected := make(chan error, 1)
	go func() { connected <- invoker.connect(context.Background()) }()

	// The connect reports the refusal and leaves the session usable by Close.
	if err := waitStalled(t, "the refused connect waits for the stalled handler", connected); err == nil {
		t.Fatal("the refused connect succeeded")
	}
	invoker.Close()
}

// TestAttachedInvokerConnectEndsWithItsCall checks that a connect to an
// attached handler that never answers ends when its caller leaves.
func TestAttachedInvokerConnectEndsWithItsCall(t *testing.T) {
	// Connect to a handler that accepts streams and never answers.
	opened := make(chan struct{}, 1)
	silent := srpc.InvokerFunc(func(_, _ string, strm srpc.Stream) (bool, error) {
		opened <- struct{}{}
		<-strm.Context().Done()
		return true, strm.Context().Err()
	})
	invoker := newAttachedTestInvoker(t, srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(silent))))
	callCtx, callCancel := context.WithCancel(context.Background())
	defer callCancel()
	connected := make(chan error, 1)
	go func() { connected <- invoker.connect(callCtx) }()
	<-opened

	// Cancel the call while the caller of the handler stays connected.
	callCancel()
	if err := waitStalled(t, "a canceled connect still waits for the handler", connected); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled connect returned %v", err)
	}
	invoker.Close()
}
