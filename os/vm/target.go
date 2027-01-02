// Package os_vm binds a verified Spacewave OS system root into V86 and WasiVM
// World objects so physical boards, QEMU, V86, and WasiVM boot the same
// content-addressed UnixFS system root.
package os_vm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	os_image "github.com/s4wave/spacewave/os/image"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// TargetSpec describes how a signed Spacewave OS release is bound into V86
// and/or WasiVM targets inside a Space World.
type TargetSpec struct {
	// Authorization is the signed Spacewave OS image authorization to verify.
	Authorization *peer.SignedMsg
	// PinnedSigners lists the peer IDs trusted to authorize system roots.
	PinnedSigners []peer.ID
	// RootfsObjectKey is the World UnixFS object key bound to the verified root.
	RootfsObjectKey string
	// V86ObjectKey creates a VmV86 object pointing at RootfsObjectKey when set.
	V86ObjectKey string
	// V86ImageObjectKey supplies the default V86 BIOS/WASM/kernel image edges.
	V86ImageObjectKey string
	// V86KernelOverrideObjectKey optionally overrides the V86 kernel asset.
	V86KernelOverrideObjectKey string
	// V86Name is the display name for the created VmV86 object.
	V86Name string
	// V86Config holds optional V86 runtime configuration.
	V86Config *s4wave_vm.V86Config
	// WasiVmObjectKey creates a WasiVm object pointing at RootfsObjectKey when set.
	WasiVmObjectKey string
	// WasiVmName is the display name for the created WasiVm object.
	WasiVmName string
	// WasiVmConfig holds optional WasiVM init configuration.
	WasiVmConfig *s4wave_vm.WasiVmConfig
}

// Validate checks that TargetSpec carries an authorization, pinned signers, a
// rootfs key, and at least one VM target.
func (s *TargetSpec) Validate() error {
	// Require authorization material and a destination UnixFS root key.
	if s == nil {
		return errors.New("os/vm: target spec cannot be nil")
	}
	if s.Authorization == nil {
		return errors.New("os/vm: signed authorization is required")
	}
	if len(s.PinnedSigners) == 0 {
		return errors.New("os/vm: at least one pinned signer is required")
	}
	if s.RootfsObjectKey == "" {
		return errors.New("os/vm: rootfs object key is required")
	}

	// Require at least one VM target and the base V86 image when creating V86.
	if s.V86ObjectKey == "" && s.WasiVmObjectKey == "" {
		return errors.New("os/vm: at least one of V86ObjectKey or WasiVmObjectKey is required")
	}
	if s.V86ObjectKey != "" && s.V86ImageObjectKey == "" {
		return errors.New("os/vm: V86ImageObjectKey is required when V86ObjectKey is set")
	}
	return nil
}

// BindVerifiedTargets verifies spec.Authorization against spec.PinnedSigners,
// binds the verified system root at spec.RootfsObjectKey in ws, and creates
// the requested VmV86 and/or WasiVm World objects pointing at that shared root.
// It refuses an existing RootfsObjectKey object that holds any other root.
func BindVerifiedTargets(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
	spec *TargetSpec,
	now time.Time,
) (*bucket.ObjectRef, error) {
	// Validate inputs and verify the signed Spacewave OS release before mutating World state.
	if ws == nil {
		return nil, errors.New("os/vm: world state is required")
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	verifiedRef, _, err := os_image.VerifyImage(spec.Authorization, spec.PinnedSigners)
	if err != nil {
		return nil, err
	}

	// Require an object already at RootfsObjectKey to hold the verified root.
	rootState, exists, err := ws.GetObject(ctx, spec.RootfsObjectKey)
	defer world.ReleaseObjectState(rootState)
	if err != nil {
		return nil, err
	}
	if exists {
		boundRef, _, err := rootState.GetRootRef(ctx)
		if err != nil {
			return nil, err
		}
		if !boundRef.GetRootRef().EqualsRef(verifiedRef.GetRootRef()) {
			return nil, fmt.Errorf("os/vm: object %q does not hold the verified system root", spec.RootfsObjectKey)
		}
	}

	// Bind the verified UnixFS root ref into the World at RootfsObjectKey if absent.
	if !exists {
		objState, err := ws.CreateObject(ctx, spec.RootfsObjectKey, verifiedRef)
		world.ReleaseObjectState(objState)
		if err != nil {
			return nil, err
		}
		if err := world_types.SetObjectType(ctx, ws, spec.RootfsObjectKey, unixfs_block.FSNodeTypeID); err != nil {
			return nil, err
		}
	}

	// Create the V86 target linked via v86/rootfs-override when requested.
	if spec.V86ObjectKey != "" {
		v86Name := spec.V86Name
		if v86Name == "" {
			v86Name = "Spacewave OS (V86)"
		}
		op := s4wave_vm.NewCreateVmV86Op(spec.V86ObjectKey, v86Name, spec.V86ImageObjectKey, now)
		op.Config = spec.V86Config
		op.RootfsOverrideObjectKey = spec.RootfsObjectKey
		op.KernelOverrideObjectKey = spec.V86KernelOverrideObjectKey
		if _, err := op.ApplyWorldOp(ctx, le, ws, sender); err != nil {
			return nil, err
		}
	}

	// Create the WasiVM target linked via wasivm/rootfs when requested.
	if spec.WasiVmObjectKey != "" {
		wasiName := spec.WasiVmName
		if wasiName == "" {
			wasiName = "Spacewave OS (WasiVM)"
		}
		op := s4wave_vm.NewCreateWasiVmOp(spec.WasiVmObjectKey, wasiName, spec.RootfsObjectKey, "", now)
		op.Config = spec.WasiVmConfig
		if _, err := op.ApplyWorldOp(ctx, le, ws, sender); err != nil {
			return nil, err
		}
	}
	return verifiedRef, nil
}
