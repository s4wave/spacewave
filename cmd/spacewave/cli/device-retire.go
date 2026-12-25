//go:build !js

package spacewave_cli

import (
	"context"
	"os"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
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
	key := c.Args().First()
	if !a.purge {
		return a.retire(c, key)
	}

	// Delete the record of an already-retired Device from the Space World.
	uri := fsURI{sessionIdx: sessionIndex32(a.sessionIdx), spaceID: a.spaceID, objectKey: key}
	mount, err := mountObjectChain(c, a.statePath, uri, nil)
	if err != nil {
		return err
	}
	defer mount.release()
	return purgeRevokedDeviceInWorld(c.Context, mount.Engine, mount.ObjectKey)
}

// retire asks the Session to remove the Device's access and mark it retired.
func (a *deviceRetireArgs) retire(c *cli.Context, key string) error {
	ctx := c.Context
	return withDaemonSession(ctx, c, a.statePath, a.sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve the Space and retire the Device in it.
		spaceID, err := client.resolveSpaceID(ctx, sess, a.spaceID)
		if err != nil {
			return err
		}
		if _, err := sess.RetireDevice(ctx, &s4wave_session.RetireDeviceRequest{
			ResourceId:      spaceID,
			DeviceObjectKey: key,
		}); err != nil {
			return errors.Wrap(err, "retire Device")
		}

		// Report the retired Device.
		_, err = os.Stdout.WriteString("device retired (" + key + ")\n")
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
