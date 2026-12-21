//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/world"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// pluginPruneArgs are the arguments of the plugin prune command.
type pluginPruneArgs struct {
	statePath  string
	sessionIdx uint
	spaceID    string
	objectKey  string
	keep       uint
	apply      bool
}

// newPluginPruneCommand builds the command that lists or unlinks a Space's
// superseded plugin builds.
func newPluginPruneCommand() *cli.Command {
	args := &pluginPruneArgs{}
	return &cli.Command{
		Name:      "prune",
		Usage:     "list or unlink a Space's superseded plugin builds",
		ArgsUsage: "[plugin-id...]",
		Description: "Lists each build the plugin host links directly as kept, because it is one of the newest " +
			"revisions of its build type and platform or an installation pins it, or as pruned. With --apply, " +
			"unlinks the pruned builds in transactions of at most " + strconv.Itoa(space_world_ops.MaxPluginBuildUnlinks) +
			" builds, planning again in each, and World GC frees their blocks. Without plugin IDs, covers every " +
			"plugin the host links. The count is the Space's plugin build retain count. --keep previews another " +
			"count and cannot be combined with --apply, so only the count the Space opted into unlinks builds.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// BuildFlags returns the flags that select the session, Space, host and count.
func (a *pluginPruneArgs) BuildFlags() []cli.Flag {
	return append(clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "space ID (auto-detected if only one space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.StringFlag{
			Name:        "object-key",
			Usage:       "plugin host object key",
			Value:       defaultPluginHostObjectKey,
			Destination: &a.objectKey,
		},
		&cli.UintFlag{
			Name: "keep",
			Usage: "preview keeping the newest N revisions per plugin, build type and platform " +
				"instead of the Space's plugin build retain count; not allowed with --apply",
			Destination: &a.keep,
		},
		&cli.BoolFlag{
			Name:        "apply",
			Usage:       "unlink the pruned builds instead of only listing them",
			Destination: &a.apply,
		},
	)
}

// Run plans the prune, prints the plan, and applies it when asked.
func (a *pluginPruneArgs) Run(c *cli.Context) error {
	// Unlink only at the count the Space opted into.
	if a.apply && a.keep != 0 {
		return errors.New("--keep only previews a count: set the Space's count with spacewave space settings --plugin-build-retain N, then run --apply without --keep")
	}

	// Connect to the daemon and mount the selected Space.
	ctx := c.Context
	return withDaemonSession(ctx, c, a.statePath, a.sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve and mount the target Space, then open its World.
		spaceID, err := client.resolveSpaceID(ctx, sess, a.spaceID)
		if err != nil {
			return err
		}
		spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, spaceID)
		if err != nil {
			return err
		}
		defer spaceCleanup()
		engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
		if err != nil {
			return err
		}
		defer engineCleanup()

		// Print the plan read in one transaction.
		pluginIDs := c.Args().Slice()
		if err := a.printPlan(ctx, engine, pluginIDs); err != nil || !a.apply {
			return err
		}

		// Unlink in rounds, each planning again in its own write transaction
		// and unlinking at most MaxPluginBuildUnlinks builds, so no Space
		// operation outgrows its size limit.
		unlinked, err := space_world_ops.PrunePluginBuildRounds(ctx, engine, a.objectKey, space_world_ops.MaxPluginBuildUnlinks,
			func(ctx context.Context, ws world.WorldState) ([]*space_world_ops.PluginBuildPlan, error) {
				return a.plan(ctx, ws, pluginIDs)
			})
		fmt.Fprintf(os.Stdout, "unlinked %d builds\n", unlinked)
		return err
	})
}

// printPlan plans the prune of pluginIDs in a read transaction on engine and
// prints it.
func (a *pluginPruneArgs) printPlan(ctx context.Context, engine world.Engine, pluginIDs []string) error {
	// Plan from one read transaction, which writes nothing.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	plans, err := a.plan(ctx, tx, pluginIDs)
	if err != nil {
		return err
	}
	printPluginBuildPlans(os.Stdout, plans)
	return nil
}

// plan reads the Space's settings and plans the prune of pluginIDs, or of
// every plugin the host links when pluginIDs is empty.
func (a *pluginPruneArgs) plan(ctx context.Context, ws world.WorldState, pluginIDs []string) ([]*space_world_ops.PluginBuildPlan, error) {
	// Take the count from the flag or the Space.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return nil, errors.Wrap(err, "read space settings")
	}
	keep := a.keep
	if keep == 0 {
		keep = uint(settings.GetPluginBuildRetain())
	}
	if keep == 0 {
		return nil, errors.New("the Space sets no plugin build retain count: pass --keep N, or set one with spacewave space settings --plugin-build-retain N")
	}

	// Default to every plugin the host links.
	if len(pluginIDs) == 0 {
		pluginIDs, err = bldr_manifest_world.LinkedManifestIDs(ctx, ws, a.objectKey)
		if err != nil {
			return nil, errors.Wrap(err, "list plugins")
		}
	}
	return space_world_ops.PlanPluginBuildPrune(ctx, ws, settings, a.objectKey, pluginIDs, int(min(keep, math.MaxInt32)))
}

// printPluginBuildPlans writes each plugin's kept and pruned builds.
func printPluginBuildPlans(w io.Writer, plans []*space_world_ops.PluginBuildPlan) {
	var kept, pruned, unreadable int
	for _, plan := range plans {
		// Summarize the plugin.
		kept += len(plan.Kept)
		pruned += len(plan.Pruned)
		unreadable += len(plan.Unreadable)
		fmt.Fprintf(w, "%s: keep %d, prune %d, unreadable %d\n", plan.PluginID, len(plan.Kept), len(plan.Pruned), len(plan.Unreadable))

		// List the builds, kept first.
		rows := [][]string{{"ACTION", "REV", "PLATFORM", "BUILD TYPE", "KEY"}}
		for _, m := range plan.Kept {
			rows = append(rows, pluginBuildRow("keep", m))
		}
		for _, m := range plan.Pruned {
			rows = append(rows, pluginBuildRow("prune", m))
		}
		if len(rows) > 1 {
			writeTable(w, "  ", rows)
		}
		for _, err := range plan.Unreadable {
			fmt.Fprintf(w, "  unreadable, kept: %v\n", err)
		}
	}
	fmt.Fprintf(w, "total: keep %d, prune %d, unreadable %d\n", kept, pruned, unreadable)
}

// pluginBuildRow formats one build's table row.
func pluginBuildRow(action string, m *bldr_manifest_world.CollectedManifest) []string {
	meta := m.Manifest.GetMeta()
	return []string{action, strconv.FormatUint(m.GetRev(), 10), meta.GetPlatformId(), meta.GetBuildType(), m.ManifestKey}
}
