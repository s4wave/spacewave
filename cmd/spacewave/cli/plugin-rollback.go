//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// pluginRollbackArgs are the arguments of the plugin rollback command.
type pluginRollbackArgs struct {
	statePath   string
	sessionIdx  uint
	spaceID     string
	platform    string
	manifestKey string
}

// rollbackTarget records one platform's active pin and its retained predecessor.
type rollbackTarget struct {
	platformID string
	fromKey    string
	fromRev    uint64
	toKey      string
	toRev      uint64
}

// newPluginRollbackCommand builds the command that restores a pinned Space
// plugin to its retained predecessor manifest.
func newPluginRollbackCommand() *cli.Command {
	args := &pluginRollbackArgs{}
	return &cli.Command{
		Name:      "rollback",
		Usage:     "restore a pinned plugin to its retained predecessor manifest",
		ArgsUsage: "<manifest-id>",
		Description: "Restores a pinned plugin in SpaceSettings.PluginInstallations to its retained predecessor " +
			"manifest key using AddSpacePlugin, without requiring a higher manifest revision.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// BuildFlags returns the flags that select the session, Space, and rollback target.
func (a *pluginRollbackArgs) BuildFlags() []cli.Flag {
	return append(clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "space ID (auto-detected if only one space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.StringFlag{
			Name:        "platform",
			Usage:       "limit rollback to one platform ID (e.g. darwin/arm64)",
			Destination: &a.platform,
		},
		&cli.StringFlag{
			Name:        "manifest-key",
			Usage:       "pin a specific immutable manifest key directly instead of the retained predecessor",
			Destination: &a.manifestKey,
		},
	)
}

// Run restores the plugin to its retained predecessor pin through AddSpacePlugin.
func (a *pluginRollbackArgs) Run(c *cli.Context) error {
	// Require a manifest ID.
	manifestID := c.Args().First()
	if c.NArg() != 1 || manifestID == "" {
		return errors.New("usage: plugin rollback [--space ID] [--platform ID] [--manifest-key KEY] <manifest-id>")
	}

	// Connect to the daemon and mount the selected Space.
	ctx := c.Context
	return withDaemonSession(ctx, c, a.statePath, a.sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve and mount the target Space.
		spaceID, err := client.resolveSpaceID(ctx, sess, a.spaceID)
		if err != nil {
			return err
		}
		spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, spaceID)
		if err != nil {
			return err
		}
		defer spaceCleanup()

		// Pin an explicit manifest key directly when requested.
		if a.manifestKey != "" {
			if _, err := spaceSvc.AddSpacePlugin(ctx, &s4wave_space.AddSpacePluginRequest{
				PluginId:    manifestID,
				ManifestKey: a.manifestKey,
			}); err != nil {
				return errors.Wrap(err, "rollback space plugin")
			}
			fmt.Fprintf(os.Stdout, "rolled back %s -> %s\n", manifestID, a.manifestKey)
			return nil
		}

		// Read the Space World to find each platform's retained predecessor pin.
		targets, err := lookupRollbackTargets(ctx, client, spaceSvc, manifestID, a.platform)
		if err != nil {
			return err
		}

		// Restore each target platform by re-pinning its retained predecessor key.
		for _, target := range targets {
			if _, err := spaceSvc.AddSpacePlugin(ctx, &s4wave_space.AddSpacePluginRequest{
				PluginId:    manifestID,
				ManifestKey: target.toKey,
			}); err != nil {
				return errors.Wrapf(err, "rollback %s (%s)", manifestID, target.platformID)
			}
			fmt.Fprintf(
				os.Stdout,
				"rolled back %s (%s): rev %d -> rev %d (%s)\n",
				manifestID, target.platformID, target.fromRev, target.toRev, target.toKey,
			)
		}
		return nil
	})
}

// lookupRollbackTargets opens a read transaction on the Space World and returns
// the retained predecessor pins for pluginID.
func lookupRollbackTargets(
	ctx context.Context,
	client *sdkClient,
	spaceSvc s4wave_space.SRPCSpaceResourceServiceClient,
	pluginID string,
	platformFilter string,
) ([]rollbackTarget, error) {
	// Open a read-only transaction on the Space World.
	engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
	if err != nil {
		return nil, err
	}
	defer engineCleanup()
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, errors.Wrap(err, "new read transaction")
	}
	defer tx.Discard()
	return selectRollbackTargets(ctx, tx, pluginID, platformFilter)
}

// selectRollbackTargets resolves SpaceSettings.PluginInstallations[pluginID]
// and returns the retained predecessor pin for each matching platform.
func selectRollbackTargets(
	ctx context.Context,
	ws world.WorldState,
	pluginID string,
	platformFilter string,
) ([]rollbackTarget, error) {
	// Read the plugin's pinned manifest keys from SpaceSettings.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return nil, errors.Wrap(err, "lookup space settings")
	}
	keys := settings.GetPluginInstallations()[pluginID].GetManifestKeys()
	if len(keys) == 0 {
		return nil, errors.Errorf(
			"plugin %s is not pinned in this space; pin it with `spacewave plugin add --pin %s` before rolling back",
			pluginID, pluginID,
		)
	}

	// Group the ordered keys by platform: first seen is current, second is the
	// retained predecessor.
	type platformPins struct {
		currentKey string
		currentRev uint64
		prevKey    string
		prevRev    uint64
	}
	byPlatform := make(map[string]*platformPins)
	var platformOrder []string
	for _, key := range keys {
		// Skip a pin whose build another member's prune unlinked; the next
		// install drops it.
		ref, err := space_world.LookupSpacePluginManifest(ctx, ws, pluginID, key)
		if errors.Is(err, world.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, errors.Wrapf(err, "lookup pinned manifest %s", key)
		}
		platformID := ref.GetMeta().GetPlatformId()
		if platformFilter != "" && platformID != platformFilter {
			continue
		}
		pins := byPlatform[platformID]
		if pins == nil {
			byPlatform[platformID] = &platformPins{
				currentKey: key,
				currentRev: ref.GetMeta().GetRev(),
			}
			platformOrder = append(platformOrder, platformID)
			continue
		}
		if pins.prevKey == "" {
			pins.prevKey = key
			pins.prevRev = ref.GetMeta().GetRev()
		}
	}

	// Collect platforms that have a retained predecessor.
	var targets []rollbackTarget
	for _, platformID := range platformOrder {
		pins := byPlatform[platformID]
		if pins.prevKey == "" {
			continue
		}
		targets = append(targets, rollbackTarget{
			platformID: platformID,
			fromKey:    pins.currentKey,
			fromRev:    pins.currentRev,
			toKey:      pins.prevKey,
			toRev:      pins.prevRev,
		})
	}
	if len(targets) == 0 {
		if platformFilter != "" {
			return nil, errors.Errorf("plugin %s has no retained predecessor manifest for platform %s", pluginID, platformFilter)
		}
		return nil, errors.Errorf("plugin %s has no retained predecessor manifest in this space", pluginID)
	}
	return targets, nil
}

// selectLatestPlatformManifestKeys returns the highest-rev immutable manifest
// key per platform currently deployed under defaultPluginHostObjectKey.
func selectLatestPlatformManifestKeys(
	ctx context.Context,
	ws world.WorldState,
	pluginID string,
) ([]string, error) {
	// Collect all manifests linked under plugin-host for pluginID.
	deployed, _, err := bldr_manifest_world.CollectManifestsForManifestID(ctx, ws, pluginID, nil, defaultPluginHostObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "collect deployed manifests")
	}

	// Pick the highest-rev immutable artifact per platform.
	type bestManifest struct {
		key string
		rev uint64
	}
	bestByPlatform := make(map[string]bestManifest)
	for _, item := range deployed {
		if item.ManifestKey != bldr_manifest.NewManifestArtifactKey(item.ManifestRef) {
			continue
		}
		platformID := item.Manifest.GetMeta().GetPlatformId()
		rev := item.GetRev()
		if cur, ok := bestByPlatform[platformID]; !ok || rev > cur.rev {
			bestByPlatform[platformID] = bestManifest{key: item.ManifestKey, rev: rev}
		}
	}
	if len(bestByPlatform) == 0 {
		return nil, errors.Errorf("no deployed immutable manifests found for %s in this space", pluginID)
	}

	// Return keys in deterministic platform order.
	platforms := make([]string, 0, len(bestByPlatform))
	for platformID := range bestByPlatform {
		platforms = append(platforms, platformID)
	}
	sort.Strings(platforms)
	keys := make([]string, 0, len(platforms))
	for _, platformID := range platforms {
		keys = append(keys, bestByPlatform[platformID].key)
	}
	return keys, nil
}
