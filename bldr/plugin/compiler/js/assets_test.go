//go:build !js

package bldr_plugin_compiler_js

import (
	"os"
	"path/filepath"
	"testing"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
)

// TestPruneStaleAssets verifies that pruneStaleAssets removes web packages
// (including scoped packages), drops esbuild/vite subdirectories when not kept,
// and succeeds when the assets directory does not yet exist.
func TestPruneStaleAssets(t *testing.T) {
	// Missing directory is a no-op.
	missing := filepath.Join(t.TempDir(), "missing")
	if err := pruneStaleAssets(missing, false, false); err != nil {
		t.Fatalf("prune missing dir: %v", err)
	}

	// Populate esbuild, vite, scoped web-pkgs, and an unknown stale entry.
	assets := t.TempDir()
	files := []string{
		filepath.Join(bldr_plugin_compiler.EsbuildAssetSubdir, "be", "index.mjs"),
		filepath.Join(bldr_plugin_compiler.ViteAssetSubdir, "b", "be", "index.mjs"),
		filepath.Join(bldr_plugin.PluginAssetsWebPkgsDir, "@s4wave", "web", "index.mjs"),
		filepath.Join(bldr_plugin.PluginAssetsWebPkgsDir, "react", "index.mjs"),
		filepath.Join("stale-extra", "old.txt"),
	}
	for _, rel := range files {
		full := filepath.Join(assets, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Keeping only esbuild drops vite (including v/b/be), web-pkgs, and extras.
	if err := pruneStaleAssets(assets, true, false); err != nil {
		t.Fatalf("pruneStaleAssets: %v", err)
	}
	if _, err := os.Stat(filepath.Join(assets, bldr_plugin_compiler.EsbuildAssetSubdir, "be", "index.mjs")); err != nil {
		t.Fatalf("expected esbuild dir to remain: %v", err)
	}
	for _, gone := range []string{
		bldr_plugin_compiler.ViteAssetSubdir,
		bldr_plugin.PluginAssetsWebPkgsDir,
		"stale-extra",
	} {
		if _, err := os.Stat(filepath.Join(assets, gone)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", gone, err)
		}
	}
}
