package registration

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	sdk_registration "github.com/s4wave/spacewave/sdk/plugin/registration"
)

// generationKey carries a caller-owned registration scope through existing RPCs.
type generationKey struct{}

// binding identifies independently admitted installations of a plugin family.
type binding struct {
	pluginID    string
	instanceKey string
}

// Generation retains one plugin executable's private or admitted registrations.
// Its state is protected by the Registry broadcast lock.
type Generation struct {
	// registry owns admission across all participating registries.
	registry *Registry
	// binding identifies the family and installation replaced during activation.
	binding
	// manifestRoot identifies the implementation served by this generation.
	manifestRoot string
	// root serves the existing registration methods.
	root srpc.Invoker
	// mux serves this generation's activation method.
	mux srpc.Mux
	// activated prevents a retired generation from being admitted again.
	activated bool
	// previous keeps the last working group recoverable until its worker retires.
	previous *Generation
	// closed records release of the scope Resource.
	closed bool
	// implicit marks the scope of an ungrouped registration made by a plugin
	// bound to an installation. It has no admission: its members are visible
	// to that installation at once and are never grouped with a prepared
	// generation.
	implicit bool
}

// implicitScope returns the scope of an ungrouped registration made by caller,
// or nil when the registration is global. A plugin the host bound to an
// installation, such as a Space, serves only that installation, so its
// ungrouped registrations rank as that installation's. A call from the host,
// or from a plugin with no binding, registers globally.
func implicitScope(caller *bldr_plugin.PluginCaller) *Generation {
	if caller == nil || caller.GetBindingKey() == "" {
		return nil
	}
	return &Generation{
		binding:  binding{pluginID: caller.GetPluginId(), instanceKey: caller.GetBindingKey()},
		implicit: true,
	}
}

// ManifestRoot returns the exact implementation registered by this generation.
func (g *Generation) ManifestRoot() string {
	return g.manifestRoot
}

// FromContext returns the registration scope of the call: the private
// generation it was made through, or for an ungrouped call from a plugin bound
// to an installation, an implicit scope of that installation. It returns nil
// for a global registration, which is a call outside any installation. A named
// plugin must match a private generation's family.
//
// The implicit scope keeps an ungrouped registration from a Space's plugin out
// of every other Space. Old builds register this way, so the call is scoped
// rather than refused.
func FromContext(ctx context.Context, pluginID string) (*Generation, error) {
	// Prefer the private generation the call was made through.
	generation, _ := ctx.Value(generationKey{}).(*Generation)
	if generation != nil {
		if pluginID != "" && generation.pluginID != pluginID {
			return nil, errors.New("registration belongs to another plugin family")
		}
		return generation, nil
	}

	// Scope an ungrouped call to the installation its plugin is bound to. A
	// named plugin must be the caller's own family, as for a prepared generation.
	scope := implicitScope(bldr_plugin.PluginCallerFromContext(ctx))
	if scope != nil && pluginID != "" && scope.pluginID != pluginID {
		return nil, errors.New("registration belongs to another plugin family")
	}
	return scope, nil
}

// Activate publishes the whole generation in one critical section. Retrying the
// active generation succeeds, but a retired or closed generation cannot
// supersede the active generation.
func (g *Generation) Activate(ctx context.Context, req *sdk_registration.ActivateRequest) (*sdk_registration.ActivateResponse, error) {
	// An implicit scope has no registry and no admission to activate.
	if g == nil || g.registry == nil || g.implicit {
		return nil, errors.New("registration scope is not a prepared generation")
	}
	var err error
	g.registry.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Do not publish after the request or owning Resource was canceled.
		if err = ctx.Err(); err != nil {
			return
		}
		if g.closed || g.activated && g.registry.active[g.binding] != g {
			err = errors.New("plugin generation has been retired")
			return
		}
		if g.registry.active[g.binding] == g {
			return
		}

		// Change visibility before notifying every registry that exposes the group.
		g.previous = g.registry.active[g.binding]
		g.activated = true
		g.registry.active[g.binding] = g
		for _, changed := range g.registry.changed {
			changed()
		}
		broadcast()
	})
	if err != nil {
		return nil, err
	}
	return &sdk_registration.ActivateResponse{}, nil
}

// Close hides this generation. During handover, a failed candidate restores the
// still-retained previous worker. Once that worker retires it cannot reappear.
func (g *Generation) Close() {
	// An implicit scope has no registry state to release.
	if g == nil || g.registry == nil || g.implicit {
		return
	}
	g.registry.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Release the generation once and detach retired groups from the handover chain.
		if g.closed {
			return
		}
		g.closed = true
		current := g.registry.active[g.binding]
		if current != g {
			// Unlink a retired group from the short handover chain.
			for next := current; next != nil; next = next.previous {
				if next.previous == g {
					next.previous = g.previous
					break
				}
			}
			g.previous = nil
			return
		}

		// Restore the retained generation before notifying registry readers.
		delete(g.registry.active, g.binding)
		if g.previous != nil {
			g.registry.active[g.binding] = g.previous
		}
		g.previous = nil
		for _, changed := range g.registry.changed {
			changed()
		}
		broadcast()
	})
}

// InvokeMethod binds registration calls to this private generation. Other root
// services are deliberately absent from a registration scope.
func (g *Generation) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	if serviceID == sdk_registration.SRPCGenerationServiceServiceID {
		return g.mux.InvokeMethod(serviceID, methodID, strm)
	}
	switch serviceID {
	case "s4wave.objecttype.registry.ObjectTypeRegistryResourceService",
		"s4wave.worldop.registry.WorldOpRegistryResourceService",
		"s4wave.viewer.registry.ViewerRegistryResourceService",
		"s4wave.quickstart.registry.QuickstartRegistryResourceService",
		"s4wave.wizard.ObjectWizardRegistryResourceService",
		"s4wave.flowgraph.registry.NodeTypeRegistryResourceService":
		ctx := context.WithValue(strm.Context(), generationKey{}, g)
		return g.root.InvokeMethod(serviceID, methodID, srpc.NewStreamWithContext(strm, ctx))
	default:
		return false, nil
	}
}

var _ srpc.Invoker = (*Generation)(nil)
