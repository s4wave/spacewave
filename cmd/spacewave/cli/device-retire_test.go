//go:build !js

package spacewave_cli

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestDeviceRetireAndPurge verifies that retiring marks a Device Revoked while
// preserving history, and that Purge refuses active Devices but deletes
// revoked ones.
func TestDeviceRetireAndPurge(t *testing.T) {
	// Start an in-memory World testbed.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)

	// Seed one active Device object in the Space World.
	const key = "devices/forge"
	err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_device.Device{
				PeerId:     "peer-forge",
				Label:      "Forge",
				SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
				Capabilities: []*s4wave_device.DeviceCapability{{
					Id:   "shell",
					Kind: s4wave_device.DeviceCapabilityKindRemoteShell,
				}},
			}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, key, s4wave_device.DeviceTypeID)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Purge refuses an active Device before Retire.
	if err := purgeRevokedDeviceInWorld(ctx, tb.Engine, key); err == nil {
		t.Fatal("expected purgeRevokedDeviceInWorld to refuse active Device")
	}

	// Retire marks the Device revoked, clears capabilities, and keeps the object.
	now := time.Unix(1_700_000_000, 0)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := s4wave_device.NewRetireDeviceOp(key, now).ApplyWorldOp(ctx, nil, ws, "")
		return err
	}); err != nil {
		t.Fatalf("retire Device: %v", err)
	}
	var retired *s4wave_device.Device
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		retired, err = world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if retired.GetSetupState() != s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
		t.Fatalf("setup state = %v, want REVOKED", retired.GetSetupState())
	}
	if len(retired.GetCapabilities()) != 0 {
		t.Fatalf("capabilities = %d, want 0 after retire", len(retired.GetCapabilities()))
	}
	if retired.GetRevokedAt() == nil {
		t.Fatal("expected RevokedAt to be set")
	}

	// Secondary Purge deletes the revoked Device object.
	if err := purgeRevokedDeviceInWorld(ctx, tb.Engine, key); err != nil {
		t.Fatalf("purgeRevokedDeviceInWorld() error = %v", err)
	}
	var exists bool
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		exists, err = ws.HasObject(ctx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("expected Device object to be deleted after Purge")
	}
}
