//go:build !js

package bldr_plugin_compiler_js_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_manifest_builder_controller "github.com/s4wave/spacewave/bldr/manifest/builder/controller"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
	bldr_plugin_compiler_js "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	"github.com/s4wave/spacewave/bldr/testbed"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	bldr_web_bundler_vite_compiler "github.com/s4wave/spacewave/bldr/web/bundler/vite/compiler"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// TestPluginCompilerJsComposedAssetsEqualDiskRoundTrip builds one JS plugin
// with a fixed SOURCE_DATE_EPOCH and asserts that its store-composed
// AssetsFsRef equals the AssetsFsRef produced by checking the vite
// sub-manifest out to disk, moving bldr-web-pkgs into place, and committing
// from disk.
func TestPluginCompilerJsComposedAssetsEqualDiskRoundTrip(t *testing.T) {
	// Fix the manifest commit timestamp so both composition paths stamp the
	// same mod_time on every FSNode.
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	ctx, ctxCancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer ctxCancel()
	le := logrus.NewEntry(logrus.New())

	// Build a testbed with the JS compiler, manifest builder, and Vite compiler.
	tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	b := tb.GetBus()
	tb.AddFactory(bldr_plugin_compiler_js.NewFactory(b))
	tb.AddFactory(bldr_manifest_builder_controller.NewFactory(b))
	tb.AddFactory(bldr_web_bundler_vite_compiler.NewFactory(b))

	// Create a working path inside the repo so Vite resolves node_modules.
	testDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workingPath, err := os.MkdirTemp(testDir, ".test-compose-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workingPath) })
	distSrcPath := filepath.Join(testDir, "../../../..")

	// Configure a JS plugin that builds both a Vite module bundle and a web package.
	jsCompilerConf, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(
		1,
		&bldr_plugin_compiler_js.Config{
			WebPkgs: []*bldr_web_bundler.WebPkgRefConfig{{Id: "sonner"}},
			Modules: []*bldr_plugin_compiler_js.JsModule{{
				Kind:       bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_BACKEND,
				Path:       "./bldr/plugin/host/wazero-quickjs/plugin-quickjs_test.ts",
				Entrypoint: true,
			}},
		},
	), false)
	if err != nil {
		t.Fatal(err)
	}

	// Run the real JS plugin builder (store-composed assets path).
	manifestMeta := bldr_manifest.NewManifestMeta("test-compose-plugin", bldr_manifest.BuildType_DEV, bldr_platform.PlatformID_JS, 1)
	builderConfig := &bldr_manifest_builder.BuilderConfig{
		ProjectId:      "test-compose-plugin",
		ManifestMeta:   manifestMeta,
		EngineId:       tb.GetWorldEngineID(),
		PeerId:         tb.GetVolume().GetPeerID().String(),
		LinkObjectKeys: []string{tb.GetPluginHostObjKey()},
		DistSourcePath: distSrcPath,
		WorkingPath:    workingPath,
		SourcePath:     distSrcPath,
	}
	ctrlConf := bldr_manifest_builder_controller.NewConfig(
		builderConfig,
		jsCompilerConf,
		nil,
		true,
		nil,
	)
	builderCtrl, _, ctrlRef, err := loader.WaitExecControllerRunningTyped[*bldr_manifest_builder_controller.Controller](
		ctx,
		b,
		resolver.NewLoadControllerWithConfig(ctrlConf),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlRef.Release()
	composedResult, err := builderCtrl.GetResultPromise().Await(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the compiler did not check out sub-manifest assets into workingPath/assets.
	diskWorkingAssets := filepath.Join(workingPath, "assets")
	workingEntries, err := os.ReadDir(diskWorkingAssets)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(workingEntries) != 0 {
		t.Fatalf("expected workingPath/assets to stay empty without disk checkout, found %d entries", len(workingEntries))
	}

	// Locate the stored vite sub-manifest result and run the old disk
	// checkout + CopyRecursive + CleanDir + CommitManifestWithPaths path.
	viteSubResult := composedResult.GetSubManifestResults()["vite"]
	if viteSubResult == nil {
		t.Fatal("missing vite sub-manifest result on composed build")
	}
	diskAssetsDir := t.TempDir()
	diskViteDir := filepath.Join(diskAssetsDir, bldr_plugin_compiler.ViteAssetSubdir)
	if _, err := bldr_manifest_world.CheckoutManifest(
		ctx,
		le,
		tb.GetWorldEngine().AccessWorldState,
		viteSubResult.GetManifestRef().GetManifestRef(),
		"",
		diskViteDir,
		unixfs_sync.DeleteMode_DeleteMode_DURING,
		nil,
		nil,
	); err != nil {
		t.Fatal(err)
	}
	// Move v/bldr-web-pkgs to bldr-web-pkgs preserving the sub-manifest's
	// directory modes (matching what BuildAndCheckoutSubManifest produces under
	// a standard 0022 umask while remaining insensitive to host POSIX ACLs).
	diskWebPkgsDir := filepath.Join(diskAssetsDir, bldr_plugin.PluginAssetsWebPkgsDir)
	diskSubWebPkgsDir := filepath.Join(diskViteDir, bldr_plugin.PluginAssetsWebPkgsDir)
	if err := os.Rename(diskSubWebPkgsDir, diskWebPkgsDir); err != nil {
		t.Fatal(err)
	}

	// Commit the disk round-trip assets tree with the same fixed timestamp.
	fixedCtx, err := bldr_manifest_builder.WithManifestCommitTimestampFromEnvironment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := tb.GetWorldEngine().NewTransaction(fixedCtx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	diskManifest, _, err := builderConfig.CommitManifestWithPaths(
		fixedCtx,
		le,
		tx,
		manifestMeta,
		composedResult.GetManifest().GetEntrypoint(),
		"",
		diskAssetsDir,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(fixedCtx); err != nil {
		t.Fatal(err)
	}

	// Assert the store-composed AssetsFsRef equals the disk round-trip AssetsFsRef.
	composedAssetsRef := composedResult.GetManifest().GetAssetsFsRef()
	diskAssetsRef := diskManifest.GetAssetsFsRef()
	if !composedAssetsRef.EqualVT(diskAssetsRef) {
		logAssetsTreeDiff(t, ctx, tb.GetWorldEngine(), composedAssetsRef, diskAssetsRef)
		t.Fatalf(
			"composed AssetsFsRef = %s, want disk round-trip AssetsFsRef = %s",
			composedAssetsRef.MarshalString(),
			diskAssetsRef.MarshalString(),
		)
	}
}

func logAssetsTreeDiff(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	gotRef, wantRef *block.BlockRef,
) {
	t.Helper()
	_, _ = world.AccessObject(ctx, eng.AccessWorldState, nil, func(bcs *block.Cursor) error {
		// Compare the two UnixFS roots recursively to identify the first differing node.
		var walk func(p string, a, b *block.BlockRef)
		walk = func(p string, a, b *block.BlockRef) {
			if a.EqualVT(b) {
				return
			}
			acs := bcs.DetachTransaction()
			acs.SetRefAtCursor(a, true)
			at, errA := unixfs_block.NewFSTree(ctx, acs, unixfs_block.NodeType_NodeType_UNKNOWN)
			bcs2 := bcs.DetachTransaction()
			bcs2.SetRefAtCursor(b, true)
			bt, errB := unixfs_block.NewFSTree(ctx, bcs2, unixfs_block.NodeType_NodeType_UNKNOWN)
			if errA != nil || errB != nil {
				t.Logf("diff %s: errA=%v errB=%v", p, errA, errB)
				return
			}
			an, bn := at.Snapshot(), bt.Snapshot()
			t.Logf(
				"diff %s: type=%v/%v perm=%o/%o mtime=%v/%v size=%d/%d dirents=%d/%d",
				p,
				an.GetNodeType(), bn.GetNodeType(),
				an.GetPermissions(), bn.GetPermissions(),
				an.GetModTime().AsTime().Unix(), bn.GetModTime().AsTime().Unix(),
				an.GetFile().GetTotalSize(), bn.GetFile().GetTotalSize(),
				len(an.GetDirectoryEntry()), len(bn.GetDirectoryEntry()),
			)
			bMap := make(map[string]*unixfs_block.Dirent, len(bn.GetDirectoryEntry()))
			for _, ent := range bn.GetDirectoryEntry() {
				bMap[ent.GetName()] = ent
			}
			for _, ent := range an.GetDirectoryEntry() {
				other := bMap[ent.GetName()]
				if other == nil {
					t.Logf("  only in composed: %s/%s", p, ent.GetName())
					continue
				}
				delete(bMap, ent.GetName())
				walk(p+"/"+ent.GetName(), ent.GetNodeRef(), other.GetNodeRef())
			}
			for name := range bMap {
				t.Logf("  only in disk: %s/%s", p, name)
			}
		}
		walk("", gotRef, wantRef)
		return nil
	})
}
