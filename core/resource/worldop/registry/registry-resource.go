package resource_worldop_registry

import (
	"context"
	"strings"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/resource/registration"
	s4wave_worldop_registry "github.com/s4wave/spacewave/sdk/worldop/registry"
)

// WorldOpRegistryResource provides an in-memory world op registry.
// Plugins register world ops via RegisterWorldOp and watch for changes via WatchWorldOps.
type WorldOpRegistryResource struct {
	mux srpc.Invoker

	// generations owns visibility of prepared plugin registrations.
	generations   *registration.Registry
	nextID        uint32
	registrations map[uint32]*s4wave_worldop_registry.WorldOpRegistration
}

// NewWorldOpRegistryResource creates a new WorldOpRegistryResource.
func NewWorldOpRegistryResource(generations *registration.Registry) *WorldOpRegistryResource {
	// A standalone registry has its own admission boundary.
	if generations == nil {
		generations = registration.NewRegistry()
	}
	r := &WorldOpRegistryResource{
		generations:   generations,
		nextID:        1,
		registrations: make(map[uint32]*s4wave_worldop_registry.WorldOpRegistration),
	}
	mux := srpc.NewMux()
	_ = s4wave_worldop_registry.SRPCRegisterWorldOpRegistryResourceService(mux, r)
	r.mux = mux
	return r
}

// GetMux returns the rpc mux.
func (r *WorldOpRegistryResource) GetMux() srpc.Invoker {
	return r.mux
}

// RegisterWorldOp registers a world op from a plugin.
func (r *WorldOpRegistryResource) RegisterWorldOp(
	ctx context.Context,
	req *s4wave_worldop_registry.RegisterWorldOpRequest,
) (*s4wave_worldop_registry.RegisterWorldOpResponse, error) {
	// Require operation and plugin identifiers before registering a handler.
	opTypeID := req.GetOperationTypeId()
	pluginID := req.GetPluginId()
	if opTypeID == "" {
		return nil, ErrOperationTypeIdRequired
	}
	if pluginID == "" {
		return nil, ErrPluginIdRequired
	}

	// Require a namespace prefix before the first '/'. The prefix need not match
	// pluginID: a single plugin (e.g. spacewave-v86) may serve multiple op
	// namespaces.
	if !strings.Contains(opTypeID, "/") {
		return nil, ErrOpTypeIdMustHavePluginPrefix
	}

	// Resolve the plugin generation that will supply this operation handler.
	generation, err := registration.FromContext(ctx, pluginID)
	if err != nil {
		return nil, err
	}

	// Acquire the client context that will retain the registration resource.
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Reserve an operation registration and bind it to the plugin generation.
	var regID uint32
	duplicate := false
	r.generations.Transact(func(broadcast func(), _ func() <-chan struct{}) {
		// Reject a conflicting operation name before reserving its registration.
		for _, v := range r.registrations {
			if v.GetOperationTypeId() == opTypeID && !r.generations.CanShareNameLocked(v, generation) {
				duplicate = true
				return
			}
		}

		// Bind the new operation registration and remove it if binding fails.
		regID = r.nextID
		r.nextID++
		r.registrations[regID] = &s4wave_worldop_registry.WorldOpRegistration{
			OperationTypeId: opTypeID,
			RegistrationId:  regID,
			PluginId:        pluginID,
		}
		err = r.generations.BindLocked(r.registrations[regID], generation)
		if err != nil {
			r.generations.ForgetLocked(r.registrations[regID])
			delete(r.registrations, regID)
			return
		}
		broadcast()
	})
	if err != nil {
		return nil, err
	}
	if duplicate {
		return nil, ErrOperationTypeAlreadyRegistered
	}

	// Tie the operation registration lifetime to its client resource.
	emptyMux := srpc.NewMux()
	resourceID, err := client.AddResource(emptyMux, func() {
		r.generations.Transact(func(broadcast func(), _ func() <-chan struct{}) {
			if _, ok := r.registrations[regID]; ok {
				r.generations.ForgetLocked(r.registrations[regID])
				delete(r.registrations, regID)
				broadcast()
			}
		})
	})
	if err != nil {
		r.generations.Transact(func(broadcast func(), _ func() <-chan struct{}) {
			r.generations.ForgetLocked(r.registrations[regID])
			delete(r.registrations, regID)
			broadcast()
		})
		return nil, err
	}

	return &s4wave_worldop_registry.RegisterWorldOpResponse{ResourceId: resourceID}, nil
}

// WatchWorldOps streams all registered world ops.
func (r *WorldOpRegistryResource) WatchWorldOps(
	req *s4wave_worldop_registry.WatchWorldOpsRequest,
	strm s4wave_worldop_registry.SRPCWorldOpRegistryResourceService_WatchWorldOpsStream,
) error {
	ctx := strm.Context()

	for {
		var regs []*s4wave_worldop_registry.WorldOpRegistration
		var waitCh <-chan struct{}
		r.generations.Transact(func(_ func(), nextChange func() <-chan struct{}) {
			regs = r.getRegistrationsLocked(req.GetInstanceKey())
			waitCh = nextChange()
		})

		if err := strm.Send(&s4wave_worldop_registry.WatchWorldOpsResponse{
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

// LookupRegistrationByOpType finds a registration by operation type ID.
func (r *WorldOpRegistryResource) LookupRegistrationByOpType(
	opTypeID, instanceKey string,
) *s4wave_worldop_registry.WorldOpRegistration {
	var reg *s4wave_worldop_registry.WorldOpRegistration
	r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
		reg, _ = r.lookupPluginInstanceLocked(opTypeID, instanceKey)
	})
	return reg
}

// WatchRegistration returns a clone of the selected registration, its serving
// instance key (empty for a global registration), and a channel closed by the
// next registry change. The channel is available even when no handler exists,
// and a wakeup can leave the selection unchanged.
func (r *WorldOpRegistryResource) WatchRegistration(
	opTypeID, instanceKey string,
) (*s4wave_worldop_registry.WorldOpRegistration, string, <-chan struct{}) {
	// Capture the selection and its notification under the same lock.
	var reg *s4wave_worldop_registry.WorldOpRegistration
	var pluginInstanceKey string
	var waitCh <-chan struct{}
	r.generations.Transact(func(_ func(), nextChange func() <-chan struct{}) {
		reg, pluginInstanceKey = r.lookupPluginInstanceLocked(opTypeID, instanceKey)
		waitCh = nextChange()
	})
	return reg, pluginInstanceKey, waitCh
}

// PluginInstalledIn reports whether pluginID holds a visible registration scoped
// to the installation instanceKey names, which means the plugin is installed
// there even when it no longer registers some historical handler. A global
// registration, or one scoped to another installation, does not count.
func (r *WorldOpRegistryResource) PluginInstalledIn(pluginID, instanceKey string) bool {
	// An empty key names no installation.
	if instanceKey == "" {
		return false
	}

	// Look for the plugin's scoped registration in one registry transaction.
	var installed bool
	r.generations.Transact(func(_ func(), _ func() <-chan struct{}) {
		selected := registration.SelectLocked(r.generations, r.registrations, instanceKey, (*s4wave_worldop_registry.WorldOpRegistration).GetOperationTypeId)
		for _, v := range selected {
			if v.GetPluginId() == pluginID && r.generations.InstanceKeyLocked(v) == instanceKey {
				installed = true
				return
			}
		}
	})
	return installed
}

// lookupPluginInstanceLocked returns a clone of the selected registration and
// the instance that serves it. The caller holds the registry broadcast lock.
func (r *WorldOpRegistryResource) lookupPluginInstanceLocked(
	opTypeID, instanceKey string,
) (*s4wave_worldop_registry.WorldOpRegistration, string) {
	selected := registration.SelectLocked(r.generations, r.registrations, instanceKey, (*s4wave_worldop_registry.WorldOpRegistration).GetOperationTypeId)
	for _, v := range selected {
		if v.GetOperationTypeId() == opTypeID {
			return v.CloneVT(), r.generations.InstanceKeyLocked(v)
		}
	}
	return nil, ""
}

// getRegistrationsLocked returns a snapshot of all registrations.
// The caller runs in a Registry transaction.
func (r *WorldOpRegistryResource) getRegistrationsLocked(instanceKey string) []*s4wave_worldop_registry.WorldOpRegistration {
	selected := registration.SelectLocked(r.generations, r.registrations, instanceKey, (*s4wave_worldop_registry.WorldOpRegistration).GetOperationTypeId)
	regs := make([]*s4wave_worldop_registry.WorldOpRegistration, 0, len(selected))
	for _, reg := range selected {
		regs = append(regs, reg.CloneVT())
	}
	return regs
}

// _ is a type assertion
var _ s4wave_worldop_registry.SRPCWorldOpRegistryResourceServiceServer = (*WorldOpRegistryResource)(nil)
