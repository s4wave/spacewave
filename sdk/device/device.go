package s4wave_device

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/protocol"
)

const (
	// DeviceCapabilityKindCamera identifies a camera track served by a Device.
	DeviceCapabilityKindCamera = "camera"
	// DeviceCapabilityKindDisplay identifies a display track with input.
	DeviceCapabilityKindDisplay = "display"
	// DeviceCapabilityKindFilesystem identifies filesystem access exposed by a Device.
	DeviceCapabilityKindFilesystem = "filesystem"
	// DeviceCapabilityKindForgeWorker identifies Forge Worker execution exposed by a Device.
	DeviceCapabilityKindForgeWorker = "forge-worker"
	// DeviceCapabilityKindFlowgraphNode identifies a Flowgraph node placed on a Device.
	DeviceCapabilityKindFlowgraphNode = "flowgraph-node"
	// DeviceCapabilityKindOSHost identifies a Space-scoped Linux OS services host.
	DeviceCapabilityKindOSHost = "os-host"
	// DeviceCapabilityKindPaper identifies the printers and scanners a Device
	// can reach.
	DeviceCapabilityKindPaper = "paper"
	// DeviceCapabilityKindPoseTrack identifies a pose track served by a Device,
	// which moves the SpatialFrames whose LivePose names its node.
	DeviceCapabilityKindPoseTrack = "pose-track"
	// DeviceCapabilityKindRemoteShell identifies the remote shell a Device serves.
	DeviceCapabilityKindRemoteShell = "remote-shell"
	// DeviceCapabilityKindSshClient identifies the delegated SSH client a Device serves.
	DeviceCapabilityKindSshClient = "ssh-client"
	// DeviceCapabilityKindSystem identifies the operating system image a Device
	// runs, which its os/system node moves between releases.
	DeviceCapabilityKindSystem = "system"
	// OSServicesProtocolPrefix is the Bifrost protocol prefix for Space-scoped
	// remote OS service RPCs.
	OSServicesProtocolPrefix = "spacewave/os-services/1/"
	// OSWorkspaceAuthoringServiceID is the StarPC service ID for WorkspaceAuthoringService.
	OSWorkspaceAuthoringServiceID = "os.workspace.WorkspaceAuthoringService"
	// OSSourcesServiceID is the StarPC service ID for OSSourcesService.
	OSSourcesServiceID = "os.sources.service.OSSourcesService"
	// OSBuildServiceID is the StarPC service ID for OSBuildService.
	OSBuildServiceID = "os.build.service.OSBuildService"
)

// NewDeviceBlock constructs a new Device block.
func NewDeviceBlock() block.Block {
	return &Device{}
}

// UnmarshalDevice unmarshals a Device from a cursor.
func UnmarshalDevice(ctx context.Context, bcs *block.Cursor) (*Device, error) {
	return block.UnmarshalBlock[Device](ctx, bcs)
}

// Validate checks the Device block cursorily.
func (d *Device) Validate() error {
	// Require a peer identity for the Device.
	if strings.TrimSpace(d.GetPeerId()) == "" {
		return errors.New("device peer_id is required")
	}

	// Require a display label for the Device.
	if strings.TrimSpace(d.GetLabel()) == "" {
		return errors.New("device label is required")
	}

	// Validate capability identities, links, and checkout-root access.
	seenCapabilities := make(map[string]struct{}, len(d.GetCapabilities()))
	for _, cap := range d.GetCapabilities() {
		// Ignore absent capability records.
		if cap == nil {
			continue
		}

		// Require a unique identity for each Device capability.
		id := strings.TrimSpace(cap.GetId())
		if id == "" {
			return errors.New("device capability id is required")
		}
		if _, ok := seenCapabilities[id]; ok {
			return errors.Errorf("duplicate device capability id %q", id)
		}
		seenCapabilities[id] = struct{}{}

		// Require the linked object type when the capability identifies an object.
		link := cap.GetLink()
		if link.GetObjectKey() != "" && strings.TrimSpace(link.GetTypeId()) == "" {
			return errors.Errorf("device capability %q link type_id is required with object_key", id)
		}

		// Validate checkout-root metadata against the capability kind and access.
		if checkoutRoot := cap.GetCheckoutRoot(); checkoutRoot.SizeVT() != 0 {
			// Require a filesystem capability with a named checkout root.
			if strings.TrimSpace(cap.GetKind()) != DeviceCapabilityKindFilesystem {
				return errors.Errorf("device capability %q checkout_root requires filesystem kind", id)
			}
			if strings.TrimSpace(checkoutRoot.GetName()) == "" {
				return errors.Errorf("device capability %q checkout_root name is required", id)
			}

			// Require read availability whenever the checkout root supports writes.
			if checkoutRoot.GetWriteAvailable() && !checkoutRoot.GetReadAvailable() {
				return errors.Errorf("device capability %q checkout_root write availability requires read availability", id)
			}

			// Match checkout-root availability to its declared access mode.
			switch checkoutRoot.GetAccess() {
			case DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_ONLY:
				if !checkoutRoot.GetReadAvailable() || checkoutRoot.GetWriteAvailable() {
					return errors.Errorf("device capability %q checkout_root read-only access requires read-only availability", id)
				}
			case DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_WRITE:
				if !checkoutRoot.GetReadAvailable() || !checkoutRoot.GetWriteAvailable() {
					return errors.Errorf("device capability %q checkout_root read-write access requires read-write availability", id)
				}
			default:
				if checkoutRoot.GetReadAvailable() || checkoutRoot.GetWriteAvailable() {
					return errors.Errorf("device capability %q checkout_root access is required when availability is set", id)
				}
			}
		}

		// Validate os-host metadata against the capability kind and protocol prefix.
		if osHost := cap.GetOsHost(); osHost.SizeVT() != 0 {
			if strings.TrimSpace(cap.GetKind()) != DeviceCapabilityKindOSHost {
				return errors.Errorf("device capability %q os_host requires os-host kind", id)
			}
			spaceID := strings.TrimSpace(osHost.GetSpaceId())
			if spaceID == "" {
				return errors.Errorf("device capability %q os_host space_id is required", id)
			}
			if protoID := strings.TrimSpace(link.GetProtocolId()); protoID != "" {
				wantProto, perr := OSServicesProtocolID(spaceID)
				if perr != nil || protoID != string(wantProto) {
					return errors.Errorf("device capability %q os_host protocol_id %q does not match space %q", id, protoID, spaceID)
				}
			}
		}
	}

	return nil
}

// NativePlatformID returns the Bldr platform ID of the Device's daemon, such as
// desktop/linux/amd64. It returns an empty string if the Device reports no
// platform.
func (d *Device) NativePlatformID() string {
	platform := d.GetPlatform()
	if platform.GetOs() == "" || platform.GetArch() == "" {
		return ""
	}
	return "desktop/" + platform.GetOs() + "/" + platform.GetArch()
}

// IsSelectable reports whether the Device has enough identity and setup state
// for Forge or a workflow builder to present it as an execution or resource
// target.
func (d *Device) IsSelectable() bool {
	if d == nil {
		return false
	}
	return strings.TrimSpace(d.GetPeerId()) != "" &&
		strings.TrimSpace(d.GetLabel()) != "" &&
		d.GetSetupState() == DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY
}

// FindCapabilityByKind returns the first capability matching the requested kind.
func (d *Device) FindCapabilityByKind(kind string) *DeviceCapability {
	if d == nil {
		return nil
	}
	for _, cap := range d.GetCapabilities() {
		if cap == nil {
			continue
		}
		if strings.TrimSpace(cap.GetKind()) == kind {
			return cap
		}
	}
	return nil
}

// DeviceCapabilityIsSelectable reports whether a capability can be selected by
// Forge or a workflow builder without taking over the capability's execution
// state.
func DeviceCapabilityIsSelectable(cap *DeviceCapability) bool {
	if cap == nil {
		return false
	}
	switch cap.GetState() {
	case DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
		DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE:
		return true
	default:
		return false
	}
}

// DeviceCapabilityPolicyAllowsWrite reports whether the projected policy state
// permits a caller-approved write escalation.
func DeviceCapabilityPolicyAllowsWrite(cap *DeviceCapability) bool {
	if cap == nil {
		return false
	}
	policy := cap.GetPolicy()
	return policy.GetLocalState() == DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED &&
		policy.GetGrantState() == DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED
}

// ClaimKey returns the key under which a Device keeps one capability: its kind,
// and for a checkout root its name. Selectors match the capability by this key,
// so two capabilities with the same key cannot both be selected.
func (c *DeviceCapability) ClaimKey() string {
	return c.GetKind() + "/" + c.GetCheckoutRoot().GetName()
}

// HasSelectableCapabilityKind reports whether the Device exposes a selectable
// capability of the requested kind.
func (d *Device) HasSelectableCapabilityKind(kind string) bool {
	if d == nil {
		return false
	}
	for _, cap := range d.GetCapabilities() {
		if cap == nil || strings.TrimSpace(cap.GetKind()) != kind {
			continue
		}
		if DeviceCapabilityIsSelectable(cap) {
			return true
		}
	}
	return false
}

// FindSelectableCheckoutRoot returns a selectable filesystem capability for a
// named checkout root. An empty name selects the first selectable checkout root.
func (d *Device) FindSelectableCheckoutRoot(name string) *DeviceCapability {
	if d == nil {
		return nil
	}
	name = strings.TrimSpace(name)
	for _, cap := range d.GetCapabilities() {
		if cap == nil || strings.TrimSpace(cap.GetKind()) != DeviceCapabilityKindFilesystem {
			continue
		}
		if !DeviceCapabilityIsSelectable(cap) {
			continue
		}
		checkoutRoot := cap.GetCheckoutRoot()
		if checkoutRoot == nil {
			continue
		}
		if name == "" || strings.TrimSpace(checkoutRoot.GetName()) == name {
			return cap
		}
	}
	return nil
}

// DeviceCheckoutRootCanRead reports whether a checkout root may be opened for
// reads through its linked filesystem object.
func DeviceCheckoutRootCanRead(checkoutRoot *DeviceCheckoutRootCapability) bool {
	if checkoutRoot == nil || !checkoutRoot.GetReadAvailable() {
		return false
	}
	switch checkoutRoot.GetAccess() {
	case DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_ONLY,
		DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_WRITE:
		return true
	default:
		return false
	}
}

// DeviceCheckoutRootCanWrite reports whether the checkout root permits writes.
func DeviceCheckoutRootCanWrite(checkoutRoot *DeviceCheckoutRootCapability) bool {
	return checkoutRoot != nil &&
		checkoutRoot.GetAccess() == DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_WRITE &&
		checkoutRoot.GetReadAvailable() &&
		checkoutRoot.GetWriteAvailable()
}

// DeviceCapabilityCanWriteCheckoutRoot reports whether the root and capability policy permit writes.
func DeviceCapabilityCanWriteCheckoutRoot(cap *DeviceCapability) bool {
	return DeviceCheckoutRootCanWrite(cap.GetCheckoutRoot()) &&
		DeviceCapabilityPolicyAllowsWrite(cap)
}

// FindReadableCheckoutRoot returns a selectable root linked to a filesystem.
func (d *Device) FindReadableCheckoutRoot(name string) *DeviceCapability {
	// Require read access and a reference to an openable filesystem.
	cap := d.FindSelectableCheckoutRoot(name)
	if !DeviceCheckoutRootCanRead(cap.GetCheckoutRoot()) || !hasCheckoutRootLink(cap.GetLink()) {
		return nil
	}
	return cap
}

// FindWritableCheckoutRoot returns a selectable root whose policy allows writes.
func (d *Device) FindWritableCheckoutRoot(name string) *DeviceCapability {
	// Require write access and a reference to an openable filesystem.
	cap := d.FindSelectableCheckoutRoot(name)
	if !DeviceCapabilityCanWriteCheckoutRoot(cap) || !hasCheckoutRootLink(cap.GetLink()) {
		return nil
	}
	return cap
}

// hasCheckoutRootLink reports whether link references a Device protocol or a
// World object.
func hasCheckoutRootLink(link *DeviceCapabilityLink) bool {
	return strings.TrimSpace(link.GetProtocolId()) != "" ||
		(strings.TrimSpace(link.GetObjectKey()) != "" && strings.TrimSpace(link.GetTypeId()) != "")
}

// FindSelectableForgeWorker returns a selectable Forge Worker capability linked
// to the Worker object that records execution state, logs, and results.
func (d *Device) FindSelectableForgeWorker() *DeviceCapability {
	if d == nil {
		return nil
	}
	for _, cap := range d.GetCapabilities() {
		if cap == nil || strings.TrimSpace(cap.GetKind()) != DeviceCapabilityKindForgeWorker {
			continue
		}
		if !DeviceCapabilityIsSelectable(cap) {
			continue
		}
		link := cap.GetLink()
		if strings.TrimSpace(link.GetObjectKey()) == "" || strings.TrimSpace(link.GetTypeId()) == "" {
			continue
		}
		return cap
	}
	return nil
}

// OSServicesProtocolID builds the Space-scoped Bifrost protocol ID for remote
// OS service calls targeting spaceID.
func OSServicesProtocolID(spaceID string) (protocol.ID, error) {
	// Reject empty, whitespace, or path-separated Space IDs.
	clean := strings.TrimSpace(spaceID)
	if clean == "" || strings.ContainsAny(clean, "/\\ \t\r\n") {
		return "", errors.Errorf("invalid OS services space id %q", spaceID)
	}
	return protocol.ID(OSServicesProtocolPrefix + clean), nil
}

// IsAllowedOSServiceID reports whether serviceID is one of the three
// whitelisted OS StarPC services exposed over remote OS host routing.
func IsAllowedOSServiceID(serviceID string) bool {
	switch serviceID {
	case OSWorkspaceAuthoringServiceID, OSSourcesServiceID, OSBuildServiceID:
		return true
	default:
		return false
	}
}

// AllowedOSServiceIDs returns a fresh slice of the three whitelisted OS StarPC
// service IDs.
func AllowedOSServiceIDs() []string {
	return []string{
		OSWorkspaceAuthoringServiceID,
		OSSourcesServiceID,
		OSBuildServiceID,
	}
}

// DeviceCapabilityIsSelectableOSHost reports whether cap is a selectable,
// policy-permitted os-host capability ready to serve OS RPCs for spaceID.
// When spaceID is empty, any valid Space-scoped protocol is accepted.
func DeviceCapabilityIsSelectableOSHost(cap *DeviceCapability, spaceID string) bool {
	// Require an available or active os-host capability not blocked by policy.
	if cap == nil || strings.TrimSpace(cap.GetKind()) != DeviceCapabilityKindOSHost {
		return false
	}
	if !DeviceCapabilityIsSelectable(cap) {
		return false
	}
	pol := cap.GetPolicy()
	if pol.GetLocalState() == DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_DISABLED ||
		pol.GetGrantState() == DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_BLOCKED {
		return false
	}

	// Require verified Bubblewrap and all three OS service toolroots to be ready.
	osHost := cap.GetOsHost()
	if osHost == nil || !osHost.GetBwrapAvailable() ||
		!osHost.GetAuthoringReady() || !osHost.GetSourcesReady() || !osHost.GetBuildReady() {
		return false
	}

	// Verify the advertised Space ID and its derived Bifrost OS-services protocol ID.
	capSpaceID := strings.TrimSpace(osHost.GetSpaceId())
	if capSpaceID == "" {
		return false
	}
	wantSpaceID := strings.TrimSpace(spaceID)
	if wantSpaceID != "" && capSpaceID != wantSpaceID {
		return false
	}
	wantProto, err := OSServicesProtocolID(capSpaceID)
	if err != nil {
		return false
	}
	return strings.TrimSpace(cap.GetLink().GetProtocolId()) == string(wantProto)
}

// FindSelectableOSHost returns the first selectable os-host capability on d
// ready to serve OS services for spaceID.
func (d *Device) FindSelectableOSHost(spaceID string) *DeviceCapability {
	// Require a session-ready, non-revoked Device before scanning capabilities.
	if d == nil || !d.IsSelectable() || d.GetRevokedAt().SizeVT() != 0 {
		return nil
	}
	for _, cap := range d.GetCapabilities() {
		if DeviceCapabilityIsSelectableOSHost(cap, spaceID) {
			return cap
		}
	}
	return nil
}

// HasSelectableOSHost reports whether d advertises a selectable, ready os-host
// capability for spaceID.
func (d *Device) HasSelectableOSHost(spaceID string) bool {
	return d.FindSelectableOSHost(spaceID) != nil
}

// FindSelectablePaper returns the Device's running paper capability, or nil.
func (d *Device) FindSelectablePaper() *DeviceCapability {
	index := slices.IndexFunc(d.GetCapabilities(), func(c *DeviceCapability) bool {
		return c.GetKind() == DeviceCapabilityKindPaper && DeviceCapabilityIsSelectable(c)
	})
	if index < 0 || !d.IsSelectable() || d.GetRevokedAt().SizeVT() != 0 {
		return nil
	}
	return d.GetCapabilities()[index]
}

// _ is a type assertion.
var _ block.Block = (*Device)(nil)
