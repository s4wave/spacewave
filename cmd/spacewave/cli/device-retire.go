//go:build !js

package spacewave_cli

import (
	"context"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// deviceRetireArgs selects the Space and Device to retire or purge.
type deviceRetireArgs struct {
	// statePath is the daemon state directory.
	statePath string
	// sessionIdx is the mounted session holding the Device's Space.
	sessionIdx uint
	// spaceID selects the Space, or defaults to the only Space.
	spaceID string
	// purge deletes an already-revoked Device World object.
	purge bool
}

// newDeviceRetireCommand builds the device retire subcommand.
func newDeviceRetireCommand() *cli.Command {
	args := &deviceRetireArgs{}
	return &cli.Command{
		Name:      "retire",
		Usage:     "retire a Device (keeps Revoked history) or --purge an already-revoked Device",
		ArgsUsage: "<device-object-key>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// BuildFlags returns flags for retiring or purging a Device.
func (a *deviceRetireArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.BoolFlag{
			Name:        "purge",
			Usage:       "delete an already-revoked Device object from the Space",
			Destination: &a.purge,
		},
	)
}

// Run retires a Device or purges an already-revoked Device in the Space World.
func (a *deviceRetireArgs) Run(c *cli.Context) error {
	// Require a single target Device object key.
	if c.NArg() != 1 {
		return errors.New("device retire requires <device-object-key>")
	}
	uri := fsURI{sessionIdx: sessionIndex32(a.sessionIdx), spaceID: a.spaceID, objectKey: c.Args().First()}
	mount, err := mountObjectChain(c, a.statePath, uri, nil)
	if err != nil {
		return err
	}
	defer mount.release()

	// Apply either secondary Purge or default Retire in the Space World.
	if a.purge {
		return purgeRevokedDeviceInWorld(c.Context, mount.Engine, mount.ObjectKey)
	}
	return retireDeviceInWorld(c.Context, mount.Engine, mount.ObjectKey, time.Now())
}

// retireDeviceInWorld marks a Device as revoked while preserving its World
// object for terminal, checkout-root, and Evidence history.
func retireDeviceInWorld(ctx context.Context, engine world.Engine, key string, now time.Time) error {
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Verify the target is a Device object and read its current body.
		if err := world_types.CheckObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
			return err
		}
		device, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		if err != nil {
			return err
		}

		// Record revocation, clear advertised capabilities, and retain the object.
		ts := timestamppb.New(now)
		updated := device.CloneVT()
		updated.SetupState = s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED
		if updated.RevokedAt == nil {
			updated.RevokedAt = ts.CloneVT()
		}
		updated.Capabilities = nil
		updated.LastStatus = &s4wave_device.DeviceStatus{
			Liveness:   s4wave_device.DeviceLiveness_DEVICE_LIVENESS_OFFLINE,
			Message:    "device retired",
			ObservedAt: ts.CloneVT(),
		}
		updated.UpdatedAt = ts

		// Commit the updated Device block back to the Space World.
		_, _, err = world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(updated, true)
			return nil
		})
		return err
	})
}

// purgeRevokedDeviceInWorld deletes an already-revoked Device object. Active
// Devices must be retired first so revocation is never skipped.
func purgeRevokedDeviceInWorld(ctx context.Context, engine world.Engine, key string) error {
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Verify the target is a revoked Device before deleting it.
		if err := world_types.CheckObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
			return err
		}
		device, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		if err != nil {
			return err
		}
		if device.GetSetupState() != s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
			return errors.New("retire the Device before purging it")
		}

		// Delete the revoked Device object from the Space World.
		_, err = ws.DeleteObject(ctx, key)
		return err
	})
}
