package resource_cdn

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	cdn_copy "github.com/s4wave/spacewave/core/cdn"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/space"
	space_resolve "github.com/s4wave/spacewave/core/space/resolve"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
	"github.com/sirupsen/logrus"
)

// CdnResource exposes one CDN instance through the resource protocol.
// The instance outlives the resource and remains owned by its registry.
type CdnResource struct {
	// le records mount and copy failures.
	le *logrus.Entry
	// b resolves destination Spaces and their storage.
	b bus.Bus
	// mux serves this resource's RPC methods.
	mux srpc.Invoker
	// instance is borrowed from the CDN registry.
	instance *CdnInstance
	// appPluginIDs is the immutable application declaration supplied before publication.
	appPluginIDs []string
	// openSpaceBodyFn overrides instance.openSpaceBody in package tests.
	openSpaceBodyFn func(ctx context.Context) (space.SpaceSharedObjectBody, func(), error)
}

// NewCdnResource constructs a CdnResource bound to the supplied instance.
// The caller retains ownership of the instance. CdnResource does not tear
// down the instance on its own.
func NewCdnResource(le *logrus.Entry, b bus.Bus, instance *CdnInstance) *CdnResource {
	r := &CdnResource{le: le, b: b, instance: instance}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return s4wave_cdn.SRPCRegisterCdnResourceService(mux, r)
	})
	return r
}

// GetMux returns the rpc mux.
func (r *CdnResource) GetMux() srpc.Invoker {
	return r.mux
}

// GetCdnSpaceId returns the CDN Space ULID this resource is bound to.
func (r *CdnResource) GetCdnSpaceId(
	_ context.Context,
	_ *s4wave_cdn.GetCdnSpaceIdRequest,
) (*s4wave_cdn.GetCdnSpaceIdResponse, error) {
	return &s4wave_cdn.GetCdnSpaceIdResponse{
		SpaceId: r.instance.GetSpaceID(),
	}, nil
}

// MountCdnSpace mounts the CDN SharedObject as a read-only Space resource on
// the caller's client. Reuses the shared cdn_sharedobject.NewWorldEngine +
// NewCdnSpaceBody + resource_space.NewSpaceResource machinery that backs the
// CdnBodyType branch in resource_sobject.MountSharedObjectBody, so both
// mount paths produce structurally identical SpaceResources.
func (r *CdnResource) MountCdnSpace(
	ctx context.Context,
	_ *s4wave_cdn.MountCdnSpaceRequest,
) (*s4wave_cdn.MountCdnSpaceResponse, error) {
	// Bind the mount to the requesting resource client.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Open the current published CDN head for this operation.
	body, releaseEngine, err := r.openMountedSpaceBody(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "build cdn world engine")
	}
	spaceResource := resource_space.NewSpaceResource(r.le, r.b, body)
	spaceResource.SetAppPluginIDs(r.appPluginIDs)

	// Release the engine once the client released the Space and every resource it
	// opened through it.
	mount := resource_world.NewResourceLease(func() {
		if releaseEngine != nil {
			releaseEngine()
		}
	})
	release := sync.OnceFunc(func() {
		spaceResource.Close()
		mount.Release()
	})
	id, err := resourceCtx.AddResource(mount.WrapInvoker(spaceResource.GetMux()), release)
	if err != nil {
		release()
		return nil, errors.Wrap(err, "add cdn space resource")
	}
	return &s4wave_cdn.MountCdnSpaceResponse{ResourceId: id}, nil
}

// openMountedSpaceBody opens the CDN Space body and returns its engine release callback.
func (r *CdnResource) openMountedSpaceBody(ctx context.Context) (space.SpaceSharedObjectBody, func(), error) {
	if r.openSpaceBodyFn != nil {
		return r.openSpaceBodyFn(ctx)
	}
	body, we, err := r.instance.openSpaceBody(ctx, r.le, r.b)
	if err != nil {
		return nil, nil, err
	}
	return body, we.Release, nil
}

// CopyV86ImageToSpace copies a V86Image from this CDN Space into a user-owned
// destination Space identified by session index + destination space id.
// Source is a fresh read-only WorldEngine built from the bound CdnInstance.
// The destination is resolved via space_resolve.ResolveSpace using the caller's
// session. Both engines are released before the RPC returns. Underlying
// copy semantics (metadata block + five asset edges, dedupe by target key)
// are handled by core/cdn.CopyV86ImageFromCdn.
func (r *CdnResource) CopyV86ImageToSpace(
	req *s4wave_cdn.CopyV86ImageToSpaceRequest,
	strm s4wave_cdn.SRPCCdnResourceService_CopyV86ImageToSpaceStream,
) error {
	// Validate both object identities before opening either Space.
	ctx := strm.Context()
	if req.GetDstSpaceId() == "" {
		return errors.New("dst_space_id is required")
	}
	if req.GetSrcObjectKey() == "" {
		return errors.New("src_object_key is required")
	}
	if req.GetDstObjectKey() == "" {
		return errors.New("dst_object_key is required")
	}

	// Expose CDN acquisition progress before network reads begin.
	if err := strm.Send(&s4wave_cdn.CopyV86ImageToSpaceProgress{
		Stage: s4wave_cdn.CopyV86ImageToSpaceStage_CopyV86ImageToSpaceStage_FETCHING,
	}); err != nil {
		return err
	}

	// Open the current published CDN head for this operation.
	srcEngine, err := r.instance.openWorldEngine(ctx, r.le, r.b)
	if err != nil {
		return errors.Wrap(err, "build cdn source world engine")
	}
	defer srcEngine.Release()

	// Resolve write authority through the caller's session.
	resolved, dstCleanup, err := space_resolve.ResolveSpace(ctx, r.b, req.GetSessionIdx(), req.GetDstSpaceId())
	if err != nil {
		return errors.Wrap(err, "resolve destination space")
	}
	defer dstCleanup()

	// Keep the CDN source read-only while allowing destination writes.
	src := world.NewEngineWorldState(srcEngine.Engine, false)
	dst := world.NewEngineWorldState(resolved.Engine, true)

	// Delegate block traversal and progress accounting to the copy owner.
	if err := strm.Send(&s4wave_cdn.CopyV86ImageToSpaceProgress{
		Stage: s4wave_cdn.CopyV86ImageToSpaceStage_CopyV86ImageToSpaceStage_COPYING,
	}); err != nil {
		return err
	}
	var finalStats bucket_lookup.ObjectCopyStats
	if err := cdn_copy.CopyV86ImageFromCdnWithProgress(
		ctx,
		src,
		dst,
		req.GetSrcObjectKey(),
		req.GetDstObjectKey(),
		func(stats bucket_lookup.ObjectCopyStats) error {
			finalStats = stats
			return strm.Send(copyV86ImageProgress(
				s4wave_cdn.CopyV86ImageToSpaceStage_CopyV86ImageToSpaceStage_COPYING,
				stats,
			))
		},
	); err != nil {
		return err
	}
	return strm.Send(copyV86ImageProgress(
		s4wave_cdn.CopyV86ImageToSpaceStage_CopyV86ImageToSpaceStage_DONE,
		finalStats,
	))
}

// copyV86ImageProgress projects block-copy counters into the RPC progress message.
func copyV86ImageProgress(
	stage s4wave_cdn.CopyV86ImageToSpaceStage,
	stats bucket_lookup.ObjectCopyStats,
) *s4wave_cdn.CopyV86ImageToSpaceProgress {
	return &s4wave_cdn.CopyV86ImageToSpaceProgress{
		Stage:              stage,
		BlocksSeen:         uint64(stats.BlocksSeen),         //nolint:gosec // progress counters are nonnegative by contract.
		BlocksCopied:       uint64(stats.BlocksCopied),       //nolint:gosec // progress counters are nonnegative by contract.
		BlocksWritten:      uint64(stats.BlocksWritten),      //nolint:gosec // progress counters are nonnegative by contract.
		LogicalSourceBytes: uint64(stats.LogicalSourceBytes), //nolint:gosec // progress counters are nonnegative by contract.
	}
}

// SetAppPluginIDs supplies application composition before the resource is published.
func (r *CdnResource) SetAppPluginIDs(ids []string) {
	r.appPluginIDs = slices.Clone(ids)
}

// _ is a type assertion.
var _ s4wave_cdn.SRPCCdnResourceServiceServer = (*CdnResource)(nil)
