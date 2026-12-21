package space_world_ops

import (
	"context"

	"github.com/pkg/errors"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
)

// The plugin build prune keeps a Space's plugin host from holding every build
// it was ever given. PluginBuildRetain.tla models it with every writer of the
// host's edges and pins. Invariants the code below keeps:
//
//   - It unlinks only builds the host links directly under the plugin's label,
//     never a bundle, a manifest store or another object's edge, and deletes a
//     build object only once no manifest edge reaches it.
//   - It keeps every build at one of the newest retain distinct revisions of
//     its plugin, build type and platform. The scheduler runs the newest
//     usable build of an unpinned plugin, a catalog follower in another Space
//     runs the newest build, and a deploy refuses a revision below the newest
//     the Space holds, so all three still find the build they need.
//   - It keeps every build any installation of the Space pins, so rollback and
//     a pinned plugin resolve while only this device writes. Another member's
//     write from an older snapshot can still leave a pin naming a pruned build;
//     InstallSpacePlugin drops such a pin instead of failing.
//   - It keeps every linked build it cannot read, since it cannot tell whether
//     that build is old.
//   - A Space whose settings set no retain count keeps every build: deploy
//     prunes only when the count is set.
//   - One transaction unlinks at most MaxPluginBuildUnlinks builds. The rest
//     stay linked, and the next prune plans again and finds them.
//
// Not protected, as the Space's opt-in accepts: a device that has not approved
// the newest builds runs an older one the prune removes, a catalog pin of a
// specific key in another Space, and a working build once retain deploys in a
// row fail to start.

// MaxPluginBuildUnlinks bounds the builds one transaction unlinks. A Space
// write carries every World operation of its transaction in one Space
// operation, which sobject.MaxInnerDataSize caps at 1 MB, and unlinking a
// bldr/manifest/<hash> build adds 199 bytes (an edge delete and an object
// delete). 256 unlinks add about 51 KB, so a deploy's prune stays a short
// slice of its transaction however many builds a Space has collected.
const MaxPluginBuildUnlinks = 256

// PluginBuildPlan is what a prune does with one plugin's builds.
type PluginBuildPlan struct {
	// PluginID is the plugin's manifest ID.
	PluginID string
	// Kept lists the builds the prune keeps: the newest revisions and the
	// pinned builds.
	Kept []*manifest_world.CollectedManifest
	// Pruned lists the builds the prune unlinks.
	Pruned []*manifest_world.CollectedManifest
	// Unreadable reports each linked build the prune could not read and keeps.
	Unreadable []error
}

// PinnedPluginBuilds returns the object keys settings pin for any plugin: the
// installation keys and the catalog references' manifest keys.
func PinnedPluginBuilds(settings *space_world.SpaceSettings) map[string]struct{} {
	pinned := make(map[string]struct{})
	for _, inst := range settings.GetPluginInstallations() {
		for _, key := range inst.GetManifestKeys() {
			pinned[key] = struct{}{}
		}
		for _, ref := range inst.GetCatalogRefs() {
			if key := ref.GetManifestKey(); key != "" {
				pinned[key] = struct{}{}
			}
		}
	}
	return pinned
}

// PlanPluginBuildPrune plans the prune of the builds of each plugin in
// pluginIDs that hostKey links directly. Each plan keeps the newest retain
// revisions of every build type and platform and every build settings pin.
// settings must be the Space's settings read from ws, nil when it has none.
// A retain below one keeps every build. Plans follow the order of pluginIDs.
func PlanPluginBuildPrune(
	ctx context.Context,
	ws world.WorldState,
	settings *space_world.SpaceSettings,
	hostKey string,
	pluginIDs []string,
	retain int,
) ([]*PluginBuildPlan, error) {
	// Protect every pinned build of every plugin.
	pinned := PinnedPluginBuilds(settings)
	keep := func(m *manifest_world.CollectedManifest) bool {
		_, ok := pinned[m.ManifestKey]
		return ok
	}

	// Split each plugin's linked builds into kept and pruned.
	plans := make([]*PluginBuildPlan, 0, len(pluginIDs))
	for _, pluginID := range pluginIDs {
		linked, unreadable, err := manifest_world.LinkedManifests(ctx, ws, hostKey, pluginID)
		if err != nil {
			return nil, errors.Wrapf(err, "read %s builds", pluginID)
		}
		plan := &PluginBuildPlan{
			PluginID:   pluginID,
			Pruned:     manifest_world.SupersededManifests(linked, retain, keep),
			Unreadable: unreadable,
		}
		pruned := make(map[string]struct{}, len(plan.Pruned))
		for _, m := range plan.Pruned {
			pruned[m.ManifestKey] = struct{}{}
		}
		for _, m := range linked {
			if _, ok := pruned[m.ManifestKey]; !ok {
				plan.Kept = append(plan.Kept, m)
			}
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// ApplyPluginBuildPrune unlinks the pruned builds of plans from hostKey, at
// most limit of them in plan order, and deletes each build's object once no
// manifest edge reaches it. World GC frees the blocks no other object
// references. Pruned builds past limit stay linked for a later prune. Apply
// plans read from ws in the same transaction. Returns the unlinked object
// keys.
func ApplyPluginBuildPrune(ctx context.Context, ws world.WorldState, hostKey string, plans []*PluginBuildPlan, limit int) ([]string, error) {
	// Require room for at least one build, so a caller looping until a
	// round unlinks fewer than limit always ends.
	if limit < 1 {
		return nil, errors.New("unlink limit must be positive")
	}

	// Unlink in plan order until the limit.
	var unlinked []string
	for _, plan := range plans {
		for _, m := range plan.Pruned {
			if len(unlinked) == limit {
				return unlinked, nil
			}
			if err := manifest_world.UnlinkManifest(ctx, ws, m.ManifestKey, hostKey); err != nil {
				return unlinked, errors.Wrapf(err, "unlink %s", m.ManifestKey)
			}
			unlinked = append(unlinked, m.ManifestKey)
		}
	}
	return unlinked, nil
}

// PrunePluginBuildRounds unlinks the builds plan selects in rounds until none
// remain. Each round is one write transaction on eng that calls plan, unlinks
// at most limit of the pruned builds and commits, so each round unlinks only
// what its own reading planned. It stops after a round that unlinks fewer
// than limit. A failed round leaves the earlier rounds committed. Returns the
// number of builds unlinked.
func PrunePluginBuildRounds(
	ctx context.Context,
	eng world.Engine,
	hostKey string,
	limit int,
	plan func(ctx context.Context, ws world.WorldState) ([]*PluginBuildPlan, error),
) (int, error) {
	var total int
	for {
		n, err := prunePluginBuildRound(ctx, eng, hostKey, limit, plan)
		total += n
		if err != nil || n < limit {
			return total, err
		}
	}
}

// prunePluginBuildRound plans and unlinks at most limit builds in one write
// transaction on eng and commits it. Returns the number unlinked.
func prunePluginBuildRound(
	ctx context.Context,
	eng world.Engine,
	hostKey string,
	limit int,
	plan func(ctx context.Context, ws world.WorldState) ([]*PluginBuildPlan, error),
) (int, error) {
	// Plan from the round's own transaction.
	tx, err := eng.NewTransaction(ctx, true)
	if err != nil {
		return 0, errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	plans, err := plan(ctx, tx)
	if err != nil {
		return 0, err
	}

	// Unlink and commit, skipping the commit when nothing is left.
	unlinked, err := ApplyPluginBuildPrune(ctx, tx, hostKey, plans, limit)
	if err != nil || len(unlinked) == 0 {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, errors.Wrap(err, "commit transaction")
	}
	return len(unlinked), nil
}

// PrunePluginBuilds prunes the builds of pluginID that hostKey links directly
// when the Space's settings set a build retain count, and does nothing when
// they do not. It unlinks at most MaxPluginBuildUnlinks builds, leaving a
// larger backlog to later deploys or spacewave plugin prune. A deploy calls it
// after linking and pinning its builds, in the same transaction. Returns the
// unlinked object keys.
func PrunePluginBuilds(ctx context.Context, ws world.WorldState, hostKey, pluginID string) ([]string, error) {
	// Keep every build unless the Space sets a count.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return nil, errors.Wrap(err, "read space settings")
	}
	retain := int(settings.GetPluginBuildRetain())
	if retain == 0 {
		return nil, nil
	}

	// Plan and unlink in the caller's transaction.
	plans, err := PlanPluginBuildPrune(ctx, ws, settings, hostKey, []string{pluginID}, retain)
	if err != nil {
		return nil, err
	}
	return ApplyPluginBuildPrune(ctx, ws, hostKey, plans, MaxPluginBuildUnlinks)
}
