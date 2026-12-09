package spacewave_cli

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// debugVolumeStampHeldArgs holds the flags for debug volume-stamp-held.
type debugVolumeStampHeldArgs struct {
	// upgrade gates opening an older format store.
	upgrade *FormatUpgrade
}

// BuildFlags returns the flags of debug volume-stamp-held.
func (a *debugVolumeStampHeldArgs) BuildFlags() []cli.Flag {
	return a.upgrade.BuildFlags()
}

// Run runs debug volume-stamp-held on a stopped format 12 Volume.
func (a *debugVolumeStampHeldArgs) Run(c *cli.Context) error {
	// Require one stopped volume path, stamp format 13, and run the owe pass.
	if c.NArg() != 1 {
		return errors.New("pass one stopped volume path")
	}
	path := c.Args().First()
	res, err := a.runStampHeld(c.Context, logrus.NewEntry(logrus.StandardLogger()), path)
	if err != nil {
		return err
	}
	return writeStampHeldReport(c.App.Writer, res)
}

// runStampHeld opens the stopped volume at path, verifies no other process
// holds it open, stamps it to format 13, and runs the owe pass to completion.
func (a *debugVolumeStampHeldArgs) runStampHeld(ctx context.Context, le *logrus.Entry, path string) (res block_gc.OwePassResult, err error) {
	// Open the volume writable, preserving frees=true, and refuse if shared.
	vol, err := openStoppedVolumeMaintenance(ctx, le, path, volumeWritable, a.upgrade.StoreConfig(nil), 0)
	if err != nil {
		return res, err
	}
	defer func() { err = stderrors.Join(err, errors.Wrap(vol.Close(), "close volume")) }()
	if db := volume_s4db.GetDB(vol); db != nil {
		shared, err := db.Shared()
		if err != nil {
			return res, err
		}
		if shared {
			return res, volume_s4db.ErrMigrateShared
		}
	}

	// Stamp format 13 and run recovery and the owe pass.
	return vol.StampHeld(ctx)
}

// writeStampHeldReport prints the stamp and owe-pass counters to w.
func writeStampHeldReport(w io.Writer, res block_gc.OwePassResult) error {
	_, err := fmt.Fprintf(w,
		"Format stamped: 13\nLists walked: %d\nFront pushed: %d\nHole namers written: %d\nOwe pass done: %v\n",
		res.Lists, res.Pushed, res.HoleNamers, res.Done,
	)
	return err
}

// newDebugVolumeStampHeldCommand returns the offline format 12 -> 13 stamp
// command.
func newDebugVolumeStampHeldCommand(upgrade *FormatUpgrade) *cli.Command {
	args := &debugVolumeStampHeldArgs{upgrade: upgrade}
	return &cli.Command{
		Name:      "volume-stamp-held",
		Usage:     "stamp a stopped format 12 volume to format 13 and run the owe pass",
		ArgsUsage: "<volume>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
		Description: "Stamps a stopped format 12 volume to format 13 (requiring SerializesWriters, " +
			"OwnsWriter, and empty ObsoleteKinds), initializes HeldUpgrade, and runs the owe pass " +
			"to completion. Reversible with debug volume-held-downgrade.",
	}
}
