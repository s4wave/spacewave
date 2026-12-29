package resource_quickstart_registry

import (
	"context"

	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	s4wave_plugin "github.com/s4wave/spacewave/sdk/plugin"
	s4wave_quickstart_registry "github.com/s4wave/spacewave/sdk/quickstart/registry"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// ExecuteQuickstart runs a registered Quickstart seed handler against a mounted Space.
func (r *QuickstartRegistryResource) ExecuteQuickstart(
	ctx context.Context,
	req *s4wave_quickstart_registry.ExecuteQuickstartRequest,
) (*s4wave_quickstart_registry.ExecuteQuickstartResponse, error) {
	// Require a Quickstart identity, Space resource and execution bus.
	quickstartID := req.GetQuickstartId()
	if quickstartID == "" {
		return nil, ErrQuickstartIdRequired
	}
	if req.GetSpaceResourceId() == 0 {
		return nil, ErrSpaceResourceIdRequired
	}
	if r.b == nil {
		return nil, ErrQuickstartExecutionUnavailable
	}

	// Resolve the mounted Space from the calling resource client.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	spaceValue, err := resourceCtx.GetResourceValue(req.GetSpaceResourceId())
	if err != nil {
		return nil, err
	}
	spaceResource, ok := spaceValue.(*resource_space.SpaceResource)
	if !ok || spaceResource == nil {
		return nil, ErrSpaceResourceRequired
	}

	// Find the Quickstart registration visible to the Space engine.
	reg, instanceKey := r.LookupRegistration(quickstartID, spaceResource.GetWorldEngineID())
	if reg == nil {
		return nil, ErrQuickstartNotRegistered
	}

	// Connect to the Quickstart plugin at its registered manifest, in the
	// installation that registered it.
	resourceClientCtx := resourceCtx.Context()
	resources, err := s4wave_plugin.ConnectPluginResourcesAtManifest(resourceClientCtx, r.b, reg.GetPluginId(), instanceKey, reg.GetManifestRoot())
	if err != nil {
		return s4wave_quickstart_registry.ExecuteErrorResponse(req, errors.Wrap(err, "connect to quickstart plugin"))
	}
	defer resources.Release()

	// Attach the Space world engine to the Quickstart plugin for this request,
	// writing as that plugin.
	engineResource, err := spaceResource.NewWorldEngineResource(
		resource_world.WithWriteGuard(space_world_optypes.NewPluginWriteGuard(reg.GetPluginId())),
	)
	if err != nil {
		return nil, err
	}
	defer engineResource.Close()
	lentCaller := &bldr_plugin.PluginCaller{PluginId: reg.GetPluginId(), BindingKey: spaceResource.GetWorldEngineID()}
	engineResourceID, err := resources.AttachFilteredResource(
		ctx,
		"quickstart-world-engine",
		engineResource.GetMux(),
		plugin_access.NewBoundFilter(r.le, lentCaller, nil),
	)
	if err != nil {
		return nil, errors.Wrap(err, "attach quickstart world engine")
	}
	defer func() {
		_ = resources.DetachResource(ctx, engineResourceID)
	}()

	// Acquire the plugin root client for the seed handler.
	rootClient, rootRef, err := resources.OpenRootClient()
	if err != nil {
		return nil, errors.Wrap(err, "get plugin root client")
	}
	defer rootRef.Release()

	// Seed the Quickstart through the plugin handler using the attached engine.
	handler := s4wave_quickstart_registry.NewSRPCQuickstartHandlerServiceClient(rootClient)
	resp, err := handler.SeedQuickstart(ctx, &s4wave_quickstart_registry.SeedQuickstartRequest{
		QuickstartId:             quickstartID,
		AttachedEngineResourceId: engineResourceID,
		KnownErrorCode:           s4wave_world.KnownErrorCode,
	})
	if err != nil {
		return nil, errors.Wrapf(
			err,
			"seed quickstart plugin_id=%s capability=engine attached_root_id=%d path=SeedQuickstart quickstart_id=%s",
			reg.GetPluginId(),
			engineResourceID,
			quickstartID,
		)
	}

	// Forward the typed error the plugin returned to a client that decodes its
	// code. Any other client fails the call with the message, as it did before
	// the response carried a code, so it never reads a refused seed as success.
	if seedErr := resp.GetError(); seedErr != nil {
		wrapped := errors.Wrapf(
			seedErr,
			"seed quickstart plugin_id=%s quickstart_id=%s",
			reg.GetPluginId(),
			quickstartID,
		)
		code := s4wave_quickstart_registry.ResponseErrorCode(req.GetKnownErrorCode(), seedErr)
		if code == s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED {
			return nil, wrapped
		}
		return &s4wave_quickstart_registry.ExecuteQuickstartResponse{
			ErrorCode:    code,
			ErrorMessage: wrapped.Error(),
		}, nil
	}

	return &s4wave_quickstart_registry.ExecuteQuickstartResponse{
		IndexPath: resp.GetIndexPath(),
		PluginIds: mergePluginIDs(
			reg.GetRequiredPluginIds(),
			resp.GetPluginIds(),
		),
	}, nil
}
