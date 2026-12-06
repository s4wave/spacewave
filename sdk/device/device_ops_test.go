package s4wave_device

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// TestRetireDeviceOp verifies that RetireDeviceOp marks a Device revoked,
// clears capabilities, and keeps the World object for history.
func TestRetireDeviceOp(t *testing.T) {
	// Start an in-memory World testbed and seed one active Device.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	const key = "devices/lab"
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(&Device{
				PeerId:     "peer-lab",
				Label:      "Lab Box",
				SetupState: DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
				Capabilities: []*DeviceCapability{{
					Id:   "shell",
					Kind: DeviceCapabilityKindRemoteShell,
				}},
			}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, key, DeviceTypeID)
	}); err != nil {
		t.Fatal(err)
	}

	// Apply RetireDeviceOp and verify the retained Revoked Device state.
	now := time.Unix(1_700_000_000, 0)
	op := NewRetireDeviceOp(key, now)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), ws, "")
		return err
	}); err != nil {
		t.Fatalf("ApplyWorldOp() error = %v", err)
	}
	var retired *Device
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		retired, err = world.LookupObjectBody[Device](ctx, ws, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if retired.GetSetupState() != DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
		t.Fatalf("setup state = %v, want REVOKED", retired.GetSetupState())
	}
	if len(retired.GetCapabilities()) != 0 {
		t.Fatalf("capabilities = %d, want 0", len(retired.GetCapabilities()))
	}
	if retired.GetRevokedAt() == nil {
		t.Fatal("expected RevokedAt to be set")
	}
}
