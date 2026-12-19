package os_build_service

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ApprovedDevice captures the verified Space Device and Forge Worker metadata
// authorized to execute Bubblewrap-isolated OS build Tasks.
type ApprovedDevice struct {
	// DeviceKey is the validated parent Space World object key for the Device.
	DeviceKey string
	// DevicePeerID is the Device's authenticated peer ID.
	DevicePeerID string
	// WorkerKey is the Forge Worker object key advertised by the Device.
	WorkerKey string
	// Backends lists the approved sandbox backends advertised by the Device.
	Backends []string
	// MilliCPU is the declared CPU capacity in milli-cores.
	MilliCPU uint64
	// MemoryBytes is the declared memory capacity in bytes.
	MemoryBytes uint64
}

// ValidateWorldObjectKey checks that raw is a clean Space World object key and
// never a host filesystem path, URI, home shortcut, Windows drive, or dot
// traversal sequence.
func ValidateWorldObjectKey(raw string) (string, error) {
	// Reject empty keys, NUL bytes, backslashes, leading host prefixes, and URIs.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.Wrap(ErrHostPathDenied, "empty world object key")
	}
	if strings.ContainsRune(trimmed, '\x00') || strings.ContainsRune(trimmed, '\\') {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~") || strings.HasPrefix(trimmed, ".") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.Contains(trimmed, "://") || strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}
	if strings.HasSuffix(trimmed, "/") {
		return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
	}

	// Ensure every slash-separated path segment is non-empty and free of dot traversal.
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.Wrapf(ErrHostPathDenied, "%q", trimmed)
		}
	}
	return trimmed, nil
}

// ValidateApprovedDevice looks up deviceKey in parentWS, enforces Device setup
// readiness, non-revocation, selectable forge-worker capability, policy
// approval, Bubblewrap backend support, local DevicePolicy sandbox consent,
// and self-peer binding when expectedHostPeerID is non-empty.
func ValidateApprovedDevice(
	ctx context.Context,
	parentWS world.WorldState,
	deviceKey string,
	consent forge_sandbox.PolicyConsent,
	parentSpaceID string,
	expectedHostPeerID string,
) (*ApprovedDevice, error) {
	// Validate the Device object key before touching the Space World.
	if parentWS == nil {
		return nil, errors.Wrap(ErrDeviceNotApproved, "parent world state is required")
	}
	cleanKey, err := ValidateWorldObjectKey(deviceKey)
	if err != nil {
		return nil, err
	}

	// Look up the Device World object and release its handle after reading.
	obj, exists, err := parentWS.GetObject(ctx, cleanKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup device %q", cleanKey)
	}
	if !exists || obj == nil {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "unknown device %q", cleanKey)
	}
	var dev *s4wave_device.Device
	_, _, readErr := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		dev, uerr = s4wave_device.UnmarshalDevice(ctx, bcs)
		return uerr
	})
	if readErr != nil {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "read device %q: %v", cleanKey, readErr)
	}

	// Enforce active Device session readiness and reject retired or revoked Devices.
	if dev == nil || !dev.IsSelectable() {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q is not session-ready", cleanKey)
	}
	if dev.GetRevokedAt().SizeVT() != 0 {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q is revoked", cleanKey)
	}
	devPeerID := strings.TrimSpace(dev.GetPeerId())
	if hostPeer := strings.TrimSpace(expectedHostPeerID); hostPeer != "" && devPeerID != hostPeer {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q peer %q does not match executing host peer %q", cleanKey, devPeerID, hostPeer)
	}

	// Find a selectable, policy-approved forge-worker capability supporting bwrap.
	workerCap := selectApprovedBwrapWorker(dev)
	if workerCap == nil {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q has no approved bwrap forge-worker capability", cleanKey)
	}
	decl := workerCap.GetWorkerDeclaration()
	workerKey := strings.TrimSpace(decl.GetWorkerObjectKey())
	if workerKey == "" {
		workerKey = strings.TrimSpace(workerCap.GetLink().GetObjectKey())
	}
	if workerKey == "" {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q forge-worker capability has no worker object key", cleanKey)
	}
	if _, err := ValidateWorldObjectKey(workerKey); err != nil {
		return nil, errors.Wrapf(ErrDeviceNotApproved, "device %q invalid worker key: %v", cleanKey, err)
	}

	// Enforce local DevicePolicy consent for Bubblewrap execution when configured.
	if consent != nil {
		probeSpec := &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		}
		if err := consent.CheckConsent(ctx, parentSpaceID, forge_sandbox.BackendBwrap, probeSpec); err != nil {
			return nil, errors.Wrapf(ErrAccessDenied, "device policy denied bwrap for space %q: %v", parentSpaceID, err)
		}
	}

	return &ApprovedDevice{
		DeviceKey:    cleanKey,
		DevicePeerID: devPeerID,
		WorkerKey:    workerKey,
		Backends:     slices.Clone(decl.GetBackends()),
		MilliCPU:     decl.GetMilliCpu(),
		MemoryBytes:  decl.GetMemoryBytes(),
	}, nil
}

// selectApprovedBwrapWorker returns the first selectable, policy-approved
// forge-worker capability on dev declaring BackendBwrap support.
func selectApprovedBwrapWorker(dev *s4wave_device.Device) *s4wave_device.DeviceCapability {
	for _, cap := range dev.GetCapabilities() {
		if cap == nil || strings.TrimSpace(cap.GetKind()) != s4wave_device.DeviceCapabilityKindForgeWorker {
			continue
		}
		if !s4wave_device.DeviceCapabilityIsSelectable(cap) {
			continue
		}
		pol := cap.GetPolicy()
		if pol.GetLocalState() == s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_DISABLED ||
			pol.GetGrantState() == s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_BLOCKED {
			continue
		}
		decl := cap.GetWorkerDeclaration()
		if !slices.Contains(decl.GetBackends(), forge_sandbox.BackendBwrap) {
			continue
		}
		return cap
	}
	return nil
}

// isASCIIAlpha reports whether b is an ASCII letter.
func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
