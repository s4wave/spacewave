package resource_objecttype_registry

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_plugin "github.com/s4wave/spacewave/sdk/plugin"
	sdk_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// BridgeController resolves LookupObjectType directives for registry-registered
// types by proxying to the source TS plugin.
type BridgeController struct {
	// le logs Resource and controller lifecycle failures.
	le *logrus.Entry
	// b resolves World and typed handler directives.
	b bus.Bus
	// registry owns admitted object type registrations and their revisions.
	registry *ObjectTypeRegistryResource
}

// NewBridgeController creates a new BridgeController.
func NewBridgeController(
	le *logrus.Entry,
	b bus.Bus,
	registry *ObjectTypeRegistryResource,
) *BridgeController {
	return &BridgeController{
		le:       le,
		b:        b,
		registry: registry,
	}
}

// GetControllerInfo returns information about the controller.
func (c *BridgeController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		"resource/objecttype-registry-bridge",
		controller.MustParseVersion("0.0.1"),
		"resolves LookupObjectType for plugin-registered types",
	)
}

// Execute executes the controller.
func (c *BridgeController) Execute(ctx context.Context) error {
	return nil
}

// HandleDirective asks if the handler can resolve the directive.
func (c *BridgeController) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Resolve metadata lookups from the registry's retained registrations.
	if metaDir, ok := di.GetDirective().(s4wave_objecttype_registry.LookupObjectTypeMetadata); ok {
		return c.resolveMetadata(metaDir)
	}

	// Match the object type directive independently of registration visibility.
	dir, ok := di.GetDirective().(objecttype.LookupObjectType)
	if !ok {
		return nil, nil
	}
	typeID := dir.LookupObjectTypeID()
	if typeID == "" {
		return nil, nil
	}

	// Keep unresolved and already-resolved lookups attached to registry changes.
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		var current *objectTypeRegistration
		var valueID uint32
		for {
			// Read visibility and the wakeup position under the same admission lock.
			next, instanceKey, wait := c.registry.watchRegistration(typeID, dir.LookupObjectTypeEngineID())

			// Replace only this resolver's value. Existing Resources
			// keep their own handler lifetime and new lookups receive
			// the admitted generation.
			if next != current {
				if valueID != 0 {
					handler.RemoveValue(valueID)
					valueID = 0
				}
				current = next
				if next != nil {
					factory := &registrationFactory{le: c.le, b: c.b, reg: next, instanceKey: instanceKey}
					valueID, _ = handler.AddValue(factory.objectType())
				}
			}
			handler.MarkIdle(true)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
			handler.MarkIdle(false)
		}
	}), nil)
}

// resolveMetadata resolves LookupObjectTypeMetadata from the registry. The value
// is a copy of the visible registration's metadata, replaced when the
// registration changes and removed when the registration is released.
func (c *BridgeController) resolveMetadata(dir s4wave_objecttype_registry.LookupObjectTypeMetadata) ([]directive.Resolver, error) {
	typeID := dir.LookupObjectTypeMetadataTypeID()
	if typeID == "" {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		var current *objectTypeRegistration
		var valueID uint32
		for {
			// Read visibility and the wakeup position under the same admission lock.
			next, _, wait := c.registry.watchRegistration(typeID, dir.LookupObjectTypeMetadataEngineID())

			// Replace the value only when a different registration is visible.
			if next != current {
				if valueID != 0 {
					handler.RemoveValue(valueID)
					valueID = 0
				}
				current = next
				if next != nil {
					metadata := next.registration.GetMetadata().CloneVT()
					if metadata == nil {
						metadata = &s4wave_objecttype_registry.ObjectTypeMetadata{}
					}
					valueID, _ = handler.AddValue(metadata)
				}
			}
			handler.MarkIdle(true)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
			handler.MarkIdle(false)
		}
	}), nil)
}

// Close releases any resources held by the controller.
func (c *BridgeController) Close() error {
	return nil
}

// registrationFactory binds ObjectType construction to one admitted capability.
type registrationFactory struct {
	// le logs Resource and controller lifecycle failures.
	le *logrus.Entry
	// b resolves World and typed handler directives.
	b bus.Bus
	// reg retains the admitted registration for this invoker generation.
	reg *objectTypeRegistration
	// instanceKey is the plugin instance serving reg, empty for a global one.
	instanceKey string
}

// objectType binds factories to this exact registration capability.
func (r *registrationFactory) objectType() objecttype.ObjectType {
	factory := func(
		ctx context.Context,
		le *logrus.Entry,
		b bus.Bus,
		engine world.Engine,
		ws world.WorldState,
		objectKey string,
	) (srpc.Invoker, func(), error) {
		if r.reg.attached != nil {
			return r.invokeAttached(ctx, objectKey, engine)
		}
		return r.invokePlugin(ctx, objectKey, engine)
	}
	return &bridgeObjectType{
		ObjectType: objecttype.NewObjectType(r.reg.registration.GetTypeId(), factory),
		r:          r,
	}
}

// openResources opens a Resource client generation to the handler serving
// the registration: the caller-attached handler, or the plugin instance under
// ctx.
func (r *registrationFactory) openResources(ctx context.Context) (handlerResources, func(), func() bool, error) {
	if r.reg.attached != nil {
		return openAttachedResources(r.reg.attached.ctx, r.reg.attached)
	}
	return openPluginResources(ctx, r.b, r.reg.registration.GetPluginId(), r.instanceKey)
}

// bridgeObjectType is a registered ObjectType whose handler renders its
// bodies through ObjectTypeBodyService.
type bridgeObjectType struct {
	objecttype.ObjectType
	// r is the admitted registration the type was built from.
	r *registrationFactory
}

// MarshalBodiesJSON asks the handler's ObjectTypeBodyService to render
// bodies. A handler that does not serve it leaves every body without JSON.
func (t *bridgeObjectType) MarshalBodiesJSON(ctx context.Context, bodies [][]byte) ([]string, error) {
	// Render the bodies on the handler's body service.
	var out []string
	err := t.withBodyService(ctx, func(svc s4wave_objecttype_registry.SRPCObjectTypeBodyServiceClient) error {
		resp, err := svc.MarshalBodiesJSON(ctx, &s4wave_objecttype_registry.MarshalBodiesJSONRequest{
			TypeId: t.GetObjectTypeID(),
			Bodies: bodies,
		})
		out = resp.GetBodiesJson()
		return err
	})
	if isUnimplemented(err) {
		return make([]string, len(bodies)), nil
	}
	if err != nil {
		return nil, err
	}
	if len(out) != len(bodies) {
		return nil, errors.Errorf("object type %s rendered %d of %d bodies", t.GetObjectTypeID(), len(out), len(bodies))
	}
	return out, nil
}

// DeclareBodies asks the handler's ObjectTypeBodyService what bodies declare.
// A handler that does not serve it leaves every declaration empty.
func (t *bridgeObjectType) DeclareBodies(ctx context.Context, bodies [][]byte) ([]*sdk_world.ObjectDeclaration, error) {
	// Declare the bodies on the handler's body service.
	var out []*sdk_world.ObjectDeclaration
	err := t.withBodyService(ctx, func(svc s4wave_objecttype_registry.SRPCObjectTypeBodyServiceClient) error {
		resp, err := svc.DeclareBodies(ctx, &s4wave_objecttype_registry.DeclareBodiesRequest{
			TypeId: t.GetObjectTypeID(),
			Bodies: bodies,
		})
		out = resp.GetDeclarations()
		return err
	})
	if isUnimplemented(err) {
		return s4wave_objecttype_registry.EmptyDeclarations(len(bodies)), nil
	}
	if err != nil {
		return nil, err
	}
	if len(out) != len(bodies) {
		return nil, errors.Errorf("object type %s declared %d of %d bodies", t.GetObjectTypeID(), len(out), len(bodies))
	}
	return out, nil
}

// withBodyService calls fn with the handler root's ObjectTypeBodyService on a
// fresh Resource client generation, released when fn returns.
func (t *bridgeObjectType) withBodyService(ctx context.Context, fn func(s4wave_objecttype_registry.SRPCObjectTypeBodyServiceClient) error) error {
	// Reach the handler root on a fresh Resource client generation.
	client, release, _, err := t.r.openResources(ctx)
	if err != nil {
		return err
	}
	defer release()
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		return err
	}
	return fn(s4wave_objecttype_registry.NewSRPCObjectTypeBodyServiceClient(rootClient))
}

// isUnimplemented reports a handler that does not serve the called RPC.
func isUnimplemented(err error) bool {
	return err != nil && err.Error() == srpc.ErrUnimplemented.Error()
}

// openAttachedResources opens a Resource client generation on a
// caller-attached handler. The generation lives until released or until ctx
// ends, which must end with the caller generation that supplied the handler.
func openAttachedResources(ctx context.Context, handler *attachedObjectTypeHandler) (handlerResources, func(), func() bool, error) {
	client, err := resource_client.NewClient(
		ctx,
		resource.NewSRPCResourceServiceClient(handler.client),
	)
	if err != nil {
		return nil, nil, nil, err
	}
	return client, client.Release, nil, nil
}

// openPluginResources opens a Resource client generation on the plugin
// instance. The alive callback reports whether the plugin runtime still holds
// the generation.
func openPluginResources(ctx context.Context, b bus.Bus, pluginID, instanceKey string) (handlerResources, func(), func() bool, error) {
	resources, err := s4wave_plugin.ConnectPluginInstanceResources(ctx, b, pluginID, instanceKey)
	if err != nil {
		return nil, nil, nil, err
	}
	alive := func() bool { return !resources.Retired() }
	return resources, resources.Release, alive, nil
}

// invokeAttached creates an ObjectType proxy through a caller-attached handler.
func (r *registrationFactory) invokeAttached(
	ctx context.Context,
	objectKey string,
	engine world.Engine,
) (srpc.Invoker, func(), error) {
	invoker := newAttachedObjectTypeInvoker(
		r.reg.attached, r.reg.registration, r.instanceKey, objectKey, engine,
		objecttype.EngineIDFromContext(ctx), objecttype.CallerFromContext(ctx), r.b, r.le,
	)
	if err := invoker.connect(ctx); err != nil {
		return nil, nil, err
	}
	return invoker, invoker.Close, nil
}

// invokePlugin connects to the source plugin and creates a proxy invoker.
// If engine is non-nil, it is attached as a resource so the TS handler
// can access the world via getAttachedRef(attachedEngineResourceId).
func (r *registrationFactory) invokePlugin(
	ctx context.Context,
	objectKey string,
	engine world.Engine,
) (srpc.Invoker, func(), error) {
	// Retain the client generation that owns the plugin invocation.
	resourceCtx := resource_server.GetResourceClientContext(ctx)
	resourceClientCtx := ctx
	if resourceCtx != nil {
		resourceClientCtx = resourceCtx.Context()
	}
	invoker := newPluginObjectTypeInvoker(
		resourceClientCtx, r.reg.registration, r.instanceKey, objectKey, engine,
		objecttype.EngineIDFromContext(ctx), objecttype.CallerFromContext(ctx), r.b, r.le,
	)
	if err := invoker.connect(ctx); err != nil {
		return nil, nil, err
	}
	return invoker, invoker.Close, nil
}

// pluginResourceSession drives one nested ResourceClient generation for a
// proxied ObjectType. It owns the resource client, the optional world-engine
// attachment, the root and child references, and the child SRPC client.
type pluginResourceSession struct {
	// le logs Resource and controller lifecycle failures.
	le *logrus.Entry
	// b resolves World and typed handler directives.
	b bus.Bus
	// reg retains the admitted registration for this invoker generation.
	reg *s4wave_objecttype_registry.ObjectTypeRegistration
	// instanceKey is the installation reg is scoped to, empty for a global one.
	instanceKey string
	// objectKey identifies the object granted to the handler.
	objectKey string
	// engine retains the granted transactional World capability.
	engine world.Engine
	// engineID is the registry scope granted with the borrowed engine.
	engineID string
	// caller is the authenticated identity retained through bridge reconnection.
	caller objecttype.Caller

	// openResources opens the ResourceClient generation, which ends with ctx.
	// The alive callback reports whether the generation is still usable. A nil
	// callback means always.
	openResources func(ctx context.Context) (handlerResources, func(), func() bool, error)
	// detachCtx outlives one request and bounds each generation.
	detachCtx context.Context

	// mtx guards the nested Resource client generation. Its holder may wait for
	// the plugin to load, so each waiter leaves with its own context.
	mtx csync.Mutex
	// closed refuses new generations. close sets it before it cancels
	// connecting.
	closed atomic.Bool
	// connecting cancels the connect attempt in progress, if any. The attempt
	// sets it before it checks closed.
	connecting atomic.Pointer[context.CancelFunc]

	// endGeneration ends the context of the nested client generation under mtx.
	endGeneration context.CancelFunc
	// resources is the nested Resource client retained under mtx.
	resources handlerResources
	// releaseResources releases the nested Resource client generation under mtx.
	releaseResources func()
	// alive reports whether the nested client generation remains usable under mtx.
	alive func() bool
	// engineResource owns typed handles created by the nested engine mount under mtx.
	engineResource *resource_world.EngineResource
	// rootRef retains the handler root Resource under mtx.
	rootRef resource_client.ResourceRef
	// childRef retains the typed child Resource under mtx.
	childRef resource_client.ResourceRef
	// childClient invokes the typed child Resource under mtx.
	childClient srpc.Client
}

// servingPlugin returns the plugin and installation the registry admitted reg
// under. The registry checks both against the identity the host stamped.
func (s *pluginResourceSession) servingPlugin() (string, string) {
	return s.reg.GetPluginId(), s.instanceKey
}

// connectLocked opens a fresh session, replacing any current one. The attempt
// ends with ctx or close. A session that opened outlives ctx and ends with
// detachCtx, a reset or close, after which connectLocked returns
// ErrResourceOrClientReleased.
func (s *pluginResourceSession) connectLocked(ctx context.Context) error {
	// Let close cancel this attempt, then refuse a closed session.
	s.resetLocked()
	attemptCtx, attemptCancel := context.WithCancel(ctx)
	defer attemptCancel()
	s.connecting.Store(&attemptCancel)
	defer s.connecting.Store(nil)
	if s.closed.Load() {
		return resource.ErrResourceOrClientReleased
	}

	// End the new generation with the attempt until the attempt succeeds.
	var genCtx context.Context
	genCtx, s.endGeneration = context.WithCancel(s.detachCtx)
	keepGeneration := context.AfterFunc(attemptCtx, s.endGeneration)
	err := s.openLocked(attemptCtx, genCtx)
	if !keepGeneration() && err == nil {
		err = context.Canceled
	}
	if err == nil {
		return nil
	}

	// Drop the partial generation and report why the attempt ended.
	s.resetLocked()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case s.closed.Load():
		return resource.ErrResourceOrClientReleased
	default:
		return err
	}
}

// openLocked opens the generation that genCtx bounds and invokes the handler
// on it under ctx. The caller resets the session on an error.
func (s *pluginResourceSession) openLocked(ctx, genCtx context.Context) error {
	// Open the nested Resource client generation for the registered handler.
	client, releaseResources, alive, err := s.openResources(genCtx)
	if err != nil {
		return err
	}
	s.resources = client
	s.releaseResources = releaseResources
	s.alive = alive

	// Lend the selected engine with its trusted registry scope, writing as the
	// handler's plugin.
	var engineResourceID uint32
	if s.engine != nil {
		var callerPeer peer.ID
		if s.caller.PeerID != "" {
			callerPeer, err = peer.IDB58Decode(s.caller.PeerID)
			if err != nil {
				return err
			}
		}
		lookupOp := space_world_optypes.BuildSpaceLookupOp(s.b, s.le, s.engineID)
		s.engineResource = resource_world.NewMount(
			s.le, s.b, lookupOp, resource_world.WithSessionPeerID(callerPeer),
			resource_world.WithCallerParticipantLookup(func(context.Context, peer.ID) (*sobject.SOParticipantConfig, error) {
				return s.caller.Participant.CloneVT(), nil
			}), resource_world.WithWriteGuard(space_world_optypes.NewPluginWriteGuard(s.reg.GetPluginId()))).NewEngineResource(
			s.engine,
			&sdk_world.EngineInfo{EngineId: s.engineID},
		)
		// Nobody checks the plugin ID of a global registration,
		// so bind the caller to the installation that admitted reg, not the World.
		lentCaller := &bldr_plugin.PluginCaller{PluginId: s.reg.GetPluginId(), BindingKey: s.instanceKey}
		engineResourceID, err = client.AttachFilteredResource(
			ctx,
			"world-engine",
			s.engineResource.GetMux(),
			plugin_access.NewBoundFilter(s.le, lentCaller, nil),
		)
		if err != nil {
			return err
		}
	}

	// Acquire the handler root from the nested Resource client.
	s.rootRef = client.AccessRootResource()
	rootClient, err := s.rootRef.GetClient()
	if err != nil {
		return err
	}

	// Invoke the admitted object type handler through the registry contract.
	handlerSvc := s4wave_objecttype_registry.NewSRPCObjectTypeHandlerServiceClient(rootClient)
	resp, err := handlerSvc.InvokeObjectType(ctx, &s4wave_objecttype_registry.InvokeObjectTypeRequest{
		TypeId:                   s.reg.GetTypeId(),
		ObjectKey:                s.objectKey,
		AttachedEngineResourceId: engineResourceID,
	})
	if err != nil {
		return err
	}

	// Adopt the typed child returned by the registered handler.
	s.childRef = client.CreateResourceReference(resp.GetResourceId())
	s.childClient, err = s.childRef.GetClient()
	return err
}

// resetLocked releases the child, root, client generation and engine. It waits
// for no answer from the handler, so a stalled handler cannot hold mtx.
func (s *pluginResourceSession) resetLocked() {
	// Release the references, then the client generation. The end of the
	// generation withdraws the engine attachment on both sides.
	if s.childRef != nil {
		s.childRef.Release()
	}
	if s.rootRef != nil {
		s.rootRef.Release()
	}
	if s.resources != nil {
		if s.releaseResources != nil {
			s.releaseResources()
		} else {
			s.resources.Release()
		}
	}

	// End the context of the generation.
	if s.endGeneration != nil {
		s.endGeneration()
		s.endGeneration = nil
	}

	// Close the engine once the handler can no longer call it.
	if s.engineResource != nil {
		s.engineResource.Close()
	}

	// Clear the session so no later invocation uses a released generation.
	s.resources = nil
	s.releaseResources = nil
	s.alive = nil
	s.engineResource = nil
	s.rootRef = nil
	s.childRef = nil
	s.childClient = nil
}

// connect replaces the current session with a fresh one.
func (s *pluginResourceSession) connect(ctx context.Context) error {
	unlock, err := s.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.connectLocked(ctx)
}

// close cancels a connect attempt in progress, releases the current session
// and refuses later ones.
func (s *pluginResourceSession) close() {
	// Mark the session closed, then cancel an attempt that began before.
	s.closed.Store(true)
	if cancel := s.connecting.Load(); cancel != nil {
		(*cancel)()
	}

	// Release the session. A lock on a background context cannot fail.
	unlock, err := s.mtx.Lock(context.Background())
	if err != nil {
		return
	}
	defer unlock()
	s.resetLocked()
}

// peekChildClient returns the connected child client without reconnecting. The
// client is nil when there is none.
func (s *pluginResourceSession) peekChildClient(ctx context.Context) (srpc.Client, error) {
	unlock, err := s.mtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.childClient, nil
}

// currentClient returns a live child client, reconnecting when the session
// was released or the plugin runtime dropped it.
func (s *pluginResourceSession) currentClient(ctx context.Context) (srpc.Client, error) {
	// Check the retained child before forwarding. Done closes after release
	// drains.
	unlock, err := s.mtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if s.childRef != nil && (s.alive == nil || s.alive()) {
		if client, err := s.childRef.GetClient(); err == nil {
			return client, nil
		}
	}

	// Acquire a fresh generation before this new explicit caller operation.
	if err := s.connectLocked(ctx); err != nil {
		return nil, err
	}
	return s.childClient, nil
}

// attachedObjectTypeInvoker holds one nested ResourceClient generation. It is
// invalidated when the caller generation that supplied the handler ends.
type attachedObjectTypeInvoker struct {
	// session owns the nested client generation and typed child.
	session pluginResourceSession
}

// newAttachedObjectTypeInvoker creates an invoker over a caller-attached
// handler.
func newAttachedObjectTypeInvoker(
	handler *attachedObjectTypeHandler,
	reg *s4wave_objecttype_registry.ObjectTypeRegistration,
	instanceKey string,
	objectKey string,
	engine world.Engine,
	engineID string,
	caller objecttype.Caller,
	b bus.Bus,
	le *logrus.Entry,
) *attachedObjectTypeInvoker {
	i := &attachedObjectTypeInvoker{}
	i.session = pluginResourceSession{
		le:          le,
		b:           b,
		reg:         reg,
		instanceKey: instanceKey,
		objectKey:   objectKey,
		engine:      engine,
		engineID:    engineID,
		caller:      caller,
		detachCtx:   handler.ctx,
		openResources: func(ctx context.Context) (handlerResources, func(), func() bool, error) {
			return openAttachedResources(ctx, handler)
		},
	}
	return i
}

// InvokeMethod invokes a method on the attached handler child resource.
func (i *attachedObjectTypeInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	childClient, err := i.session.peekChildClient(strm.Context())
	if err != nil {
		return false, err
	}
	if childClient == nil {
		return false, resource.ErrResourceOrClientReleased
	}
	return srpc.NewClientInvoker(childClient).InvokeMethod(serviceID, methodID, strm)
}

// ServingPlugin returns the plugin that attached the handler.
func (i *attachedObjectTypeInvoker) ServingPlugin() (string, string) {
	return i.session.servingPlugin()
}

// connect adopts the child from the caller-attached handler generation.
func (i *attachedObjectTypeInvoker) connect(ctx context.Context) error {
	return i.session.connect(ctx)
}

// Close releases the child, root, engine attachment, and client generation.
func (i *attachedObjectTypeInvoker) Close() {
	i.session.close()
}

// pluginObjectTypeInvoker forwards explicit calls to the source plugin without replay.
// A later call reconnects before forwarding if its ResourceClient generation ended.
type pluginObjectTypeInvoker struct {
	// session owns the nested client generation and typed child.
	session pluginResourceSession
}

// newPluginObjectTypeInvoker creates an invoker that connects to the plugin
// instance selected by reg and instanceKey and reconnects on released sessions.
func newPluginObjectTypeInvoker(
	resourceClientCtx context.Context,
	reg *s4wave_objecttype_registry.ObjectTypeRegistration,
	instanceKey string,
	objectKey string,
	engine world.Engine,
	engineID string,
	caller objecttype.Caller,
	b bus.Bus,
	le *logrus.Entry,
) *pluginObjectTypeInvoker {
	i := &pluginObjectTypeInvoker{}
	i.session = pluginResourceSession{
		le:          le,
		b:           b,
		reg:         reg,
		instanceKey: instanceKey,
		objectKey:   objectKey,
		engine:      engine,
		engineID:    engineID,
		caller:      caller,
		detachCtx:   resourceClientCtx,
		openResources: func(ctx context.Context) (handlerResources, func(), func() bool, error) {
			return openPluginResources(ctx, b, reg.GetPluginId(), instanceKey)
		},
	}
	return i
}

// InvokeMethod forwards one explicit method call and returns its original result.
// Reconnection precedes the call. An invocation failure never replays the method.
func (i *pluginObjectTypeInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Acquire the current child before starting the caller's explicit operation.
	childClient, err := i.session.currentClient(strm.Context())
	if err != nil {
		return false, err
	}

	// Forward the method once without inferring replay safety from its error.
	return srpc.NewClientInvoker(childClient).InvokeMethod(serviceID, methodID, strm)
}

// ServingPlugin returns the plugin instance the calls go to.
func (i *pluginObjectTypeInvoker) ServingPlugin() (string, string) {
	return i.session.servingPlugin()
}

// connect adopts the child from the current plugin generation.
func (i *pluginObjectTypeInvoker) connect(ctx context.Context) error {
	return i.session.connect(ctx)
}

// Close releases the connected plugin ObjectType resource.
func (i *pluginObjectTypeInvoker) Close() {
	i.session.close()
}

// _ is a type assertion
var (
	_ controller.Controller             = (*BridgeController)(nil)
	_ objecttype.BodyMarshaler          = (*bridgeObjectType)(nil)
	_ plugin_access.PluginServedInvoker = (*attachedObjectTypeInvoker)(nil)
	_ plugin_access.PluginServedInvoker = (*pluginObjectTypeInvoker)(nil)
)
