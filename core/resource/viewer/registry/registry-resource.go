package resource_viewer_registry

import (
	"cmp"
	"context"
	"slices"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/resource/registration"
	s4wave_viewer_registry "github.com/s4wave/spacewave/sdk/viewer/registry"
)

// ViewerRegistryResource provides an in-memory viewer registry.
// Plugins register viewers via RegisterViewer and watch for changes via WatchViewers.
type ViewerRegistryResource struct {
	mux srpc.Invoker

	// generations owns visibility of prepared plugin registrations.
	generations   *registration.Registry
	surfaceBcasts map[s4wave_viewer_registry.ViewerSurface]*broadcast.Broadcast
	nextID        uint32
	registrations map[uint32]*s4wave_viewer_registry.ViewerRegistration
}

// NewViewerRegistryResource creates a new ViewerRegistryResource.
func NewViewerRegistryResource(generations *registration.Registry) *ViewerRegistryResource {
	// A standalone registry has its own admission boundary.
	if generations == nil {
		generations = registration.NewRegistry()
	}

	// Create the viewer registry with shared generation visibility and surface notifications.
	r := &ViewerRegistryResource{
		generations:   generations,
		nextID:        1,
		registrations: make(map[uint32]*s4wave_viewer_registry.ViewerRegistration),
		surfaceBcasts: make(map[s4wave_viewer_registry.ViewerSurface]*broadcast.Broadcast),
	}

	// Admission changes wake every surface after the shared visibility switch.
	generations.OnChange(func() {
		for surface := range r.surfaceBcasts {
			r.broadcastSurfaceLocked(surface)
		}
	})

	// Expose the viewer registry service through its RPC multiplexer.
	mux := srpc.NewMux()
	_ = s4wave_viewer_registry.SRPCRegisterViewerRegistryResourceService(mux, r)
	r.mux = mux
	return r
}

// GetMux returns the rpc mux.
func (r *ViewerRegistryResource) GetMux() srpc.Invoker {
	return r.mux
}

// normalizeViewerSurface resolves the requested surface to a concrete one.
// UNKNOWN is rejected, so callers must select a concrete surface.
func normalizeViewerSurface(
	surface s4wave_viewer_registry.ViewerSurface,
) (s4wave_viewer_registry.ViewerSurface, error) {
	switch surface {
	case s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_WEB:
		return s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_WEB, nil
	case s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_TUI:
		return s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_TUI, nil
	default:
		return s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_UNKNOWN, ErrInvalidViewerSurface
	}
}

// RegisterViewer registers a viewer for an object type.
func (r *ViewerRegistryResource) RegisterViewer(
	ctx context.Context,
	req *s4wave_viewer_registry.RegisterViewerRequest,
) (*s4wave_viewer_registry.RegisterViewerResponse, error) {
	// Validate the viewer registration and its surface, type, script, and component.
	reg := req.GetRegistration()
	if reg == nil {
		return nil, ErrRegistrationRequired
	}
	surface, err := normalizeViewerSurface(reg.GetSurface())
	if err != nil {
		return nil, err
	}
	if reg.GetTypeId() == "" {
		return nil, ErrTypeIdRequired
	}
	if reg.GetScriptPath() == "" {
		return nil, ErrScriptPathRequired
	}
	if reg.GetComponentId() == "" {
		return nil, ErrComponentIdRequired
	}

	// Resolve the plugin generation that controls registration visibility.
	generation, err := registration.FromContext(ctx, "")
	if err != nil {
		return nil, err
	}

	// Acquire the resource client that will retain the viewer registration.
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Copy the viewer registration with its normalized surface for storage.
	stored := reg.CloneVT()
	stored.Surface = surface

	// Bind the viewer registration to its generation and notify surface watchers.
	var regID uint32
	r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
		// Reserve a viewer registration ID and bind its stored record to the generation.
		regID = r.nextID
		r.nextID++
		if err = r.generations.BindLocked(stored, generation); err != nil {
			return
		}

		// Publish the bound viewer registration and wake its surface watchers.
		r.registrations[regID] = stored
		r.broadcastSurfaceLocked(surface)
	})
	if err != nil {
		return nil, err
	}

	// Tie the viewer registration to a client resource and remove it on release.
	emptyMux := srpc.NewMux()
	resourceID, err := client.AddResource(emptyMux, func() {
		r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
			if _, ok := r.registrations[regID]; ok {
				r.generations.ForgetLocked(r.registrations[regID])
				delete(r.registrations, regID)
				r.broadcastSurfaceLocked(surface)
			}
		})
	})
	if err != nil {
		r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
			r.generations.ForgetLocked(r.registrations[regID])
			delete(r.registrations, regID)
			r.broadcastSurfaceLocked(surface)
		})
		return nil, err
	}

	return &s4wave_viewer_registry.RegisterViewerResponse{ResourceId: resourceID}, nil
}

// ListViewers returns registered viewers for the requested surface.
func (r *ViewerRegistryResource) ListViewers(
	ctx context.Context,
	req *s4wave_viewer_registry.ListViewersRequest,
) (*s4wave_viewer_registry.ListViewersResponse, error) {
	// Validate the surface requested by the viewer list.
	surface, err := normalizeViewerSurface(req.GetSurface())
	if err != nil {
		return nil, err
	}

	// Snapshot the visible viewer registrations under the registry lock.
	var regs []*s4wave_viewer_registry.ViewerRegistration
	r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
		regs = r.getRegistrationsLocked(surface, req.GetInstanceKey())
	})
	return &s4wave_viewer_registry.ListViewersResponse{Registrations: regs}, nil
}

// WatchViewers streams registration changes for the requested surface.
func (r *ViewerRegistryResource) WatchViewers(
	req *s4wave_viewer_registry.WatchViewersRequest,
	strm s4wave_viewer_registry.SRPCViewerRegistryResourceService_WatchViewersStream,
) error {
	surface, err := normalizeViewerSurface(req.GetSurface())
	if err != nil {
		return err
	}
	ctx := strm.Context()

	for {
		var regs []*s4wave_viewer_registry.ViewerRegistration
		var waitCh <-chan struct{}

		r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
			regs = r.getRegistrationsLocked(surface, req.GetInstanceKey())
			r.getSurfaceBroadcastLocked(surface).HoldLock(func(
				_ func(),
				getWaitCh func() <-chan struct{},
			) {
				waitCh = getWaitCh()
			})
		})

		if err := strm.Send(&s4wave_viewer_registry.WatchViewersResponse{
			Registrations: regs,
		}); err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// getSurfaceBroadcastLocked returns the notification state for surface.
// The caller runs in a Registry transaction.
func (r *ViewerRegistryResource) getSurfaceBroadcastLocked(
	surface s4wave_viewer_registry.ViewerSurface,
) *broadcast.Broadcast {
	surfaceBcast := r.surfaceBcasts[surface]
	if surfaceBcast == nil {
		surfaceBcast = &broadcast.Broadcast{}
		r.surfaceBcasts[surface] = surfaceBcast
	}
	return surfaceBcast
}

// broadcastSurfaceLocked wakes watchers for surface.
// The caller runs in a Registry transaction.
func (r *ViewerRegistryResource) broadcastSurfaceLocked(
	surface s4wave_viewer_registry.ViewerSurface,
) {
	r.getSurfaceBroadcastLocked(surface).HoldLock(func(
		broadcast func(),
		_ func() <-chan struct{},
	) {
		broadcast()
	})
}

// getRegistrationsLocked returns a snapshot of registrations for surface.
// The caller runs in a Registry transaction.
func (r *ViewerRegistryResource) getRegistrationsLocked(
	surface s4wave_viewer_registry.ViewerSurface,
	instanceKey string,
) []*s4wave_viewer_registry.ViewerRegistration {
	// Select the visible viewer registrations by surface, type, and component.
	regs := make([]*s4wave_viewer_registry.ViewerRegistration, 0, len(r.registrations))
	type viewerKey struct {
		surface             s4wave_viewer_registry.ViewerSurface
		typeID, componentID string
	}
	selected := registration.SelectLocked(r.generations, r.registrations, instanceKey, func(reg *s4wave_viewer_registry.ViewerRegistration) viewerKey {
		return viewerKey{surface: reg.GetSurface(), typeID: reg.GetTypeId(), componentID: reg.GetComponentId()}
	})

	// Copy the selected viewer registrations for the requested surface.
	for _, reg := range selected {
		if reg.GetSurface() != surface {
			continue
		}
		regs = append(regs, reg.CloneVT())
	}

	// Order the viewer snapshot deterministically by type, default priority, and component.
	slices.SortFunc(regs, func(a, b *s4wave_viewer_registry.ViewerRegistration) int {
		aDefault, bDefault := 1, 1
		if a.GetDefaultForType() {
			aDefault = 0
		}
		if b.GetDefaultForType() {
			bDefault = 0
		}
		return cmp.Or(
			cmp.Compare(a.GetTypeId(), b.GetTypeId()),
			cmp.Compare(aDefault, bDefault),
			cmp.Compare(a.GetComponentId(), b.GetComponentId()),
		)
	})
	return regs
}

// _ is a type assertion
var _ s4wave_viewer_registry.SRPCViewerRegistryResourceServiceServer = (*ViewerRegistryResource)(nil)
