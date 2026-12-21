//go:build !js

package spacewave_cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
)

// readOnlyEngine fails the test when a caller opens a write transaction.
type readOnlyEngine struct {
	world.Engine
	t *testing.T
}

// NewTransaction opens a read transaction and refuses a write transaction.
func (e readOnlyEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if write {
		e.t.Error("plugin prune without --apply opened a write transaction")
	}
	return e.Engine.NewTransaction(ctx, false)
}

// TestPluginPruneListsWithoutWriting checks that plugin prune without --apply
// plans in read transactions and unlinks nothing, that it refuses a Space with
// no count, and that --keep is refused with --apply before any daemon call.
func TestPluginPruneListsWithoutWriting(t *testing.T) {
	// Link three revisions of one plugin under plugin-host.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatalf("testbed.Default: %v", err)
	}
	t.Cleanup(tb.Release)
	write := func(edit func(tx world.WorldState) error) {
		t.Helper()
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("new tx: %v", err)
		}
		defer tx.Discard()
		if err := edit(tx); err != nil {
			t.Fatalf("edit: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	write(func(tx world.WorldState) error {
		_, err := bldr_manifest_world.CreateManifestStore(ctx, tx, defaultPluginHostObjectKey)
		return err
	})
	keys := []string{
		putTestPluginArtifact(t, ctx, tb, "glados-core", "darwin/arm64", 1),
		putTestPluginArtifact(t, ctx, tb, "glados-core", "darwin/arm64", 2),
		putTestPluginArtifact(t, ctx, tb, "glados-core", "darwin/arm64", 3),
	}
	slices.Sort(keys)

	// A Space with no count needs --keep to preview.
	eng := readOnlyEngine{Engine: tb.Engine, t: t}
	list := &pluginPruneArgs{objectKey: defaultPluginHostObjectKey}
	if err := list.printPlan(ctx, eng, nil); err == nil || !strings.Contains(err.Error(), "sets no plugin build retain count") {
		t.Fatalf("list without a count: err = %v, want the missing count", err)
	}

	// Listing at the Space's count of one and at --keep 1 unlinks nothing.
	write(func(tx world.WorldState) error {
		_, _, err := space_world_ops.SetSpaceSettings(ctx, tx, "", "", &space_world.SpaceSettings{PluginBuildRetain: 1}, true, time.Now())
		return err
	})
	for _, args := range []*pluginPruneArgs{list, {objectKey: defaultPluginHostObjectKey, keep: 1}} {
		if err := args.printPlan(ctx, eng, nil); err != nil {
			t.Fatalf("list with keep %d: %v", args.keep, err)
		}
	}
	quads, err := world.NewEngineWorldState(tb.Engine, false).LookupGraphQuads(ctx, bldr_manifest_world.NewManifestQuad(defaultPluginHostObjectKey, "", "glados-core"), 0)
	if err != nil {
		t.Fatalf("lookup quads: %v", err)
	}
	linked := make([]string, 0, len(quads))
	for _, q := range quads {
		key, err := world.GraphValueToKey(q.GetObj())
		if err != nil {
			t.Fatalf("quad object: %v", err)
		}
		linked = append(linked, key)
	}
	slices.Sort(linked)
	if !slices.Equal(linked, keys) {
		t.Fatalf("linked after listing = %v, want %v", linked, keys)
	}

	// --keep with --apply is refused before Run reads its context.
	apply := &pluginPruneArgs{objectKey: defaultPluginHostObjectKey, keep: 1, apply: true}
	if err := apply.Run(nil); err == nil || !strings.Contains(err.Error(), "only previews") {
		t.Fatalf("--apply --keep: err = %v, want a refusal", err)
	}
}
