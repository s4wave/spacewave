package resource_sobject

import (
	"context"
	"fmt"
	"slices"

	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
)

// MountSharedObjectBody mounts the body of a shared object.
func (r *SharedObjectResource) MountSharedObjectBody(
	ctx context.Context,
	req *s4wave_sobject.MountSharedObjectBodyRequest,
) (response *s4wave_sobject.MountSharedObjectBodyResponse, mountErr error) {
	// Refuse a pinned non-host caller mounting another Space's body before the
	// health defer so the refusal returns as an RPC error.
	if err := r.checkPinnedCaller(ctx); err != nil {
		return nil, err
	}

	// Preserve health from all body providers, including failures before mounting.
	defer func() {
		if mountErr != nil && ctx.Err() == nil {
			response = mountSharedObjectBodyHealthResponse(mountErr)
			mountErr = nil
		}
	}()

	// Find the caller's resource client.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Require a body type and a SharedObject bus to mount it on.
	bodyType := r.meta.GetBodyType()
	if bodyType == "" {
		return mountSharedObjectBodyHealthResponse(sobject.WrapSharedObjectHealthError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
			sobject.ErrEmptyBodyType,
		)), nil
	}
	if r.sharedObject == nil || r.sharedObject.GetBus() == nil {
		return mountSharedObjectBodyHealthResponse(sobject.WrapSharedObjectHealthError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
			fmt.Errorf("%w: %s", sobject.ErrUnsupportedBodyType, bodyType),
		)), nil
	}

	// Retained local data does not grant a departed participant a readable body.
	if host, ok := r.sharedObject.(sobject.InviteHost); ok {
		state, err := host.GetSOHost().GetHostState(ctx)
		if err != nil {
			return nil, err
		}
		config := state.GetConfig()
		readable := slices.ContainsFunc(config.GetParticipants(), func(participant *sobject.SOParticipantConfig) bool {
			return participant.GetPeerId() == r.sharedObject.GetPeerID().String() && sobject.CanReadState(participant.GetRole())
		})
		if healthAccessor, ok := r.sharedObject.(sobject.SharedObjectHealthAccessor); ok {
			health, release, err := healthAccessor.AccessSharedObjectHealth(ctx, nil)
			if err != nil {
				return nil, err
			}
			readable = readable && !sobject.AuthoritativeSyncDenied(config, health.GetValue())
			release()
		}
		if !readable {
			return mountSharedObjectBodyHealthResponse(sobject.WrapSharedObjectHealthError(
				sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
				sobject.ErrNotParticipant,
			)), nil
		}
	}

	// Mount the Space body, waiting for space/sobject on built-in Space body
	// types so MountSharedObjectBody does not report a starting or restarting
	// controller as ErrUnsupportedBodyType.
	mountedSpace, mountedSpaceRef, err := sobject.ExMountSharedObjectBody[space.SpaceSharedObjectBody](
		ctx,
		r.sharedObject.GetBus(),
		r.ref,
		bodyType,
		r.sharedObject,
		!space_sobject.HandlesBodyType(bodyType),
		nil,
	)
	if err != nil {
		return mountSharedObjectBodyHealthResponse(sobject.WrapSharedObjectHealthError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
			err,
		)), nil
	}
	if mountedSpace == nil {
		return mountSharedObjectBodyHealthResponse(sobject.WrapSharedObjectHealthError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
			fmt.Errorf("%w: %s", sobject.ErrUnsupportedBodyType, bodyType),
		)), nil
	}

	// Serve the Space resource until the client releases it.
	body := mountedSpace.GetSharedObjectBody()
	spaceResource := resource_space.NewSpaceResourceWithSessionPeerIDAndHostPluginID(
		r.le,
		r.b,
		body,
		resource_space.MountedBodySessionPeerID(body, r.sessionPeerID),
		r.hostPluginID,
		r.accountPlugins,
		r.bindingRegistry,
	)
	spaceResource.SetAppPluginIDs(r.appPluginIDs)
	spaceResource.SetSessionKeyBundle(r.sessionKeyBundle)

	// Run the plugins the Space resource's replay waits for, and keep the body
	// mounted, until the client releases the resource and every resource it
	// opened through it, such as the Space World.
	releaseOpPlugins := spaceResource.StartOpPluginLoader(ctx)
	mount := resource_world.NewResourceLease(func() {
		releaseOpPlugins()
		mountedSpaceRef.Release()
	})
	release := func() {
		spaceResource.Close()
		mount.Release()
	}
	id, err := resourceCtx.AddResourceValue(mount.WrapInvoker(spaceResource.GetMux()), spaceResource, release)
	if err != nil {
		release()
		return nil, err
	}
	return &s4wave_sobject.MountSharedObjectBodyResponse{
		Result: &s4wave_sobject.MountSharedObjectBodyResponse_ResourceId{
			ResourceId: id,
		},
	}, nil
}

// mountSharedObjectBodyHealthResponse reports a failed mount as body health.
func mountSharedObjectBodyHealthResponse(err error) *s4wave_sobject.MountSharedObjectBodyResponse {
	health, ok := sobject.GetSharedObjectHealthFromError(err)
	if !ok {
		health = sobject.BuildSharedObjectHealthFromError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_BODY,
			err,
		)
	}
	return &s4wave_sobject.MountSharedObjectBodyResponse{
		Result: &s4wave_sobject.MountSharedObjectBodyResponse_Health{
			Health: health,
		},
	}
}

// checkPinnedCaller refuses a stamped non-host plugin caller from mounting a
// SharedObject body outside its own Space unless it holds session-gateway approval.
func (r *SharedObjectResource) checkPinnedCaller(ctx context.Context) error {
	// Skip pinning for native, host-set, and session-gateway approved callers.
	caller := bldr_plugin.PluginCallerFromContext(ctx)
	if caller == nil || caller.GetHostSet() || bldr_plugin.SessionGatewayApprovedFromContext(ctx) {
		return nil
	}

	// Require the caller's binding key to match this SharedObject's Space.
	if caller.GetBindingKey() == space.SpaceEngineId(r.ref) {
		return nil
	}
	return errors.Errorf("plugin %q is not bound to this Space", caller.GetPluginId())
}
