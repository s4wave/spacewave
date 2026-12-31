package s4wave_device

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// AccessOSServices opens a child resource whose invoker forwards strictly the
// three whitelisted OS StarPC services to this Device over the viewer's
// authenticated Session transport. It fails closed without local fallback when
// the Device is unselectable, revoked, lacks a ready os-host capability for
// the Space, or the Session transport is unavailable.
func (r *DeviceResource) AccessOSServices(
	ctx context.Context,
	req *AccessOSServicesRequest,
) (*AccessOSServicesResponse, error) {
	// Resolve the caller resource context and Space ID binding.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	spaceID, err := r.resolveOSServicesSpaceID(req.GetExpectedSpaceId())
	if err != nil {
		return nil, err
	}

	// Read the current Device state in a short read-only snapshot.
	state, err := r.readDeviceSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !state.IsSelectable() {
		return nil, errors.New("device is not selectable")
	}
	if state.GetRevokedAt().SizeVT() != 0 {
		return nil, errors.New("device is revoked")
	}

	// Require a ready, selectable os-host capability targeting spaceID.
	capability := state.FindSelectableOSHost(spaceID)
	if capability == nil {
		return nil, errors.Errorf("device has no ready os-host capability for space %q", spaceID)
	}
	protocolID, err := OSServicesProtocolID(spaceID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(capability.GetLink().GetProtocolId()) != string(protocolID) {
		return nil, errors.Errorf("os-host capability protocol does not match space %q", spaceID)
	}

	// Open the Space-scoped OS services proxy resource over the viewer's Session transport.
	endpoint, err := NewEndpoint(state, capability)
	if err != nil {
		return nil, err
	}
	resourceID, err := r.openRemoteServices(ctx, resourceCtx, endpoint, AllowedOSServiceIDs())
	if err != nil {
		return nil, err
	}
	return &AccessOSServicesResponse{
		ResourceId:   resourceID,
		CapabilityId: capability.GetId(),
		PeerId:       endpoint.PeerID.String(),
		SpaceId:      spaceID,
		ProtocolId:   string(protocolID),
		Services:     AllowedOSServiceIDs(),
		OsHost:       capability.GetOsHost().CloneVT(),
	}, nil
}

// resolveOSServicesSpaceID validates the Space ID bound to this DeviceResource
// against an optional caller-supplied expectedSpaceID.
func (r *DeviceResource) resolveOSServicesSpaceID(expectedSpaceID string) (string, error) {
	// Enforce exact agreement when both mount Space ID and request Space ID are set.
	want := strings.TrimSpace(expectedSpaceID)
	bound := strings.TrimSpace(r.spaceID)
	if bound != "" && want != "" && bound != want {
		return "", errors.Errorf("expected_space_id %q does not match mounted Space %q", want, bound)
	}
	spaceID := bound
	if spaceID == "" {
		spaceID = want
	}
	if spaceID == "" {
		return "", errors.New("expected_space_id is required when Device resource has no bound Space ID")
	}
	if _, err := OSServicesProtocolID(spaceID); err != nil {
		return "", err
	}
	return spaceID, nil
}

// readDeviceSnapshot loads the Device block at r.objKey and releases the World
// object handle before returning.
func (r *DeviceResource) readDeviceSnapshot(ctx context.Context) (*Device, error) {
	// Acquire a read-only WorldState view for the Device lookup.
	stateWS, err := r.readOnlyWorldState()
	if err != nil {
		return nil, err
	}
	objState, found, err := stateWS.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found || objState == nil {
		return nil, world.ErrObjectNotFound
	}
	return readDeviceObject(ctx, objState)
}
