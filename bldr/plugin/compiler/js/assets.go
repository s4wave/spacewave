//go:build !js

package bldr_plugin_compiler_js

import (
	"os"
	"path/filepath"

	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
)

// pruneStaleAssets removes from the assets directory what a build will not
// write again, so the manifest committed from it ships only this build's
// output. The compiler owns the whole directory: it holds the esbuild
// bundles, the Vite bundles and the web packages, and nothing else, so each
// build decides which of them it produces. A previous manifest's checkout
// seeds the directory, and the esbuild and Vite sub-manifests sync their
// directories over it, so those two stay when their build runs. The web
// packages directory never stays: the sub-manifests write every package the
// build provides into it again, and a package a manifest no longer provides
// must not outlive it there.
func pruneStaleAssets(outAssetsPath string, keepEsbuild, keepVite bool) error {
	// Take the entries the directory holds now.
	entries, err := os.ReadDir(outAssetsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	// Remove each entry the build does not write again.
	keep := map[string]bool{
		bldr_plugin_compiler.EsbuildAssetSubdir: keepEsbuild,
		bldr_plugin_compiler.ViteAssetSubdir:    keepVite,
	}
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(outAssetsPath, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
