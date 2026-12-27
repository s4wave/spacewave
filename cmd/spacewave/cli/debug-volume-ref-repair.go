//go:build !js

package spacewave_cli

import (
	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/core/space/world/refrepair"
	"github.com/s4wave/spacewave/db/world/refwalk"
	"github.com/sirupsen/logrus"
)

// debugRefRepairArgs are the arguments of the offline ref graph repair.
type debugRefRepairArgs struct {
	// spaceID limits the repair to one SharedObject. Empty repairs every Space
	// with a replay cursor in the volume.
	spaceID string
	// dryRun counts the missing edges without writing them.
	dryRun bool
	// dropLegacySpans releases obsolete replay-span roots instead of walking them.
	dropLegacySpans bool
	// peerBlocks is a directory of blocks named by B58 ref, or a stopped Volume file.
	peerBlocks string
	// peerOut names the file of refs served by the peer.
	peerOut string
	// histogram reads every walked block's bytes and reports the blocks and
	// bytes by type and by size.
	histogram bool
	// frontRoots also reports the root that reaches each block the walk
	// left on the front.
	frontRoots bool
	// frontOut names the file for the front listing, empty to omit it.
	frontOut string
	// lacksOut names the file for reached refs no read resolves.
	lacksOut string
	// scanUntyped also reads the blocks below each untyped ref by scanning.
	scanUntyped bool
	// scanVerify verifies the child lists of the blocks read by scanning.
	scanVerify bool
	// upgrade decides whether the open upgrades the volume's format.
	upgrade *FormatUpgrade
	// recount is the recount rollback, as rewriteRecount describes.
	recount rewriteRecount
}

// BuildFlags returns the ref repair flags.
func (a *debugRefRepairArgs) BuildFlags() []cli.Flag {
	return append([]cli.Flag{
		&cli.StringFlag{
			Name:        "space",
			Usage:       "SharedObject ID of the one Space to repair",
			Destination: &a.spaceID,
		},
		&cli.BoolFlag{
			Name:        "dry-run",
			Usage:       "count the blocks lacking edges and the lists a repair would write, without writing them",
			Destination: &a.dryRun,
		},
		&cli.BoolFlag{
			Name: "drop-legacy-spans",
			Usage: "release each walked Space's obsolete replay-span root, on a Volume no build from before the Space adapter has written since; " +
				"with --dry-run, only count the releases",
			Destination: &a.dropLegacySpans,
		},
		&cli.StringFlag{
			Name:        "peer-blocks",
			Usage:       "directory of blocks named by B58 ref, or a stopped Volume file",
			Destination: &a.peerBlocks,
		},
		&cli.StringFlag{
			Name:        "peer-out",
			Usage:       "write each ref served by --peer-blocks once, in first-served order, for volume-export or volume-refill --refs",
			Destination: &a.peerOut,
		},
		&cli.BoolFlag{
			Name:        "histogram",
			Usage:       "read every walked block's bytes and report blocks and bytes by type and size",
			Destination: &a.histogram,
		},
		&cli.BoolFlag{
			Name: "front-roots",
			Usage: "also walk the stored child lists from every named root and count the blocks the typed walk left on the front by the root that reaches them; " +
				"it holds one key per reached block in memory, so run it on a copy host",
			Destination: &a.frontRoots,
		},
		&cli.StringFlag{
			Name: "front-out",
			Usage: "write the front to a file with tab-separated ref, cause and scan fate, in front order. " +
				"Tabs and line breaks in names and reasons become spaces",
			Destination: &a.frontOut,
		},
		&cli.StringFlag{
			Name: "lacks-out",
			Usage: "write each reached block no read resolves to a file with tab-separated ref and how the walk reached it; " +
				"use the file as --refs for debug volume-refill or debug volume-export",
			Destination: &a.lacksOut,
		},
		&cli.BoolFlag{
			Name: "scan-untyped",
			Usage: "also read the blocks below each ref the walk cannot type by scanning their bytes for hashes, and compare what the bytes name " +
				"with each stored list. It scans every typed block too and counts the typed refs the scan misses. It verifies nothing unless --scan-verify is given",
			Destination: &a.scanUntyped,
		},
		&cli.BoolFlag{
			Name: "scan-verify",
			Usage: "verify scanned blocks' lists by keeping their stored children and adding hashes known by the volume's bytes or child lists, or by --peer-blocks. " +
				"A block that is not a message needs an authenticating transform and an empty stored list. " +
				"Each list also holds every hash its block's bytes name, and one the volume lacks stays owed on the settle front. " +
				"A block decoded by type keeps an unverified list whose stored children its refs lack when its bytes name them, instead of refusing it. " +
				"Requires --scan-untyped. Fill unknown blocks before verifying by scan",
			Destination: &a.scanVerify,
		},
		a.recount.flag(),
	}, a.upgrade.BuildFlags()...)
}

// Run repairs the stopped volume and prints the counts.
func (a *debugRefRepairArgs) Run(c *cli.Context) error {
	// Repair the volume at the argument's path.
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	path := c.Args().First()
	le := logrus.NewEntry(logrus.New())
	opts, err := a.opts()
	if err != nil {
		return err
	}
	res, err := refrepair.RepairVolumeRefs(c.Context, le, path, a.spaceID, a.dryRun,
		space_world_optypes.LookupBlockType, opts, a.recount.storeConfig(a.upgrade.StoreConfig(nil)))
	if err != nil {
		return err
	}

	// Print the repair findings, the volume-wide inventory and the histogram.
	fields := refrepair.Fields(path, a.dryRun, res)
	if opts.Histogram != nil {
		fields = append(fields, refrepair.HistogramFields(opts.Histogram)...)
	}
	writeFields(c.App.Writer, fields)
	return nil
}

// opts returns the peer stand-in the flags select, with what more the run
// measures.
func (a *debugRefRepairArgs) opts() (refrepair.Options, error) {
	// Require the scan before it can verify lists.
	if a.scanVerify && !a.scanUntyped {
		return refrepair.Options{}, errors.New("--scan-verify requires --scan-untyped")
	}

	// Name the peer store and the listings the flags select.
	opts := refrepair.Options{
		FrontRoots: a.frontRoots, FrontOut: a.frontOut, LacksOut: a.lacksOut,
		PeerPath: a.peerBlocks, PeerOut: a.peerOut,
		ScanUntyped: a.scanUntyped, ScanVerify: a.scanVerify,
		DropLegacySpans: a.dropLegacySpans,
	}
	if a.peerOut != "" && a.peerBlocks == "" {
		return opts, errors.New("--peer-out requires --peer-blocks")
	}

	// Make the histogram the run fills.
	if a.histogram {
		opts.Histogram = refwalk.NewHistogram()
	}
	return opts, nil
}

// newDebugRefRepairCommand returns the offline child list repair command.
func newDebugRefRepairCommand(upgrade *FormatUpgrade) *cli.Command {
	args := &debugRefRepairArgs{upgrade: upgrade}
	return &cli.Command{
		Name:      "ref-repair",
		Usage:     "rebuild the child lists a stopped volume's Spaces reach",
		ArgsUsage: "<volume-file>",
		Description: "Walks the Worlds and payloads each Space's named roots hold, with its saved replay cursor's base and head, decoding each block by its type, " +
			"and writes each block's child list from its decoded refs, marked as written from content, adding any child the stored list lacks. " +
			"It reports the reached blocks it still owes: once none is owed, the collector settles the volume's old generation and may free older blocks. " +
			"A block it cannot decode stays owed and is reported, and so does one whose decoded refs drop a child its unmarked stored list names. " +
			"It compares lists already marked too, adds a child one lacks whatever else the list names, and reports the marked lists it could not compare. " +
			"An operation payload root that no walked World types is read as a blob only when it certainly is one. " +
			"Otherwise the walk reports it and can read it with --scan-untyped. " +
			"A volume whose old generation has settled is only walked and never repaired. " +
			"A list that gains a child on an adopted volume makes the settle return it to unadopted, so an adoption recounts every list before anything more frees. " +
			"Blocks stored before puts carried their child lists have none. " +
			"With --histogram it reads every walked block's bytes, leaves included, " +
			"and reports the blocks, bytes and leaves by block type and by power-of-two size class. " +
			"Also counts plugin object-store keys by volume prefix and measures all stored blocks without a child list. " +
			"These counts cover the whole volume even with --space, and describe it before repair. The scan does not decode those blocks. " +
			"Use --lacks-out to list reached blocks no read resolves, with how the walk reached each ref. " +
			"Pass that file as --refs to debug volume-refill or debug volume-export. " +
			"Run it only on a stopped volume, with --dry-run first.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}
