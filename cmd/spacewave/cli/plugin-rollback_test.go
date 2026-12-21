//go:build !js

package spacewave_cli

import (
	"context"
	"strings"
	"testing"
	"time"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
)

// putTestPluginArtifact stores an immutable manifest object in the test World
// and links it under defaultPluginHostObjectKey.
func putTestPluginArtifact(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	pluginID, platformID string,
	rev uint64,
) string {
	// Stage the manifest block and capture its canonical World ObjectRef.
	t.Helper()
	meta := bldr_manifest.NewManifestMeta(
		pluginID,
		bldr_manifest.BuildType_DEV,
		platformID,
		rev,
	)
	stage, err := tb.Engine.StageWorldState(ctx)
	if err != nil {
		t.Fatalf("stage world state: %v", err)
	}
	t.Cleanup(stage.Release)
	var manifestRef *bldr_manifest.ManifestRef
	if err := stage.AccessWorldState(ctx, nil, func(cursor *bucket_lookup.Cursor) error {
		tx, blocks := cursor.BuildTransactionAtRef(nil, nil)
		blocks.SetBlock(bldr_manifest.NewManifest(meta, "entrypoint"), true)
		rootRef, _, err := tx.Write(ctx, true)
		if err != nil {
			return err
		}
		objectRef := cursor.GetRef().CloneVT()
		objectRef.RootRef = rootRef
		manifestRef = bldr_manifest.NewManifestRef(meta, objectRef)
		return nil
	}); err != nil {
		t.Fatalf("write manifest block: %v", err)
	}

	// Write the immutable manifest object and link it under plugin-host.
	key := bldr_manifest.NewManifestArtifactKey(manifestRef.GetManifestRef())
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("new transaction: %v", err)
	}
	defer tx.Discard()
	if _, _, err := bldr_manifest_world.SetManifest(ctx, tx, "", key, manifestRef.GetManifestRef()); err != nil {
		t.Fatalf("set manifest: %v", err)
	}
	if err := tx.SetGraphQuad(ctx, bldr_manifest_world.NewManifestQuad(defaultPluginHostObjectKey, key, pluginID)); err != nil {
		t.Fatalf("link manifest quad: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit manifest: %v", err)
	}
	return key
}

// TestSelectRollbackTargetsAndPinSelection checks multi-platform predecessor
// selection, platform filtering, unpinned errors, and latest-per-platform pins.
func TestSelectRollbackTargetsAndPinSelection(t *testing.T) {
	// Build a World testbed with two platforms and two revisions each.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatalf("testbed.Default: %v", err)
	}
	t.Cleanup(tb.Release)
	// Create the plugin-host manifest store before linking artifacts to it.
	initTx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("init tx: %v", err)
	}
	if _, err := bldr_manifest_world.CreateManifestStore(ctx, initTx, defaultPluginHostObjectKey); err != nil {
		initTx.Discard()
		t.Fatalf("create manifest store: %v", err)
	}
	if err := initTx.Commit(ctx); err != nil {
		t.Fatalf("commit manifest store: %v", err)
	}

	pluginID := "glados-core"
	darwinRev1 := putTestPluginArtifact(t, ctx, tb, pluginID, "darwin/arm64", 1)
	darwinRev2 := putTestPluginArtifact(t, ctx, tb, pluginID, "darwin/arm64", 2)
	linuxRev1 := putTestPluginArtifact(t, ctx, tb, pluginID, "linux/amd64", 1)
	linuxRev2 := putTestPluginArtifact(t, ctx, tb, pluginID, "linux/amd64", 2)

	// readWS opens a fresh read transaction against the latest committed state.
	readWS := func() world.WorldState {
		t.Helper()
		tx, err := tb.Engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("read tx: %v", err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}

	// An unpinned plugin returns an actionable error.
	if _, err := selectRollbackTargets(ctx, readWS(), pluginID, ""); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("unpinned rollback err = %v, want not pinned", err)
	}

	// Latest-per-platform selection picks rev 2 for both platforms.
	latestKeys, err := selectLatestPlatformManifestKeys(ctx, readWS(), pluginID)
	if err != nil {
		t.Fatalf("selectLatestPlatformManifestKeys: %v", err)
	}
	if len(latestKeys) != 2 || latestKeys[0] != darwinRev2 || latestKeys[1] != linuxRev2 {
		t.Fatalf("latestKeys = %v, want [%s %s]", latestKeys, darwinRev2, linuxRev2)
	}

	// Install rev 1 then rev 2 for both platforms via InstallSpacePlugin.
	sender := tb.Volume.GetPeerID()
	install := func(key string) {
		t.Helper()
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("new tx: %v", err)
		}
		defer tx.Discard()
		if _, err := space_world_ops.InstallSpacePlugin(ctx, tx, sender, pluginID, key, time.Now()); err != nil {
			t.Fatalf("install %s: %v", key, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", key, err)
		}
	}
	install(darwinRev1)
	install(linuxRev1)

	// With only one pin per platform, rollback reports no retained predecessor.
	if _, err := selectRollbackTargets(ctx, readWS(), pluginID, ""); err == nil || !strings.Contains(err.Error(), "no retained predecessor") {
		t.Fatalf("single-pin rollback err = %v, want no retained predecessor", err)
	}

	// Deploy rev 2 for both platforms; rollback now targets rev 1 for both.
	install(darwinRev2)
	install(linuxRev2)
	targets, err := selectRollbackTargets(ctx, readWS(), pluginID, "")
	if err != nil {
		t.Fatalf("selectRollbackTargets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets len = %d, want 2 (%+v)", len(targets), targets)
	}

	// Filtering to darwin/arm64 returns only darwin's rev 2 -> rev 1 target.
	darwinTargets, err := selectRollbackTargets(ctx, readWS(), pluginID, "darwin/arm64")
	if err != nil {
		t.Fatalf("selectRollbackTargets darwin: %v", err)
	}
	if len(darwinTargets) != 1 || darwinTargets[0].fromRev != 2 || darwinTargets[0].toRev != 1 || darwinTargets[0].toKey != darwinRev1 {
		t.Fatalf("darwinTargets = %+v, want rev 2 -> rev 1 (%s)", darwinTargets, darwinRev1)
	}

	// Another member's prune unlinks linux rev 1 while the settings still
	// pin it. Rollback skips that pin instead of failing, so only darwin
	// keeps a target.
	unlinkTx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("unlink tx: %v", err)
	}
	if err := bldr_manifest_world.UnlinkManifest(ctx, unlinkTx, linuxRev1, defaultPluginHostObjectKey); err != nil {
		unlinkTx.Discard()
		t.Fatalf("unlink %s: %v", linuxRev1, err)
	}
	if err := unlinkTx.Commit(ctx); err != nil {
		t.Fatalf("commit unlink: %v", err)
	}
	unlinkTx.Discard()
	staleTargets, err := selectRollbackTargets(ctx, readWS(), pluginID, "")
	if err != nil {
		t.Fatalf("selectRollbackTargets with a pruned pin: %v", err)
	}
	if len(staleTargets) != 1 || staleTargets[0].toKey != darwinRev1 {
		t.Fatalf("staleTargets = %+v, want only darwin rev 2 -> rev 1 (%s)", staleTargets, darwinRev1)
	}
}
