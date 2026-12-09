package s4wave_device

import "testing"

func TestDeviceValidatePinsIdentityAndCapabilityIds(t *testing.T) {
	// Construct a Device with distinct filesystem and worker capabilities.
	dev := &Device{
		PeerId: "12D3KooWDevice",
		Label:  "Build Host",
		Capabilities: []*DeviceCapability{
			{Id: "filesystem", Kind: "filesystem", Label: "Files"},
			{Id: "forge-worker", Kind: "forge-worker", Label: "Forge Worker"},
		},
	}

	// Verify the complete Device identity and capabilities pass validation.
	if err := dev.Validate(); err != nil {
		t.Fatalf("valid device failed validation: %v", err)
	}

	// Remove the Device peer identity to exercise required identity validation.
	dev.PeerId = ""

	// Verify Device validation rejects a missing peer identity.
	if err := dev.Validate(); err == nil {
		t.Fatal("expected missing peer_id to fail validation")
	}

	// Restore the Device identity and duplicate its filesystem capability.
	dev.PeerId = "12D3KooWDevice"
	dev.Capabilities = append(dev.Capabilities, &DeviceCapability{Id: "filesystem"})

	// Verify Device validation rejects duplicate capability identities.
	if err := dev.Validate(); err == nil {
		t.Fatal("expected duplicate capability id to fail validation")
	}
}

func TestDeviceValidateCapabilityLinkRequiresType(t *testing.T) {
	err := (&Device{
		PeerId: "peer-device",
		Label:  "Device",
		Capabilities: []*DeviceCapability{{
			Id:   "filesystem",
			Kind: "filesystem",
			Link: &DeviceCapabilityLink{ObjectKey: "files/root"},
		}},
	}).Validate()
	if err == nil {
		t.Fatal("Validate accepted capability object link without type_id")
	}
}

func TestDeviceSelectableLimaWorkflowTarget(t *testing.T) {
	// Construct a ready Device with linked checkout-root and worker capabilities.
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &DeviceStatus{
			Liveness: DeviceLiveness_DEVICE_LIVENESS_ONLINE,
			Message:  "device session ready",
		},
		Capabilities: []*DeviceCapability{
			{
				Id:    "checkout-root-skiffos",
				Kind:  DeviceCapabilityKindFilesystem,
				Label: "SkiffOS checkout",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link: &DeviceCapabilityLink{
					ObjectKey: "unixfs/skiffos-checkout",
					TypeId:    "unixfs/fs-node",
				},
				CheckoutRoot: &DeviceCheckoutRootCapability{
					Name:           "skiffos",
					DisplayPath:    "~/repos/skiffos/skiffos",
					SelectionRef:   "device/lima/filesystem/skiffos",
					Access:         DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_WRITE,
					ReadAvailable:  true,
					WriteAvailable: true,
				},
				Policy: &DeviceCapabilityPolicy{
					LocalPolicyRef: "device/lima/filesystem/skiffos",
					GrantPolicyRef: "space/grants/lima/skiffos",
					LocalState:     DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState:     DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
			},
			{
				Id:    "forge-worker",
				Kind:  DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link: &DeviceCapabilityLink{
					ObjectKey: "forge/workers/lima",
					TypeId:    "forge/worker",
				},
				Policy: &DeviceCapabilityPolicy{
					LocalPolicyRef: "device/lima/forge-worker",
					GrantPolicyRef: "space/grants/lima/forge-worker",
					LocalState:     DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState:     DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
			},
		},
	}

	// Verify the Device is a valid target with selectable filesystem and worker capabilities.
	if err := dev.Validate(); err != nil {
		t.Fatalf("lima workflow target failed validation: %v", err)
	}
	if !dev.IsSelectable() {
		t.Fatal("expected device to be selectable")
	}
	if !dev.HasSelectableCapabilityKind(DeviceCapabilityKindFilesystem) {
		t.Fatal("expected selectable filesystem capability")
	}
	if !dev.HasSelectableCapabilityKind(DeviceCapabilityKindForgeWorker) {
		t.Fatal("expected selectable forge-worker capability")
	}

	// Verify capability selection preserves the worker and checkout-root object links.
	if got := dev.FindSelectableForgeWorker().GetLink().GetObjectKey(); got != "forge/workers/lima" {
		t.Fatalf("expected forge worker object link, got %q", got)
	}
	if got := dev.FindCapabilityByKind(DeviceCapabilityKindFilesystem).GetLink().GetObjectKey(); got != "unixfs/skiffos-checkout" {
		t.Fatalf("expected checkout root object link, got %q", got)
	}
	if got := dev.FindSelectableCheckoutRoot("skiffos").GetCheckoutRoot().GetSelectionRef(); got != "device/lima/filesystem/skiffos" {
		t.Fatalf("expected checkout root selection ref, got %q", got)
	}

	// Select the readable checkout root from the Device.
	readable := dev.FindReadableCheckoutRoot("skiffos")

	// Verify the checkout root exposes a typed filesystem link and approved write access.
	if readable == nil {
		t.Fatal("expected readable checkout root")
	}
	if readable.GetLink().GetTypeId() != "unixfs/fs-node" {
		t.Fatalf("expected unixfs owner link, got %q", readable.GetLink().GetTypeId())
	}
	if !DeviceCheckoutRootCanRead(readable.GetCheckoutRoot()) {
		t.Fatal("expected checkout root to be readable")
	}
	if !DeviceCheckoutRootCanWrite(readable.GetCheckoutRoot()) {
		t.Fatal("expected checkout root to be writable")
	}
	if writable := dev.FindWritableCheckoutRoot("skiffos"); writable == nil {
		t.Fatal("expected checkout root to be write-gateable")
	}
}

func TestDeviceCapabilitySelectionRejectsBlockedStates(t *testing.T) {
	// Construct a ready Device whose filesystem capability is blocked by a grant.
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{{
			Id:     "checkout-root-skiffos",
			Kind:   DeviceCapabilityKindFilesystem,
			Label:  "SkiffOS checkout",
			State:  DeviceCapabilityState_DEVICE_CAPABILITY_STATE_GRANT_BLOCKED,
			Detail: "blocked by Space grant",
			Link: &DeviceCapabilityLink{
				ObjectKey: "unixfs/skiffos-checkout",
				TypeId:    "unixfs/fs-node",
			},
		}},
	}

	// Verify the Device remains selectable while its blocked filesystem cannot be selected or read.
	if !dev.IsSelectable() {
		t.Fatal("expected device identity and setup state to remain selectable")
	}
	if dev.HasSelectableCapabilityKind(DeviceCapabilityKindFilesystem) {
		t.Fatal("grant-blocked capability was selectable")
	}
	if dev.FindSelectableCheckoutRoot("skiffos") != nil {
		t.Fatal("grant-blocked checkout root was selectable")
	}
	if dev.FindReadableCheckoutRoot("skiffos") != nil {
		t.Fatal("grant-blocked checkout root was readable")
	}
}

func TestDeviceValidateCheckoutRootShape(t *testing.T) {
	// Validate a checkout root attached to a remote shell capability.
	err := (&Device{
		PeerId: "peer-device",
		Label:  "Device",
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindRemoteShell,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:          "skiffos",
				ReadAvailable: true,
			},
		}},
	}).Validate()

	// Verify Device validation restricts checkout roots to filesystem capabilities.
	if err == nil {
		t.Fatal("Validate accepted checkout_root on non-filesystem capability")
	}

	// Validate a checkout root offering writes without reads.
	err = (&Device{
		PeerId: "peer-device",
		Label:  "Device",
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:           "skiffos",
				WriteAvailable: true,
			},
		}},
	}).Validate()

	// Verify Device validation requires reads when checkout-root writes are available.
	if err == nil {
		t.Fatal("Validate accepted checkout_root write availability without read availability")
	}

	// Validate a readable checkout root without a declared access mode.
	err = (&Device{
		PeerId: "peer-device",
		Label:  "Device",
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:          "skiffos",
				ReadAvailable: true,
			},
		}},
	}).Validate()

	// Verify Device validation requires an access mode for available checkout roots.
	if err == nil {
		t.Fatal("Validate accepted checkout_root availability without access mode")
	}

	// Validate a read-only checkout root that also advertises writes.
	err = (&Device{
		PeerId: "peer-device",
		Label:  "Device",
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:           "skiffos",
				Access:         DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_ONLY,
				ReadAvailable:  true,
				WriteAvailable: true,
			},
		}},
	}).Validate()

	// Verify Device validation rejects writes through read-only checkout-root access.
	if err == nil {
		t.Fatal("Validate accepted read-only checkout_root access with write availability")
	}
}

func TestDeviceCheckoutRootAccessGatesAvailability(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link: &DeviceCapabilityLink{
				ObjectKey: "unixfs/skiffos-checkout",
				TypeId:    "unixfs/fs-node",
			},
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:          "skiffos",
				ReadAvailable: true,
			},
		}},
	}
	if DeviceCheckoutRootCanRead(dev.GetCapabilities()[0].GetCheckoutRoot()) {
		t.Fatal("unknown checkout_root access was readable")
	}
	if dev.FindReadableCheckoutRoot("skiffos") != nil {
		t.Fatal("unknown checkout_root access produced readable owner link")
	}
}

func TestDeviceReadableCheckoutRootRequiresOwnerLink(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:          "skiffos",
				Access:        DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_ONLY,
				ReadAvailable: true,
			},
		}},
	}
	if dev.FindSelectableCheckoutRoot("skiffos") == nil {
		t.Fatal("expected checkout root to remain selectable")
	}
	if dev.FindReadableCheckoutRoot("skiffos") != nil {
		t.Fatal("checkout root without owner link was readable")
	}
}

func TestDeviceCapabilityPolicyRejectsUnavailablePocInputs(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{
			{
				Id:    "checkout-root-skiffos",
				Kind:  DeviceCapabilityKindFilesystem,
				Label: "SkiffOS checkout",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DISABLED,
				Link: &DeviceCapabilityLink{
					ObjectKey: "unixfs/skiffos-checkout",
					TypeId:    "unixfs/fs-node",
				},
				CheckoutRoot: &DeviceCheckoutRootCapability{
					Name:          "skiffos",
					Access:        DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_ONLY,
					ReadAvailable: true,
				},
				Policy: &DeviceCapabilityPolicy{
					LocalState: DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_DISABLED,
					GrantState: DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
			},
			{
				Id:    "forge-worker",
				Kind:  DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DECLARED,
				Link: &DeviceCapabilityLink{
					ObjectKey: "forge/workers/lima",
					TypeId:    "forge/worker",
				},
				Policy: &DeviceCapabilityPolicy{
					LocalState: DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_UNKNOWN,
				},
			},
		},
	}
	if dev.FindReadableCheckoutRoot("skiffos") != nil {
		t.Fatal("disabled checkout root was readable")
	}
	if dev.FindWritableCheckoutRoot("skiffos") != nil {
		t.Fatal("disabled checkout root was writable")
	}
	if dev.FindSelectableForgeWorker() != nil {
		t.Fatal("declared forge worker was selectable")
	}
}

func TestDeviceWritableCheckoutRootRequiresAllowedPolicy(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{{
			Id:    "checkout-root-skiffos",
			Kind:  DeviceCapabilityKindFilesystem,
			Label: "SkiffOS checkout",
			State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link: &DeviceCapabilityLink{
				ObjectKey: "unixfs/skiffos-checkout",
				TypeId:    "unixfs/fs-node",
			},
			CheckoutRoot: &DeviceCheckoutRootCapability{
				Name:           "skiffos",
				Access:         DeviceCheckoutRootAccess_DEVICE_CHECKOUT_ROOT_ACCESS_READ_WRITE,
				ReadAvailable:  true,
				WriteAvailable: true,
			},
			Policy: &DeviceCapabilityPolicy{
				LocalState: DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
				GrantState: DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_BLOCKED,
			},
		}},
	}
	if dev.FindReadableCheckoutRoot("skiffos") == nil {
		t.Fatal("expected blocked write policy to keep checkout root readable")
	}
	if dev.FindWritableCheckoutRoot("skiffos") != nil {
		t.Fatal("grant-blocked checkout root was writable")
	}
}

func TestDeviceCapabilitySelectionSkipsBlockedSameKind(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{
			{
				Id:    "checkout-root-blocked",
				Kind:  DeviceCapabilityKindFilesystem,
				Label: "Blocked checkout",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DISABLED,
			},
			{
				Id:    "checkout-root-skiffos",
				Kind:  DeviceCapabilityKindFilesystem,
				Label: "SkiffOS checkout",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			},
		},
	}
	if !dev.HasSelectableCapabilityKind(DeviceCapabilityKindFilesystem) {
		t.Fatal("expected later selectable filesystem capability")
	}
}

func TestDeviceForgeWorkerSelectionSkipsBlockedSameKind(t *testing.T) {
	dev := &Device{
		PeerId:     "12D3KooWLima",
		Label:      "lima",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*DeviceCapability{
			{
				Id:    "forge-worker-blocked",
				Kind:  DeviceCapabilityKindForgeWorker,
				Label: "Blocked Forge Worker",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DISABLED,
				Link: &DeviceCapabilityLink{
					ObjectKey: "forge/workers/blocked",
					TypeId:    "forge/worker",
				},
			},
			{
				Id:    "forge-worker",
				Kind:  DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link: &DeviceCapabilityLink{
					ObjectKey: "forge/workers/lima",
					TypeId:    "forge/worker",
				},
			},
		},
	}
	if got := dev.FindSelectableForgeWorker().GetLink().GetObjectKey(); got != "forge/workers/lima" {
		t.Fatalf("expected later selectable forge worker link, got %q", got)
	}
}

// TestDeviceFillEligibleAndBackpressure verifies generic Device readiness
// gating across fill opt-in, zero-cap fallback, queue cap, interactive lock,
// nil safety, and proto3 nil-vs-empty equality.
func TestDeviceFillEligibleAndBackpressure(t *testing.T) {
	// Nil receiver, nil status, and non-selectable Devices fail closed.
	var nilDev *Device
	if ok, _ := nilDev.FillEligible(); ok {
		t.Fatal("nil Device reported fill eligible")
	}
	if !SameFillReadiness(nil, &DeviceFillReadiness{}) {
		t.Fatal("nil and empty DeviceFillReadiness must compare equal under proto3")
	}
	if !(&DeviceFillReadiness{}).IsEmpty() || (&DeviceFillReadiness{FillEnabled: true}).IsEmpty() {
		t.Fatal("DeviceFillReadiness.IsEmpty() reported wrong result")
	}

	// Raw zero MaxFillQueueDepth falls back to DefaultMaxFillQueueDepth (2).
	rawZeroCapOK := &Device{
		PeerId:     "12D3KooWRawOK",
		Label:      "worker-raw-ok",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &DeviceStatus{FillReadiness: &DeviceFillReadiness{FillEnabled: true, ActiveWorkerQueueDepth: 1}},
	}
	rawZeroCapFull := &Device{
		PeerId:     "12D3KooWRawFull",
		Label:      "worker-raw-full",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &DeviceStatus{FillReadiness: &DeviceFillReadiness{FillEnabled: true, ActiveWorkerQueueDepth: 2}},
	}
	interactive := &Device{
		PeerId:     "12D3KooWInteractive",
		Label:      "laptop-a",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &DeviceStatus{FillReadiness: FillReadinessFromPolicy(true, 2, 0, true)},
	}
	disabled := &Device{
		PeerId:     "12D3KooWDisabled",
		Label:      "desktop-a",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &DeviceStatus{FillReadiness: FillReadinessFromPolicy(false, 2, 0, false)},
	}
	notReady := &Device{
		PeerId:     "12D3KooWRevoked",
		Label:      "revoked-a",
		SetupState: DeviceSetupState_DEVICE_SETUP_STATE_REVOKED,
	}

	// Only the opted-in, non-interactive Device below its queue cap is eligible; nil entries skip safely.
	eligible, blocked := EvaluateFillBackpressure([]*Device{nil, rawZeroCapOK, rawZeroCapFull, interactive, disabled, notReady})
	if len(eligible) != 1 || eligible[0].GetPeerId() != rawZeroCapOK.GetPeerId() {
		t.Fatalf("eligible = %+v, want only %s", eligible, rawZeroCapOK.GetPeerId())
	}
	if len(blocked) != 4 || blocked[rawZeroCapFull.GetPeerId()] == "" || blocked[interactive.GetPeerId()] == "" ||
		blocked[disabled.GetPeerId()] == "" || blocked[notReady.GetPeerId()] == "" {
		t.Fatalf("blocked = %+v, want reasons for queued, interactive, disabled, and revoked", blocked)
	}
}
