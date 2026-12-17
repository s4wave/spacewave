//go:build !js

package bldr_web_plugin_compiler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6/osfs"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/bldr/testbed"
	"github.com/s4wave/spacewave/bldr/util/gocompiler"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// TestElectronRedistComposeMatchesDiskCommit verifies that storing an Electron
// bundle with executable bits, symlinks, and signature files in the build world
// and merging it by reference produces a bit-for-bit identical DistFsRef to a
// direct single-pass CommitManifestWithPaths.
func TestElectronRedistComposeMatchesDiskCommit(t *testing.T) {
	// Fix SOURCE_DATE_EPOCH so both builds stamp identical UnixFS inode times.
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	ctx, err := bldr_manifest_builder.WithManifestCommitTimestampFromEnvironment(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// Start an in-memory bldr world testbed.
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.BuildTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	worldEng := world.NewBusEngine(ctx, tb.GetBus(), tb.GetWorldEngineID())

	// Build a fake macOS .app bundle tree carrying executable bits, symlinks,
	// and _CodeSignature/CodeResources alongside app.asar and the web binary.
	populateElectronApp := func(t *testing.T, electronDir string) {
		t.Helper()
		appDir := filepath.Join(electronDir, "Spacewave.app", "Contents")
		dirs := []string{
			filepath.Join(appDir, "MacOS"),
			filepath.Join(appDir, "Frameworks", "Electron Framework.framework", "Versions", "A"),
			filepath.Join(appDir, "Resources"),
			filepath.Join(appDir, "_CodeSignature"),
		}
		for _, dir := range dirs {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		files := []struct {
			rel  string
			data string
			mode os.FileMode
		}{
			{"Spacewave.app/Contents/MacOS/Spacewave", "#!/bin/sh\necho spacewave\n", 0o755},
			{"Spacewave.app/Contents/Info.plist", "<plist><dict><key>CFBundleName</key><string>Spacewave</string></dict></plist>", 0o644},
			{"Spacewave.app/Contents/_CodeSignature/CodeResources", "<plist><dict><key>files2</key><dict/></dict></plist>", 0o644},
			{"Spacewave.app/Contents/Frameworks/Electron Framework.framework/Versions/A/Electron Framework", "macho-signed-bytes", 0o755},
			{".bldr-branding", "Spacewave", 0o644},
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(electronDir, f.rel), []byte(f.data), f.mode); err != nil {
				t.Fatal(err)
			}
		}
		currentLink := filepath.Join(appDir, "Frameworks", "Electron Framework.framework", "Versions", "Current")
		if err := os.Symlink("A", currentLink); err != nil {
			t.Fatal(err)
		}
	}

	// Prepare the baseline full dist directory (web + app.asar + electron/).
	baselineDist := t.TempDir()
	if err := os.WriteFile(filepath.Join(baselineDist, "web"), []byte("web-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baselineDist, "app.asar"), []byte("asar-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	baselineElectron := filepath.Join(baselineDist, electronRedistSubdir)
	if err := os.MkdirAll(baselineElectron, 0o755); err != nil {
		t.Fatal(err)
	}
	populateElectronApp(t, baselineElectron)

	// Prepare the staged Electron cache root and a separate local dist without electron/.
	stagingRoot := t.TempDir()
	stagingElectron := filepath.Join(stagingRoot, electronRedistSubdir)
	if err := os.MkdirAll(stagingElectron, 0o755); err != nil {
		t.Fatal(err)
	}
	populateElectronApp(t, stagingElectron)

	composedDist := t.TempDir()
	if err := os.WriteFile(filepath.Join(composedDist, "web"), []byte("web-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(composedDist, "app.asar"), []byte("asar-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build the common BuilderConfig for both commits.
	meta := bldr_manifest.NewManifestMeta("web", bldr_manifest.BuildType_DEV, "desktop/darwin/arm64", 6)
	builderConf := &bldr_manifest_builder.BuilderConfig{
		EngineId:       tb.GetWorldEngineID(),
		PeerId:         tb.GetVolume().GetPeerID().String(),
		ManifestMeta:   meta,
		SourcePath:     t.TempDir(),
		WorkingPath:    t.TempDir(),
		LinkObjectKeys: []string{tb.GetPluginHostObjKey()},
	}

	// Commit the baseline dist tree directly from disk.
	baseTx, err := worldEng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	baseManifest, _, err := builderConf.CommitManifestWithPaths(ctx, le, baseTx, meta, "web", baselineDist, "")
	if err != nil {
		baseTx.Discard()
		t.Fatal(err)
	}
	if err := baseTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Store the staged Electron redistributable once, look it back up, and compose
	// the plugin dist tree by reference.
	cacheObjKey := electronRedistCacheKeyPrefix + "test-key"
	storedDistRef, err := storeCachedElectronRedist(
		ctx, le, worldEng, builderConf, cacheObjKey, "desktop/darwin/arm64",
		"Spacewave.app/Contents/MacOS/Spacewave", stagingRoot,
	)
	if err != nil {
		t.Fatal(err)
	}
	lookedUpRef, lookedUpBin, ok, err := lookupCachedElectronRedist(ctx, le, worldEng, cacheObjKey)
	if err != nil || !ok {
		t.Fatalf("lookupCachedElectronRedist ok=%v err=%v", ok, err)
	}
	if lookedUpBin != "Spacewave.app/Contents/MacOS/Spacewave" {
		t.Fatalf("lookedUpBin = %q, want Spacewave.app/Contents/MacOS/Spacewave", lookedUpBin)
	}
	if !lookedUpRef.EqualVT(storedDistRef) {
		t.Fatalf("lookedUpRef = %v, want %v", lookedUpRef, storedDistRef)
	}

	// Commit the composed manifest using MergeDirectoryByRef.
	compTx, err := worldEng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	compManifest, compManifestRef, err := builderConf.CommitManifestWithWriters(
		ctx,
		le,
		compTx,
		meta,
		"web",
		func(ctx context.Context, bcs *block.Cursor, ts *timestamp.Timestamp) error {
			// Write local dist files, then attach the stored electron directory by ref.
			rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, ts)
			bcs.SetBlock(rootNode, true)
			distTree, treeErr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if treeErr != nil {
				return treeErr
			}
			if copyErr := unixfs_block.CopyBillyFSToFSTree(ctx, osfs.New(composedDist), distTree, nil, ts); copyErr != nil {
				return copyErr
			}
			return unixfs_block.MergeDirectoryByRef(ctx, distTree, lookedUpRef, nil, ts)
		},
		nil,
	)
	if err != nil {
		compTx.Discard()
		t.Fatal(err)
	}
	if err := compTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify exact DistFsRef equality between baseline disk commit and composed commit.
	if !baseManifest.GetDistFsRef().EqualVT(compManifest.GetDistFsRef()) {
		t.Fatalf("composed DistFsRef %v != baseline DistFsRef %v", compManifest.GetDistFsRef(), baseManifest.GetDistFsRef())
	}

	// Check out the composed manifest and confirm executable mode, symlink, and signature survived.
	checkOutDir := t.TempDir()
	readTx, err := worldEng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer readTx.Discard()
	if _, err := builderConf.CheckoutManifest(
		ctx, le, readTx.AccessWorldState, compManifestRef, checkOutDir, "",
	); err != nil {
		t.Fatal(err)
	}
	checkedOutExec := filepath.Join(checkOutDir, "electron", "Spacewave.app", "Contents", "MacOS", "Spacewave")
	info, err := os.Stat(checkedOutExec)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit on Spacewave binary, got %o", info.Mode().Perm())
	}
	checkedOutLink := filepath.Join(checkOutDir, "electron", "Spacewave.app", "Contents", "Frameworks", "Electron Framework.framework", "Versions", "Current")
	linkTarget, err := os.Readlink(checkedOutLink)
	if err != nil {
		t.Fatal(err)
	}
	if linkTarget != "A" {
		t.Fatalf("symlink target = %q, want A", linkTarget)
	}
	sigData, err := os.ReadFile(filepath.Join(checkOutDir, "electron", "Spacewave.app", "Contents", "_CodeSignature", "CodeResources"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sigData) != "<plist><dict><key>files2</key><dict/></dict></plist>" {
		t.Fatalf("signature file mismatch: %q", string(sigData))
	}
}

// TestElectronRedistCacheKeyInvalidatesOnInputs verifies that version,
// platform, branding app name, icon content, signing environment, and commit
// timestamp each produce a distinct cache key.
func TestElectronRedistCacheKeyInvalidatesOnInputs(t *testing.T) {
	// Prepare a deterministic native platform and icon file.
	plat, err := bldr_platform.ParseNativePlatform("desktop/darwin/arm64")
	if err != nil {
		t.Fatal(err)
	}
	iconPath := filepath.Join(t.TempDir(), "icon.png")
	if err := os.WriteFile(iconPath, []byte("png-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gocompiler.MacOSSignIdentityEnv, "")
	t.Setenv(gocompiler.MacOSSignOptionsEnv, "")
	t.Setenv(gocompiler.MacOSSignEntitlementsEnv, "")

	// Compute the baseline cache key.
	baseKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "Spacewave", iconPath, plat, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Changing resolved Electron version invalidates the key.
	verKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.1+v45.0.1", "desktop/darwin/arm64", "Spacewave", iconPath, plat, nil)
	if err != nil || verKey == baseKey {
		t.Fatalf("version change must change key: base=%s got=%s err=%v", baseKey, verKey, err)
	}

	// Changing app name invalidates the key.
	appKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "OtherApp", iconPath, plat, nil)
	if err != nil || appKey == baseKey {
		t.Fatalf("appName change must change key: base=%s got=%s err=%v", baseKey, appKey, err)
	}

	// Changing icon bytes at the same path invalidates the key.
	if err := os.WriteFile(iconPath, []byte("png-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	iconKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "Spacewave", iconPath, plat, nil)
	if err != nil || iconKey == baseKey {
		t.Fatalf("icon content change must change key: base=%s got=%s err=%v", baseKey, iconKey, err)
	}
	if err := os.WriteFile(iconPath, []byte("png-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Changing macOS signing identity invalidates the key.
	t.Setenv(gocompiler.MacOSSignIdentityEnv, "-")
	signKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "Spacewave", iconPath, plat, nil)
	if err != nil || signKey == baseKey {
		t.Fatalf("signing env change must change key: base=%s got=%s err=%v", baseKey, signKey, err)
	}
	t.Setenv(gocompiler.MacOSSignIdentityEnv, "")

	// Setting SOURCE_DATE_EPOCH timestamp invalidates the key.
	tsKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "Spacewave", iconPath, plat, &timestamp.Timestamp{Seconds: 1700000000})
	if err != nil || tsKey == baseKey {
		t.Fatalf("commit timestamp change must change key: base=%s got=%s err=%v", baseKey, tsKey, err)
	}

	// Verify contexts without SOURCE_DATE_EPOCH leave the fixed commit timestamp nil
	// so dev rebuilds share one cache key across invocations.
	if got := bldr_manifest_builder.FixedManifestCommitTimestamp(context.Background()); got != nil {
		t.Fatalf("FixedManifestCommitTimestamp(Background) = %v, want nil", got)
	}

	// Restoring all inputs reproduces the exact baseline key.
	sameKey, err := electronRedistCacheKey("electron@^45.0.0", "45.0.0+v45.0.0", "desktop/darwin/arm64", "Spacewave", iconPath, plat, nil)
	if err != nil || sameKey != baseKey {
		t.Fatalf("identical inputs must reproduce key: base=%s got=%s err=%v", baseKey, sameKey, err)
	}
}
