//go:build !js

package spacewave_cli

import (
	"context"
	stderrors "errors"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/core/space/world/refrepair"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// debugVolumeCollectArgs are the arguments of the offline collection.
type debugVolumeCollectArgs struct {
	// frees turns the collector's frees on.
	frees bool
	// grace is the collector's grace period, empty for its default.
	grace string
	// keepUnreferenced turns the collector's reference scan off.
	keepUnreferenced bool
	// load is the writer run beside the passes.
	load volumeLoadOpts
	// cpuProfile is the file that receives a CPU profile of the run, empty
	// for none.
	cpuProfile string
	// cacheBytes bounds the store's block cache, zero for its default.
	cacheBytes int64
	// upgrade decides whether the open upgrades the volume's format.
	upgrade *FormatUpgrade
	// recount is the recount rollback, as rewriteRecount describes.
	recount rewriteRecount
	// online proves the settle front from stored bytes between passes.
	online bool
}

// collectOpts sets how collectVolume opens and drives the Volume.
type collectOpts struct {
	// cacheBytes bounds the store's block cache, zero for its default.
	cacheBytes int64
	// load is the writer run beside the passes.
	load volumeLoadOpts
	// online proves, after each pass whose flip the settle front holds, the
	// lists of the front's blocks from their stored bytes under the World
	// transforms the Volume's replay cursors name, as the serve's
	// --collector-verify-online does.
	online bool
}

// BuildFlags returns the collect flags.
func (a *debugVolumeCollectArgs) BuildFlags() []cli.Flag {
	return append([]cli.Flag{
		&cli.BoolFlag{
			Name:        "frees",
			Usage:       "free what no named root reaches; off, the passes only net the logs",
			Destination: &a.frees,
		},
		&cli.StringFlag{
			Name:        "grace",
			Usage:       "how long a block waits at zero before a pass frees it, such as 15m; empty uses the collector's default",
			Destination: &a.grace,
		},
		&cli.BoolFlag{
			Name:        "keep-unreferenced",
			Usage:       "keep the front entries of absent blocks nothing references, the old behavior, which holds the flip on them",
			Destination: &a.keepUnreferenced,
		},
		&cli.Float64Flag{
			Name:        "load-rate",
			Usage:       "commits per second of the writer --load-for runs",
			Value:       12,
			Destination: &a.load.rate,
		},
		&cli.DurationFlag{
			Name:        "load-for",
			Usage:       "run a writer beside the passes for this long, such as 10m, and print its commit latencies",
			Destination: &a.load.window,
		},
		&cli.StringFlag{
			Name:        "cpu-profile",
			Usage:       "write a Go CPU profile of the whole run, the recount included, to this file",
			Destination: &a.cpuProfile,
		},
		&cli.Int64Flag{
			Name:        "cache-bytes",
			Usage:       "bound the store's block cache to this many bytes, which a recount's random count lookups need; zero uses the store's default",
			Destination: &a.cacheBytes,
		},
		&cli.BoolFlag{
			Name:        "verify-online",
			Usage:       "after each pass the settle front holds, prove its lists from stored bytes, as serve --collector-verify-online does",
			Destination: &a.online,
		},
		a.recount.flag(),
	}, a.upgrade.BuildFlags()...)
}

// Run collects the stopped volume until a pass leaves no work, or under a
// writer until its window ends, and prints the totals and why an Open
// generation did not flip.
func (a *debugVolumeCollectArgs) Run(c *cli.Context) error {
	// Collect the volume at the argument's path.
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	if a.grace != "" {
		if _, err := time.ParseDuration(a.grace); err != nil {
			return errors.Wrap(err, "grace")
		}
	}
	path := c.Args().First()

	// Profile from before the open, so the profile covers the recount.
	stopProfile, err := startCPUProfile(a.cpuProfile)
	if err != nil {
		return err
	}

	// Turning frees on recounts the Volume. An interrupt or a TERM ends the
	// run at its next commit, so a stopped run still prints its totals.
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	conf := a.recount.storeConfig(a.upgrade.StoreConfig(&store_kvtx.Config{
		CollectorFrees: a.frees, CollectorGraceDur: a.grace, CollectorKeepUnreferenced: a.keepUnreferenced,
	}))
	rep, err := collectVolume(ctx, logrus.NewEntry(logrus.New()), path, conf, collectOpts{cacheBytes: a.cacheBytes, load: a.load, online: a.online})
	err = stderrors.Join(err, stopProfile())

	// Print the totals, including those a failed or stopped pass left.
	writeFields(os.Stdout, rep.fields())
	return err
}

// collectVolume runs collection passes on the stopped volume at path until
// one leaves no work or, when load has a window, beside a writer until the
// window ends, and reports what they did and what the settle's flip checks
// found after them, as opts sets.
func collectVolume(ctx context.Context, le *logrus.Entry, path string, conf *store_kvtx.Config, opts collectOpts) (*collectReport, error) {
	// Open the stopped volume with the collector's configuration.
	rep := newCollectReport(path, conf)
	vol, err := openStoppedVolumeStore(ctx, le, path, volumeWritable, conf, opts.cacheBytes)
	if err != nil {
		return rep, err
	}
	defer vol.Close()

	// Register the front's prover and Stage 2 graph walker.
	if opts.online {
		rep.online = true
		defer vol.AddFrontProver(func(ctx context.Context) (block_gc.ProveFunc, error) {
			return openVolumeFrontProver(ctx, le, vol)
		})()
		defer vol.AddFrontWalker(func(ctx context.Context) (block_gc.FrontWalkFunc, error) {
			return openVolumeFrontWalker(ctx, le, vol)
		})()
	}

	// Turning frees on returned the Volume to unadopted for a recount,
	// which the background adoption would run later. Count the Volume now,
	// so the passes free rather than find an unadopted Volume and stop.
	start := time.Now()
	defer func() { rep.res.Duration = time.Since(start) }()
	if rep.frees {
		if err := adoptLogged(ctx, le, vol); err != nil {
			return rep, errors.Wrap(err, "adopt before freeing")
		}
	}

	// Log the passes' progress from here.
	rep.le, rep.logged = le, time.Now()

	// Collect, under the writer when it has a window, then read what the
	// flip's checks find.
	if opts.load.window > 0 {
		err = rep.collectUnderLoad(ctx, vol, opts.load)
	} else {
		err = rep.collectToEnd(ctx, vol)
	}
	if statusErr := rep.readStatus(ctx, vol); err == nil {
		err = statusErr
	}
	return rep, err
}

// adoptLogged adopts vol and logs what the count found and how long it took. A
// recount of a large Volume runs for hours and the command's report prints only
// at exit, so this log line is what says the passes have begun.
func adoptLogged(ctx context.Context, le *logrus.Entry, vol *volume_s4db.Volume) error {
	// Adopt. A Volume already adopted counted nothing.
	start := time.Now()
	res, err := vol.Adopt(ctx)
	if err != nil || res.Already {
		return err
	}

	// Log the count.
	le.WithFields(logrus.Fields{
		"blocks":   res.Blocks,
		"counted":  res.Counted,
		"queued":   res.Queued,
		"duration": time.Since(start).Round(time.Second).String(),
	}).Info("counted the volume's holders")
	return nil
}

// openVolumeFrontProver builds the prover of vol's settle front from the World
// transforms the replay cursors stored in vol name, as
// space_world.NewFrontProver describes.
func openVolumeFrontProver(ctx context.Context, le *logrus.Entry, vol *volume_s4db.Volume) (block_gc.ProveFunc, error) {
	// Read the World transforms the saved cursors name, with the earlier
	// transform confs their untouched blocks are still encoded with.
	cursors, err := refrepair.ReadReplayCursors(ctx, volume_s4db.GetDB(vol), "")
	if err != nil {
		return nil, err
	}
	confs := make([]*block_transform.Config, 0, len(cursors))
	for _, c := range cursors {
		confs = append(confs, c.Cursor.World().GetTransformConf())
		for _, earlier := range c.Cursor.World().GetEarlierTransformConfs() {
			confs = append(confs, earlier.GetConf())
		}
	}
	return space_world.NewFrontProver(le, transform_all.BuildFactorySet(), confs)
}

// openVolumeFrontWalker builds the Stage 2 online graph walker over the Spaces
// whose replay cursors are stored in vol.
func openVolumeFrontWalker(ctx context.Context, le *logrus.Entry, vol *volume_s4db.Volume) (block_gc.FrontWalkFunc, error) {
	// Resolve each saved cursor to its bucket in vol.
	cursors, err := refrepair.ReadReplayCursors(ctx, volume_s4db.GetDB(vol), "")
	if err != nil {
		return nil, err
	}
	var spaces []rootwalk.Space
	for _, sc := range cursors {
		if sc.Cursor.World().GetEmpty() {
			continue
		}
		bucketID, err := refrepair.FindSpaceBucket(ctx, vol, sc.SpaceID)
		if err != nil {
			continue
		}
		bkt := bucketID
		spaces = append(spaces, rootwalk.Space{
			World: sc.Cursor.World(),
			GetRoot: func(ctx context.Context, name string) (*block.BlockRef, error) {
				return vol.GetBucketRoot(ctx, bkt, name)
			},
			RootBlocks:    vol,
			Cursor:        sc.Cursor,
			PublishedRoot: provider_local.AccountWorldRoot,
		})
	}
	return rootwalk.OpenFrontWalkerSpaces(le, vol, vol, space_world_optypes.LookupBlockType, spaces), nil
}

// pass runs one collection pass on vol and, when the report proves online and
// the settle front held the flip, one front proof, adds their accounting and
// logs the totals so far. A proof that proved a list or left front to read
// reports more work, as the serve's collection loop runs its next pass at once.
func (r *collectReport) pass(ctx context.Context, vol *volume_s4db.Volume) (block_gc.CollectResult, error) {
	// Collect.
	res, err := vol.Collect(ctx)
	r.add(res)
	if err == nil && r.online && res.FlipHold == block_gc.FlipHoldFront {
		// Prove a slice of the front.
		var proof block_gc.FrontProof
		proof, err = vol.ProveFront(ctx)
		r.proof.Add(&proof)
		res.More = res.More || proof.Proved != 0 || proof.Next != nil
	}
	r.progress()
	return res, err
}

// collectToEnd runs passes on vol until one reports no work left.
func (r *collectReport) collectToEnd(ctx context.Context, vol *volume_s4db.Volume) error {
	for {
		res, err := r.pass(ctx, vol)
		if err != nil || !res.More {
			return err
		}
	}
}

// collectUnderLoad runs a writer on vol as load sets, and passes beside the
// writer in the same process until the writer's window ends. Each pass after
// one that left no work waits for the writer's next commit. The function then
// releases the writer's scratch root.
func (r *collectReport) collectUnderLoad(ctx context.Context, vol *volume_s4db.Volume, load volumeLoadOpts) error {
	// Start the writer, which ends the window early if a commit fails.
	w, err := newVolumeLoad(ctx, vol, load.rate)
	if err != nil {
		return err
	}
	r.load = w
	windowCtx, cancel := context.WithTimeout(ctx, load.window)
	defer cancel()
	kick := make(chan struct{}, 1)
	loadErr := make(chan error, 1)
	go func() {
		err := w.run(windowCtx, kick)
		if err != nil {
			cancel()
		}
		loadErr <- err
	}()

	// Collect until the window ends.
	var passErr error
	for passErr == nil && windowCtx.Err() == nil {
		var res block_gc.CollectResult
		res, passErr = r.pass(ctx, vol)
		if passErr == nil && !res.More {
			select {
			case <-windowCtx.Done():
			case <-kick:
			}
		}
	}

	// Stop the writer, then release its scratch root.
	cancel()
	err = <-loadErr
	if err == nil {
		err = passErr
	}
	if releaseErr := w.release(ctx); err == nil {
		err = releaseErr
	}
	return err
}

// newDebugVolumeCollectCommand returns the offline collection command.
func newDebugVolumeCollectCommand(upgrade *FormatUpgrade) *cli.Command {
	args := &debugVolumeCollectArgs{upgrade: upgrade}
	return &cli.Command{
		Name:      "volume-collect",
		Usage:     "run collection passes on a stopped volume until one leaves no work",
		ArgsUsage: "<volume-file>",
		Description: "Runs the volume's collector as the daemon's sweep does, pass after pass until one reports no work " +
			"left, and prints the totals. Without --frees the passes release lapsed leases and net the logs and free " +
			"nothing. With --frees the volume is first counted again, as turning frees on requires, and then frees what " +
			"lost its last holder; this deletes blocks, so run it on a copy for a rehearsal, and compare a volume-audit " +
			"before and after. With --load-for, a writer in the same process commits a tree of eight 3,200-byte " +
			"leaves and a parent under a scratch root --load-rate times a second while the passes run, prints each " +
			"commit's latency distribution, and releases the root at the end. While the volume's old generation is Open it then prints what the settle's flip still " +
			"waits on: the clause of the free check that fails, a list rewrite owing a recount, the unmarked run, the " +
			"front and the recorded holes with a sample of each, and a ripe block queued to free. Run it only on a " +
			"stopped volume.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}
