//go:build !js

package spacewave_cli

import (
	"context"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// osHostConnection holds a verified remote OS Host binding and its typed service clients.
type osHostConnection struct {
	// mount is the mounted Device object chain in the selected Space.
	mount *objectMount
	// spaceID is the verified Space ID bound to the remote OS Host.
	spaceID string
	// deviceKey is the resolved World object key of the selected Device.
	deviceKey string
	// device is the Device snapshot verified at connection time.
	device *s4wave_device.Device
	// accessResp is the AccessOSServices response returned by the Device resource.
	accessResp *s4wave_device.AccessOSServicesResponse
	// osClient is the child resource StarPC client forwarding only the whitelisted OS services.
	osClient srpc.Client
	// releaseOS releases the child OS services resource reference.
	releaseOS func()
	// build is the typed OSBuildService client bound to the remote OS Host.
	build os_build_service.SRPCOSBuildServiceClient
	// authoring is the typed WorkspaceAuthoringService client bound to the remote OS Host.
	authoring os_workspace.SRPCWorkspaceAuthoringServiceClient
	// sources is the typed OSSourcesService client bound to the remote OS Host.
	sources os_sources_service.SRPCOSSourcesServiceClient
}

// release unwinds the child OS services resource and the underlying Device mount.
func (h *osHostConnection) release() {
	// Release the child OS services resource before unwinding the parent Device mount.
	if h == nil {
		return
	}
	if h.releaseOS != nil {
		h.releaseOS()
		h.releaseOS = nil
	}
	if h.mount != nil {
		h.mount.release()
		h.mount = nil
	}
}

// validateOSOutputFormat validates the CLI --output flag value.
func validateOSOutputFormat(format string) (string, error) {
	// Normalize and accept only text, json, or yaml output formats.
	clean := strings.ToLower(strings.TrimSpace(format))
	if clean == "" {
		return "text", nil
	}
	switch clean {
	case "text", "json", "yaml":
		return clean, nil
	default:
		return "", errors.Errorf("unsupported --output format %q (expected text, json, or yaml)", format)
	}
}

// validateOSHostDevice checks that dev is selectable, non-revoked, and exposes
// a ready os-host capability bound to spaceID. It never falls back locally.
func validateOSHostDevice(dev *s4wave_device.Device, deviceKey, spaceID string) (*s4wave_device.DeviceCapability, error) {
	// Require a populated Device and Space ID before inspecting capabilities.
	if dev == nil {
		return nil, errors.Errorf("device %q state is empty", deviceKey)
	}
	cleanSpace := strings.TrimSpace(spaceID)
	if cleanSpace == "" {
		return nil, errors.New("space ID is required to validate OS Host capability")
	}
	if dev.GetRevokedAt().SizeVT() != 0 {
		return nil, errors.Errorf("device %q is revoked and cannot serve OS services", deviceKey)
	}
	if !dev.IsSelectable() {
		return nil, errors.Errorf("device %q is not selectable (setup state %s)", deviceKey, dev.GetSetupState().String())
	}

	// Fast path: accept when the SDK helper confirms a ready os-host capability for spaceID.
	if cap := dev.FindSelectableOSHost(cleanSpace); cap != nil {
		return cap, nil
	}

	// Diagnose the first matching os-host capability so operators see the exact blocker.
	return nil, errors.New(diagnoseMissingOSHost(dev, deviceKey, cleanSpace))
}

// diagnoseMissingOSHost explains why dev cannot serve OS services for spaceID.
func diagnoseMissingOSHost(dev *s4wave_device.Device, deviceKey, spaceID string) string {
	// Inspect any advertised os-host capability for policy, Space, or readiness blockers.
	var foundAny bool
	var reasons []string
	for _, cap := range dev.GetCapabilities() {
		if strings.TrimSpace(cap.GetKind()) != s4wave_device.DeviceCapabilityKindOSHost {
			continue
		}
		foundAny = true
		osHost := cap.GetOsHost()
		capSpace := strings.TrimSpace(osHost.GetSpaceId())
		if capSpace != "" && capSpace != spaceID {
			reasons = append(reasons, "capability "+cap.GetId()+" targets Space "+capSpace+" instead of "+spaceID)
			continue
		}
		if detail := strings.TrimSpace(osHost.GetReadinessDetail()); detail != "" {
			reasons = append(reasons, detail)
		}
		if !s4wave_device.DeviceCapabilityIsSelectable(cap) {
			reasons = append(reasons, "capability state is "+cap.GetState().String())
		}
		pol := cap.GetPolicy()
		if pol.GetLocalState() == s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_DISABLED {
			reasons = append(reasons, "local policy is disabled")
		}
		if pol.GetGrantState() == s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_BLOCKED {
			reasons = append(reasons, "policy grant is blocked")
		}
		if osHost == nil {
			reasons = append(reasons, "missing os_host readiness metadata")
			continue
		}
		if !osHost.GetBwrapAvailable() {
			reasons = append(reasons, "Bubblewrap is unavailable")
		}
		if !osHost.GetAuthoringReady() {
			reasons = append(reasons, "authoring toolroot is not ready")
		}
		if !osHost.GetSourcesReady() {
			reasons = append(reasons, "sources toolroot is not ready")
		}
		if !osHost.GetBuildReady() {
			reasons = append(reasons, "build toolroot is not ready")
		}
	}

	// Return a clear fail-closed message naming the Device and Space.
	if !foundAny {
		return "device " + deviceKey + " has no os-host capability for Space " + spaceID + " (no local fallback)"
	}
	if len(reasons) == 0 {
		return "device " + deviceKey + " os-host capability is not selectable for Space " + spaceID + " (no local fallback)"
	}
	return "device " + deviceKey + " is not a ready OS Host for Space " + spaceID + ": " + strings.Join(reasons, "; ")
}

// connectOSHost resolves the explicit remote Device in the selected Space,
// validates its os-host capability, and opens the whitelisted OS services child resource.
func connectOSHost(c *cli.Context, args *osCommonArgs) (*osHostConnection, error) {
	// Require an explicit --device flag or SPACEWAVE_OS_DEVICE; never fall back locally.
	deviceQuery := strings.TrimSpace(args.deviceQuery)
	if deviceQuery == "" {
		return nil, errors.New("--device is required (explicit remote Linux OS Host; no silent local fallback)")
	}

	// Mount the Space and resolve the Device object's typed Resource.
	uri := fsURI{sessionIdx: sessionIndex32(args.sessionIdx), spaceID: args.spaceID}
	mount, err := mountObjectChain(c, args.statePath, uri, func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
		key, _, err := resolveDeviceInWorld(ctx, engine, deviceQuery)
		return key, err
	})
	if err != nil {
		return nil, errors.Wrap(err, "mount remote OS Host Device")
	}

	// Read and validate the Device object against the mounted Space.
	dev, err := readDeviceFromEngine(c.Context, mount.Engine, mount.ObjectKey)
	if err != nil {
		mount.release()
		return nil, errors.Wrap(err, "read selected Device")
	}
	if _, err := validateOSHostDevice(dev, mount.ObjectKey, mount.SpaceID); err != nil {
		mount.release()
		return nil, err
	}

	// Open the Space-scoped OS services proxy resource on the remote Device.
	devSvc := s4wave_device.NewSRPCDeviceResourceServiceClient(mount.TypedClient)
	accessResp, err := openRemoteOSServicesResource(c.Context, devSvc, mount.SpaceID)
	if err != nil {
		mount.release()
		return nil, err
	}
	osClient, releaseOS, err := mount.client.openResource(accessResp.GetResourceId())
	if err != nil {
		mount.release()
		return nil, errors.Wrap(err, "open remote OS services resource")
	}

	// Reject a Device replaced between the World read and child acquisition.
	protocol, err := s4wave_device.OSServicesProtocolID(mount.SpaceID)
	if err != nil || accessResp.GetProtocolId() != string(protocol) ||
		dev.GetPeerId() == "" || accessResp.GetPeerId() != dev.GetPeerId() ||
		!slices.Equal(accessResp.GetServices(), s4wave_device.AllowedOSServiceIDs()) {
		releaseOS()
		mount.release()
		return nil, errors.New("OS service identity changed while connecting to the selected Device")
	}

	// Construct the typed OS service clients bound to the remote OS Host.
	return &osHostConnection{
		mount:      mount,
		spaceID:    mount.SpaceID,
		deviceKey:  mount.ObjectKey,
		device:     dev,
		accessResp: accessResp,
		osClient:   osClient,
		releaseOS:  releaseOS,
		build:      os_build_service.NewSRPCOSBuildServiceClient(osClient),
		authoring:  os_workspace.NewSRPCWorkspaceAuthoringServiceClient(osClient),
		sources:    os_sources_service.NewSRPCOSSourcesServiceClient(osClient),
	}, nil
}

// openRemoteOSServicesResource calls AccessOSServices and verifies Space and resource IDs.
func openRemoteOSServicesResource(
	ctx context.Context,
	devSvc s4wave_device.SRPCDeviceResourceServiceClient,
	expectedSpaceID string,
) (*s4wave_device.AccessOSServicesResponse, error) {
	// Call AccessOSServices with the expected Space ID so the host verifies the binding.
	resp, err := devSvc.AccessOSServices(ctx, &s4wave_device.AccessOSServicesRequest{
		ExpectedSpaceId: expectedSpaceID,
	})
	if err != nil {
		return nil, errors.Wrap(err, "access remote OS services on Device")
	}
	if resp.GetResourceId() == 0 {
		return nil, errors.New("remote OS Host returned empty resource ID")
	}
	if got := strings.TrimSpace(resp.GetSpaceId()); got != expectedSpaceID {
		return nil, errors.Errorf("remote OS Host bound to Space %q instead of expected Space %q", got, expectedSpaceID)
	}
	return resp, nil
}

// readDeviceFromEngine loads one Device body from a read-only World transaction.
func readDeviceFromEngine(ctx context.Context, engine *sdk_engine.SDKEngine, deviceKey string) (*s4wave_device.Device, error) {
	// Open a short read-only transaction to read the Device record.
	var dev *s4wave_device.Device
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		var lookupErr error
		dev, lookupErr = world.LookupObjectBody[s4wave_device.Device](ctx, ws, deviceKey)
		return lookupErr
	})
	return dev, err
}

// lookupWorkspaceRevision reads the current committed draft_revision for workspaceKey if present.
func lookupWorkspaceRevision(ctx context.Context, engine *sdk_engine.SDKEngine, workspaceKey string) (uint64, bool, error) {
	// Skip lookup when no engine or workspace key is available.
	clean := strings.TrimSpace(workspaceKey)
	if engine == nil || clean == "" {
		return 0, false, nil
	}

	// Read the SkiffOSWorkspace body in a read-only World transaction.
	var rev uint64
	var found bool
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		// Distinguish an absent workspace from a failed read.
		wsObj, err := world.LookupObjectBody[os_workspace.SkiffOSWorkspace](ctx, ws, clean)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return nil
			}
			return err
		}
		rev = wsObj.GetDraftRevision()
		found = true
		return nil
	})
	return rev, found, err
}
