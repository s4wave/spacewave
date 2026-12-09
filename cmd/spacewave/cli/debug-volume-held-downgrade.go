package spacewave_cli

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/sirupsen/logrus"
)

// debugVolumeHeldDowngradeArgs holds the flags for debug volume-held-downgrade.
type debugVolumeHeldDowngradeArgs struct {
	// upgrade gates opening an older format store.
	upgrade *FormatUpgrade
}

// BuildFlags returns the flags of debug volume-held-downgrade.
func (a *debugVolumeHeldDowngradeArgs) BuildFlags() []cli.Flag {
	return a.upgrade.BuildFlags()
}

// Run runs debug volume-held-downgrade on a stopped format 13 Volume.
func (a *debugVolumeHeldDowngradeArgs) Run(c *cli.Context) error {
	// Require one stopped volume path and downgrade it to format 12.
	if c.NArg() != 1 {
		return errors.New("pass one stopped volume path")
	}
	path := c.Args().First()
	res, err := a.runHeldDowngrade(c.Context, logrus.NewEntry(logrus.StandardLogger()), path)
	if err != nil {
		return err
	}
	return writeHeldDowngradeReport(c.App.Writer, res)
}

// runHeldDowngrade opens the stopped volume at path and downgrades it from
// format 13 to format 12.
func (a *debugVolumeHeldDowngradeArgs) runHeldDowngrade(ctx context.Context, le *logrus.Entry, path string) (res block_gc.HeldDowngradeResult, err error) {
	vol, err := openStoppedVolumeMaintenance(ctx, le, path, volumeWritable, a.upgrade.StoreConfig(nil), 0)
	if err != nil {
		return res, err
	}
	defer func() { err = stderrors.Join(err, errors.Wrap(vol.Close(), "close volume")) }()
	return vol.HeldDowngrade(ctx)
}

// writeHeldDowngradeReport prints the downgrade counters to w.
func writeHeldDowngradeReport(w io.Writer, res block_gc.HeldDowngradeResult) error {
	_, err := fmt.Fprintf(w,
		"Deleted format 13 records: %d\nRewritten held-marked lists: %d\nConverted holes: %d\nFormat stamped: 12\n",
		res.DeletedRecords, res.RewrittenLists, res.ConvertedHoles,
	)
	return err
}

// newDebugVolumeHeldDowngradeCommand returns the offline format 13 -> 12
// downgrade command.
func newDebugVolumeHeldDowngradeCommand(upgrade *FormatUpgrade) *cli.Command {
	args := &debugVolumeHeldDowngradeArgs{upgrade: upgrade}
	return &cli.Command{
		Name:      "volume-held-downgrade",
		Usage:     "downgrade a stopped format 13 volume to format 12",
		ArgsUsage: "<volume>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
		Description: "Converts a stopped format 13 volume back to format 12 by deleting kindHeld, " +
			"kindForeign, kindPeer, and kindHoleNamer records, converting recovered and absent pending " +
			"entries to plain holes, rewriting held-marked lists to plain marks, and stamping format 12 last.",
	}
}
