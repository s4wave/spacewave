package resource_space

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// LookupSpaceOSServices resolves the live mounted SpaceResource serving OS
// services for a given Space ID and local session peer ID.
type LookupSpaceOSServices interface {
	directive.Directive

	// LookupSpaceOSServicesSpaceID returns the target Space shared object ID.
	LookupSpaceOSServicesSpaceID() string
	// LookupSpaceOSServicesSessionPeerID returns the local session peer ID.
	LookupSpaceOSServicesSessionPeerID() string
}

// lookupSpaceOSServices implements LookupSpaceOSServices.
type lookupSpaceOSServices struct {
	// spaceID is the target Space shared object ID.
	spaceID string
	// sessionPeerID is the local session peer ID owning the Space mount.
	sessionPeerID string
}

// NewLookupSpaceOSServices constructs a LookupSpaceOSServices directive for
// spaceID and sessionPeerID.
func NewLookupSpaceOSServices(spaceID, sessionPeerID string) LookupSpaceOSServices {
	return &lookupSpaceOSServices{
		spaceID:       strings.TrimSpace(spaceID),
		sessionPeerID: strings.TrimSpace(sessionPeerID),
	}
}

// LookupSpaceOSServicesSpaceID returns the target Space shared object ID.
func (d *lookupSpaceOSServices) LookupSpaceOSServicesSpaceID() string {
	return d.spaceID
}

// LookupSpaceOSServicesSessionPeerID returns the local session peer ID.
func (d *lookupSpaceOSServices) LookupSpaceOSServicesSessionPeerID() string {
	return d.sessionPeerID
}

// Validate validates the lookup directive.
func (d *lookupSpaceOSServices) Validate() error {
	if d.spaceID == "" {
		return errors.New("lookup space OS services requires space_id")
	}
	if d.sessionPeerID == "" {
		return errors.New("lookup space OS services requires session_peer_id")
	}
	return nil
}

// GetValueOptions returns the directive value options.
func (d *lookupSpaceOSServices) GetValueOptions() directive.ValueOptions {
	return directive.ValueOptions{}
}

// IsEquivalent checks whether two LookupSpaceOSServices directives match.
func (d *lookupSpaceOSServices) IsEquivalent(other directive.Directive) bool {
	od, ok := other.(LookupSpaceOSServices)
	if !ok {
		return false
	}
	return d.spaceID == od.LookupSpaceOSServicesSpaceID() &&
		d.sessionPeerID == od.LookupSpaceOSServicesSessionPeerID()
}

// Superceeds reports whether this directive supersedes another.
func (d *lookupSpaceOSServices) Superceeds(other directive.Directive) bool {
	return false
}

// GetName returns the directive name.
func (d *lookupSpaceOSServices) GetName() string {
	return "LookupSpaceOSServices"
}

// GetDebugVals returns debug values for directive inspection.
func (d *lookupSpaceOSServices) GetDebugVals() directive.DebugValues {
	return directive.DebugValues{
		"space-id":        []string{d.spaceID},
		"session-peer-id": []string{d.sessionPeerID},
	}
}

// GetOSServicesInvoker returns an srpc.Invoker that dispatches strictly the
// three whitelisted OS StarPC services onto this SpaceResource mux, refusing
// all other SpaceResourceService RPCs such as secrets and World access.
func (r *SpaceResource) GetOSServicesInvoker() srpc.Invoker {
	return srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
		if !s4wave_device.IsAllowedOSServiceID(serviceID) {
			return true, errors.Errorf("os services host: service %q is not allowed", serviceID)
		}
		if r == nil || r.mux == nil {
			return true, errors.New("os services host: Space resource is not mounted")
		}
		return r.mux.InvokeMethod(serviceID, methodID, strm)
	})
}

// RegisterServedOSServices binds the lookup to a reconciler's Space lifetime.
// Only a matching host request acquires a mount. Ordinary client and plugin
// mounts cannot publish or displace the host's resource.
func RegisterServedOSServices(
	b bus.Bus, spaceID, sessionPeerID string,
	acquire func(context.Context, func()) (*SpaceResource, func(), error),
) (func(), error) {
	if b == nil || spaceID == "" || sessionPeerID == "" || acquire == nil {
		return nil, errors.New("os services: incomplete served Space binding")
	}
	return b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(LookupSpaceOSServices)
		if !ok || dir.LookupSpaceOSServicesSpaceID() != spaceID || dir.LookupSpaceOSServicesSessionPeerID() != sessionPeerID {
			return nil, nil
		}
		return directive.R(directive.NewAccessResolver(acquire), nil)
	}))
}

// _ is a type assertion.
var _ LookupSpaceOSServices = (*lookupSpaceOSServices)(nil)
