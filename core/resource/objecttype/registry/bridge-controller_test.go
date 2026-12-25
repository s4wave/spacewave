package resource_objecttype_registry

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/blocktype"
	blocktype_controller "github.com/s4wave/spacewave/db/blocktype/controller"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_job "github.com/s4wave/spacewave/forge/job"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

func TestBridgeResolverKeepsPluginResourceClientAfterRequestContextCancel(t *testing.T) {
	// Create the request and controller context used by the bridge test.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register the plugin RPC service and its resource server.
	childReleased := make(chan struct{}, 1)
	pluginRoot := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(pluginRoot, &testObjectTypeHandler{childReleased: childReleased}); err != nil {
		t.Fatal(err)
	}
	pluginResourceMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(pluginRoot, "").Register(pluginResourceMux); err != nil {
		t.Fatal(err)
	}
	pluginClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginResourceMux)))

	// Attach the test plugin controller to the world testbed.
	rel, err := tb.Bus.AddController(ctx, &testPluginLoadController{client: pluginClient}, nil)
	if err != nil {
		t.Fatalf("AddController: %v", err)
	}
	defer rel()

	// Register the plugin object type before starting its bridge controller.
	registry := NewObjectTypeRegistryResource(nil)
	registry.registrations[1] = &objectTypeRegistration{registration: &s4wave_objecttype_registry.ObjectTypeRegistration{
		TypeId:         "test/type",
		RegistrationId: 1,
		PluginId:       "test-plugin",
	}}

	// Start the bridge controller that exposes the plugin object type.
	ctrl := NewBridgeController(le, tb.Bus, registry)
	rel, err = tb.Bus.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatalf("AddController bridge: %v", err)
	}
	defer rel()

	// Keep the resource owner alive after canceling the factory request context.
	ownerCtx, ownerCancel := context.WithCancel(ctx)
	defer ownerCancel()
	requestCtx, requestCancel := context.WithCancel(resource_server.WithResourceClientContext(ctx, &testResourceClientContext{ctx: ownerCtx}))

	// Look up the bridged object type and retain its resource reference.
	ot, ref, err := objecttype.ExLookupObjectType(ctx, tb.Bus, "test/type")
	if err != nil {
		t.Fatalf("ExLookupObjectType: %v", err)
	}
	if ref != nil {
		defer ref.Release()
	}
	if ot == nil {
		t.Fatalf("expected object type")
	}

	// Create the object invoker through the registered object type factory.
	invoker, cleanup, err := ot.GetFactory()(requestCtx, le, tb.Bus, tb.Engine, nil, "test/object")
	if err != nil {
		t.Fatalf("object type factory: %v", err)
	}

	// Cancel the request context before calling the retained child resource.
	requestCancel()

	// Call the child resource after cancellation and verify the attached engine commit.
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(invoker)))
	if err := client.ExecCall(ctx, "test.Child", "Ping", &testPingMessage{}, &testPingMessage{}); err != nil {
		t.Fatalf("child resource call after request context cancel: %v", err)
	}

	// Read the attached engine transaction to verify the seeded object was committed.
	readTx, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer readTx.Discard()
	{
		objectState, err := world.MustGetObject(ctx, readTx, "test/objecttype-seed")
		world.ReleaseObjectState(objectState)
		if err != nil {
			t.Fatalf("seeded object was not committed through attached engine: %v", err)
		}
	}

	// Release the object resources and await the plugin child release callback.
	cleanup()
	select {
	case <-childReleased:
	case <-time.After(time.Second):
		t.Fatal("child resource release callback was not called")
	}
}

func TestBridgeResolverReconnectsPluginChildAfterResourceClientClose(t *testing.T) {
	// Create the test context and world testbed for plugin reconnection.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Prepare two plugin handlers and their RPC clients for replacement.
	firstHandler := &testReconnectObjectTypeHandler{}
	firstPluginClient := newTestObjectTypePluginClient(t, firstHandler)
	secondHandler := &testReconnectObjectTypeHandler{}
	secondPluginClient := newTestObjectTypePluginClient(t, secondHandler)

	// Attach the first plugin loader before registering the bridge.
	pluginLoader := &testPluginLoadController{client: firstPluginClient}
	rel, err := tb.Bus.AddController(ctx, pluginLoader, nil)
	if err != nil {
		t.Fatalf("AddController: %v", err)
	}
	defer rel()

	// Register the object type and start its bridge controller.
	registry := NewObjectTypeRegistryResource(nil)
	registry.registrations[1] = &objectTypeRegistration{registration: &s4wave_objecttype_registry.ObjectTypeRegistration{
		TypeId:         "test/type",
		RegistrationId: 1,
		PluginId:       "test-plugin",
	}}
	ctrl := NewBridgeController(le, tb.Bus, registry)
	rel, err = tb.Bus.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatalf("AddController bridge: %v", err)
	}
	defer rel()

	// Look up the bridged object type after both controllers are running.
	ot, ref, err := objecttype.ExLookupObjectType(ctx, tb.Bus, "test/type")
	if err != nil {
		t.Fatalf("ExLookupObjectType: %v", err)
	}
	if ref != nil {
		defer ref.Release()
	}
	if ot == nil {
		t.Fatalf("expected object type")
	}

	// Create an object invoker backed by the first plugin client.
	invoker, cleanup, err := ot.GetFactory()(ctx, le, tb.Bus, tb.Engine, nil, "test/object")
	if err != nil {
		t.Fatalf("object type factory: %v", err)
	}
	defer cleanup()
	bridgeInvoker, ok := invoker.(*pluginObjectTypeInvoker)
	if !ok {
		t.Fatalf("object type factory invoker = %T, want *pluginObjectTypeInvoker", invoker)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(invoker)))

	// Send the first child ping and verify it reached only the initial plugin.
	if err := client.ExecCall(ctx, "test.Child", "Ping", &testPingMessage{}, &testPingMessage{}); err != nil {
		t.Fatalf("first child ping: %v", err)
	}
	if got := firstHandler.successfulPings(); got != 1 {
		t.Fatalf("first plugin successful pings = %d, want 1", got)
	}
	if got := secondHandler.invokeObjectTypeCalls(); got != 0 {
		t.Fatalf("second plugin InvokeObjectType calls before replacement = %d, want 0", got)
	}

	// Replace the plugin client and release the first resource client.
	pluginLoader.SetClient(secondPluginClient)
	unlock, err := bridgeInvoker.session.mtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	firstResourceClient := bridgeInvoker.session.resources
	unlock()
	firstResourceClient.Release()

	// Send a second child ping and verify the replacement plugin handles it.
	if err := client.ExecCall(ctx, "test.Child", "Ping", &testPingMessage{}, &testPingMessage{}); err != nil {
		t.Fatalf("second child ping after resource client reconnect: %v", err)
	}
	if got := firstHandler.childInvocations(); got != 1 {
		t.Fatalf("first plugin child invocations = %d, want 1", got)
	}
	if got := secondHandler.invokeObjectTypeCalls(); got != 1 {
		t.Fatalf("second plugin InvokeObjectType calls = %d, want 1", got)
	}
	if got := secondHandler.successfulPings(); got != 1 {
		t.Fatalf("second plugin successful pings = %d, want 1", got)
	}
}

func TestBridgeResolverInvokesCallerAttachedHandler(t *testing.T) {
	// Create the request context and world testbed for an attached handler.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the registry and retained resource client for attached handlers.
	registry, resources, registryClient := newRegistryResourceClient(t, ctx)
	defer resources.Release()

	// Register the caller-attached handler as a resource service.
	childReleased := make(chan struct{}, 1)
	handlerRoot := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(handlerRoot, &testObjectTypeHandler{childReleased: childReleased}); err != nil {
		t.Fatal(err)
	}
	handlerService := srpc.NewMux()
	if err := resource_server.NewResourceServer(handlerRoot, "").Register(handlerService); err != nil {
		t.Fatal(err)
	}

	// Attach the handler service and register its object type.
	attachedID, err := resources.AttachResource(ctx, "handler", handlerService)
	if err != nil {
		t.Fatalf("attach handler: %v", err)
	}
	registration, err := registryClient.RegisterObjectType(ctx, &s4wave_objecttype_registry.RegisterObjectTypeRequest{
		TypeId:                    "test/type",
		PluginId:                  "test-plugin",
		AttachedHandlerResourceId: attachedID,
	})
	if err != nil {
		t.Fatalf("register attached handler: %v", err)
	}

	// Start the bridge controller for the caller-attached registration.
	ctrl := NewBridgeController(le, tb.Bus, registry)
	rel, err := tb.Bus.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatalf("add bridge: %v", err)
	}
	defer rel()

	// Look up the attached object type and create its child invoker.
	ot, ref, err := objecttype.ExLookupObjectType(ctx, tb.Bus, "test/type")
	if err != nil {
		t.Fatalf("lookup attached ObjectType: %v", err)
	}
	defer ref.Release()
	invoker, cleanup, err := ot.GetFactory()(ctx, le, tb.Bus, tb.Engine, nil, "test/object")
	if err != nil {
		t.Fatalf("create attached ObjectType: %v", err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(invoker)))

	// Call the attached child and wait for the bridge to release it.
	if err := client.ExecCall(ctx, "test.Child", "Ping", &testPingMessage{}, &testPingMessage{}); err != nil {
		t.Fatalf("attached child ping: %v", err)
	}
	cleanup()
	select {
	case <-childReleased:
	case <-time.After(time.Second):
		t.Fatal("attached child was not released")
	}

	// Detach the handler and verify the bridge no longer creates its object type.
	if err := resources.DetachResource(ctx, attachedID); err != nil {
		t.Fatalf("detach attached handler: %v", err)
	}
	if _, cleanup, err := ot.GetFactory()(ctx, le, tb.Bus, tb.Engine, nil, "test/object"); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("detached attached handler created an ObjectType")
	}

	// Wait for registration release to propagate through the registry watch.
	waitCh := registryChangeWait(registry)
	resources.CreateResourceReference(registration.GetResourceId()).Release()
	select {
	case <-waitCh:
	case <-ctx.Done():
		t.Fatal("registration release did not reach registry")
	}

	// Assert the released attached-handler registration is absent.
	if registry.LookupRegistration("test/type", "") != nil {
		t.Fatal("attached registration remained after release")
	}
}

type testPingMessage struct{}

func (m *testPingMessage) SizeVT() int {
	return 0
}

func (m *testPingMessage) MarshalToSizedBufferVT([]byte) (int, error) {
	return 0, nil
}

func (m *testPingMessage) MarshalVT() ([]byte, error) {
	return []byte{}, nil
}

func (m *testPingMessage) UnmarshalVT([]byte) error {
	return nil
}

func (m *testPingMessage) Reset() {}

type testObjectTypeHandler struct {
	childReleased chan struct{}
}

func (h *testObjectTypeHandler) InvokeObjectType(ctx context.Context, req *s4wave_objecttype_registry.InvokeObjectTypeRequest) (*s4wave_objecttype_registry.InvokeObjectTypeResponse, error) {
	// Validate the requested object type and acquire its attached engine client.
	if req.GetTypeId() != "test/type" || req.GetObjectKey() != "test/object" {
		return nil, resource.ErrInvalidResourceID
	}
	if req.GetAttachedEngineResourceId() == 0 {
		return nil, resource.ErrInvalidResourceID
	}

	// Resolve the caller resource context and attached world engine.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	engineClient, err := resourceCtx.GetAttachedResource(req.GetAttachedEngineResourceId())
	if err != nil {
		return nil, err
	}

	// Create a write transaction for seeding the object type state.
	engine := s4wave_world.NewSRPCEngineResourceServiceClient(engineClient)
	txResp, err := engine.NewTransaction(ctx, &s4wave_world.NewTransactionRequest{Write: true})
	if err != nil {
		return nil, err
	}
	txID := txResp.GetResourceId()
	if txID == 0 {
		return nil, resource.ErrInvalidResourceID
	}
	defer resourceCtx.ReleaseResource(txID)
	txClient, err := resourceCtx.GetAttachedResource(txID)
	if err != nil {
		return nil, err
	}

	// Create the seed object and commit it through the attached engine.
	worldState := s4wave_world.NewSRPCWorldStateResourceServiceClient(txClient)
	objResp, err := worldState.CreateObject(ctx, &s4wave_world.CreateObjectRequest{
		ObjectKey: "test/objecttype-seed",
	})
	if err != nil {
		return nil, err
	}
	if objID := objResp.GetResourceId(); objID != 0 {
		defer resourceCtx.ReleaseResource(objID)
	}
	tx := s4wave_world.NewSRPCTxResourceServiceClient(txClient)
	if err := s4wave_world.CommitRemote(ctx, tx); err != nil {
		return nil, err
	}

	// Attach the test child invoker and return its resource ID to the bridge.
	id, err := resourceCtx.AddResource(srpc.InvokerFunc(func(serviceID string, methodID string, strm srpc.Stream) (bool, error) {
		if serviceID != "test.Child" || methodID != "Ping" {
			return false, nil
		}
		if err := strm.MsgRecv(&testPingMessage{}); err != nil {
			return true, err
		}
		return true, strm.MsgSend(&testPingMessage{})
	}), func() {
		if h.childReleased != nil {
			select {
			case h.childReleased <- struct{}{}:
			default:
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return &s4wave_objecttype_registry.InvokeObjectTypeResponse{ResourceId: id}, nil
}

func newTestObjectTypePluginClient(t *testing.T, handler s4wave_objecttype_registry.SRPCObjectTypeHandlerServiceServer) srpc.Client {
	// Run helper failures at the calling test site.
	t.Helper()

	// Register the object-type handler and expose its resource service.
	pluginRoot := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(pluginRoot, handler); err != nil {
		t.Fatal(err)
	}
	pluginResourceMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(pluginRoot, "").Register(pluginResourceMux); err != nil {
		t.Fatal(err)
	}
	return srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginResourceMux)))
}

type testReconnectObjectTypeHandler struct {
	mtx                   sync.Mutex
	invokeObjectTypeCount int
	childPingCalls        int
	successfulPingCount   int
}

func (h *testReconnectObjectTypeHandler) InvokeObjectType(ctx context.Context, req *s4wave_objecttype_registry.InvokeObjectTypeRequest) (*s4wave_objecttype_registry.InvokeObjectTypeResponse, error) {
	// Validate the replacement plugin request and record its invocation.
	if req.GetTypeId() != "test/type" || req.GetObjectKey() != "test/object" {
		return nil, resource.ErrInvalidResourceID
	}
	if req.GetAttachedEngineResourceId() == 0 {
		return nil, resource.ErrInvalidResourceID
	}
	h.mtx.Lock()
	h.invokeObjectTypeCount++
	h.mtx.Unlock()

	// Resolve the caller resource context and attach the child invoker.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := resourceCtx.AddResource(srpc.InvokerFunc(h.invokeChild), nil)
	if err != nil {
		return nil, err
	}
	return &s4wave_objecttype_registry.InvokeObjectTypeResponse{ResourceId: id}, nil
}

func (h *testReconnectObjectTypeHandler) invokeChild(serviceID string, methodID string, strm srpc.Stream) (bool, error) {
	// Match the child ping route before updating invocation counts.
	if serviceID != "test.Child" || methodID != "Ping" {
		return false, nil
	}

	// Record the received child invocation under the handler mutex.
	h.mtx.Lock()
	h.childPingCalls++
	h.mtx.Unlock()

	// Receive the child ping before recording a successful response.
	if err := strm.MsgRecv(&testPingMessage{}); err != nil {
		return true, err
	}

	// Count the ping before responding: the unary caller's ExecCall returns as
	// soon as it receives this response, so an increment after MsgSend races the
	// caller's assertion. Send failure is surfaced through the ExecCall error.
	h.mtx.Lock()
	h.successfulPingCount++
	h.mtx.Unlock()
	if err := strm.MsgSend(&testPingMessage{}); err != nil {
		return true, err
	}
	return true, nil
}

func (h *testReconnectObjectTypeHandler) invokeObjectTypeCalls() int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return h.invokeObjectTypeCount
}

func (h *testReconnectObjectTypeHandler) childInvocations() int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return h.childPingCalls
}

func (h *testReconnectObjectTypeHandler) successfulPings() int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return h.successfulPingCount
}

type testPluginLoadController struct {
	mtx    sync.RWMutex
	client srpc.Client
}

func (c *testPluginLoadController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/plugin-load", controller.MustParseVersion("0.0.1"), "test plugin load")
}

func (c *testPluginLoadController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (c *testPluginLoadController) SetClient(client srpc.Client) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.client = client
}

func (c *testPluginLoadController) Client() srpc.Client {
	c.mtx.RLock()
	defer c.mtx.RUnlock()
	return c.client
}

func (c *testPluginLoadController) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	dir, ok := inst.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || dir.LoadPluginID() != "test-plugin" {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]bldr_plugin.LoadPluginValue{bldr_plugin.NewRunningPlugin(c.Client())}), nil)
}

func (c *testPluginLoadController) Close() error {
	return nil
}

type testResourceClientContext struct {
	ctx context.Context
}

func (c *testResourceClientContext) Context() context.Context {
	return c.ctx
}

func (c *testResourceClientContext) AddResource(srpc.Invoker, func()) (uint32, error) {
	return 0, resource.ErrResourceNotFound
}

func (c *testResourceClientContext) AddResourceValue(srpc.Invoker, any, func()) (uint32, error) {
	return 0, resource.ErrResourceNotFound
}

func (c *testResourceClientContext) ReleaseResource(uint32) bool {
	return false
}

func (c *testResourceClientContext) GetResourceValue(uint32) (any, error) {
	return nil, resource.ErrResourceNotFound
}

func (c *testResourceClientContext) GetAttachedResource(uint32) (srpc.Client, error) {
	return nil, resource.ErrResourceNotFound
}

// _ is a type assertion
var _ controller.Controller = (*testPluginLoadController)(nil)

// _ is a type assertion
var _ s4wave_objecttype_registry.SRPCObjectTypeHandlerServiceServer = (*testObjectTypeHandler)(nil)

// _ is a type assertion
var _ resource_server.ResourceClientContext = (*testResourceClientContext)(nil)

func TestWorldStateRendersBodiesJSONThroughHostAndPlugin(t *testing.T) {
	// Create the World testbed for host and plugin object types.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Serve host/type from the host block type lookup.
	hostTypes := blocktype_controller.NewController(func(_ context.Context, typeID string) (blocktype.BlockType, error) {
		if typeID == "host/type" {
			return blocktype.New[s4wave_world.EngineInfo](typeID), nil
		}
		return nil, nil
	})
	rel, err := tb.Bus.AddController(ctx, hostTypes, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Serve plugin/type bodies from a plugin root with the body service.
	pluginRoot := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(pluginRoot, &testReconnectObjectTypeHandler{}); err != nil {
		t.Fatal(err)
	}
	bodies := s4wave_objecttype_registry.NewBodyHandler(func(_ context.Context, typeID string) (blocktype.BlockType, error) {
		switch typeID {
		case "plugin/type":
			return blocktype.New[s4wave_world.ObjectMetadata](typeID), nil
		case "plugin/job":
			return blocktype.New[forge_job.Job](typeID), nil
		}
		return nil, nil
	})
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeBodyService(pluginRoot, bodies); err != nil {
		t.Fatal(err)
	}

	// Load the plugin root through its resource server.
	pluginResourceMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(pluginRoot, "").Register(pluginResourceMux); err != nil {
		t.Fatal(err)
	}
	pluginLoader := &testPluginLoadController{client: srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginResourceMux)))}
	rel, err = tb.Bus.AddController(ctx, pluginLoader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Register plugin/type and bridge it onto the bus.
	registry := NewObjectTypeRegistryResource(nil)
	registry.registrations[1] = &objectTypeRegistration{registration: &s4wave_objecttype_registry.ObjectTypeRegistration{
		TypeId:         "plugin/type",
		RegistrationId: 1,
		PluginId:       "test-plugin",
	}}
	registry.registrations[2] = &objectTypeRegistration{registration: &s4wave_objecttype_registry.ObjectTypeRegistration{
		TypeId:         "plugin/job",
		RegistrationId: 2,
		PluginId:       "test-plugin",
		Metadata:       s4wave_objecttype_registry.BlockTypeMetadata(blocktype.New[forge_job.Job]("plugin/job")),
	}}
	rel, err = tb.Bus.AddController(ctx, NewBridgeController(le, tb.Bus, registry), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Seed one object of each type and one of a type nobody renders.
	for _, obj := range []struct {
		key, typeID string
		body        block.Block
	}{
		{key: "obj/host", typeID: "host/type", body: &s4wave_world.EngineInfo{EngineId: "engine-1"}},
		{key: "obj/plugin", typeID: "plugin/type", body: &s4wave_world.ObjectMetadata{ObjectKey: "inner-key"}},
		{key: "obj/other", typeID: "other/type", body: &s4wave_world.EngineInfo{EngineId: "hidden"}},
		{key: "obj/job", typeID: "plugin/job", body: &forge_job.Job{JobState: forge_job.State_JobState_RUNNING}},
	} {
		state, _, err := world.CreateWorldObject(ctx, tb.WorldState, obj.key, func(bcs *block.Cursor) error {
			bcs.SetBlock(obj.body, true)
			return nil
		})
		world.ReleaseObjectState(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, tb.WorldState, obj.key, obj.typeID); err != nil {
			t.Fatal(err)
		}
	}

	// Read the bodies as JSON through the World state Resource.
	mux := srpc.NewMux()
	if err := s4wave_world.SRPCRegisterWorldStateResourceService(mux, resource_world.NewMount(le, tb.Bus, nil).NewWorldStateResource(tb.WorldState)); err != nil {
		t.Fatal(err)
	}
	service := s4wave_world.NewSRPCWorldStateResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	read := func() map[string]*s4wave_world.ObjectBody {
		out := make(map[string]*s4wave_world.ObjectBody)
		err := s4wave_world.ForEachObjectBodyJSONPage(ctx, service, []string{"obj/plugin", "obj/missing", "obj/host", "obj/other"}, func(page []*s4wave_world.ObjectBody) error {
			for _, body := range page {
				out[body.GetObjectKey()] = body
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// The host renders host/type, the plugin renders plugin/type, and the
	// unknown type and the missing key carry no JSON.
	got := read()
	if b := got["obj/host"]; b.GetTypeId() != "host/type" || !strings.Contains(b.GetBodyJson(), `"engine-1"`) {
		t.Fatalf("host body = %+v", b)
	}
	if b := got["obj/plugin"]; b.GetTypeId() != "plugin/type" || !strings.Contains(b.GetBodyJson(), `"inner-key"`) {
		t.Fatalf("plugin body = %+v", b)
	}
	if b := got["obj/other"]; b.GetTypeId() != "other/type" || b.GetBodyJson() != "" || len(b.GetBody()) == 0 {
		t.Fatalf("unrendered body = %+v", b)
	}
	if b := got["obj/missing"]; b.GetExists() || b.GetTypeId() != "" || b.GetBodyJson() != "" {
		t.Fatalf("missing body = %+v", b)
	}

	// The plugin declares its job's state, as its registered traits promise,
	// and a plugin type without traits declares nothing.
	declared := func() map[string]*s4wave_world.ObjectDeclaration {
		resp, err := service.GetObjectMetadataBatch(ctx, &s4wave_world.GetObjectMetadataBatchRequest{ObjectKeys: []string{"obj/job", "obj/plugin"}, Declared: true})
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]*s4wave_world.ObjectDeclaration)
		for _, md := range resp.GetMetadata() {
			out[md.GetObjectKey()] = md.GetDeclaration()
		}
		return out
	}
	ds := declared()
	if got := ds["obj/job"].GetState(); got != "running" {
		t.Fatalf("plugin job state = %q", got)
	}
	if d := ds["obj/plugin"]; d != nil {
		t.Fatalf("plugin type without traits declared %+v", d)
	}

	// A plugin without the body service leaves its bodies without JSON.
	pluginLoader.SetClient(newTestObjectTypePluginClient(t, &testReconnectObjectTypeHandler{}))
	got = read()
	if b := got["obj/plugin"]; b.GetTypeId() != "plugin/type" || b.GetBodyJson() != "" {
		t.Fatalf("plugin body without body service = %+v", b)
	}
	if b := got["obj/host"]; !strings.Contains(b.GetBodyJson(), `"engine-1"`) {
		t.Fatalf("host body beside a plugin without body service = %+v", b)
	}
	if got := declared()["obj/job"].GetState(); got != "" {
		t.Fatalf("plugin job state without body service = %q", got)
	}
}
