//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// deviceRenameArgs selects a Device and its new display label.
type deviceRenameArgs struct {
	statePath  string
	sessionIdx uint
	spaceID    string
}

// newDeviceRenameCommand builds the device rename subcommand.
func newDeviceRenameCommand() *cli.Command {
	args := &deviceRenameArgs{}
	return &cli.Command{
		Name:      "rename",
		Usage:     "set a Device's display name (example: device rename devices/3f8d... pi4-1)",
		ArgsUsage: "<device> <new-name>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// BuildFlags returns flags for device rename.
func (a *deviceRenameArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
	)
}

// Run updates the Device's display label in the Space World.
func (a *deviceRenameArgs) Run(c *cli.Context) error {
	// Require both the current device selector and the new non-empty name.
	if c.NArg() != 2 {
		return errors.New("device rename requires <device> <new-name>")
	}
	target, newName := c.Args().Get(0), strings.TrimSpace(c.Args().Get(1))
	if newName == "" {
		return errors.New("new device name must be non-empty")
	}

	// Mount the Space World and resolve the target Device.
	ctx := c.Context
	engine, release, _, err := mountSpaceWorldEngine(ctx, c, a.statePath, a.sessionIdx, a.spaceID)
	if err != nil {
		return err
	}
	defer release()
	key, _, err := resolveDeviceInWorld(ctx, engine, target)
	if err != nil {
		return err
	}

	// Persist the updated display label and report the rename.
	if err := renameDeviceInWorld(ctx, engine, key, newName); err != nil {
		return err
	}
	fmt.Printf("Renamed %s -> %s\n", key, newName)
	return nil
}

// renameDeviceInWorld sets Label on the Device at key.
func renameDeviceInWorld(ctx context.Context, engine world.Engine, key, newName string) error {
	// Update the Device label inside a single write transaction.
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Verify the object type and load the current Device state.
		if err := world_types.CheckObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
			return err
		}
		device, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, key)
		if err != nil {
			return err
		}

		// Write the updated Label and UpdatedAt timestamp.
		device.Label = newName
		device.UpdatedAt = timestamppb.New(time.Now())
		_, _, err = world.AccessWorldObject(ctx, ws, key, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(device, true)
			return nil
		})
		return err
	})
}
