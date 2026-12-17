package bldr_plugin_compiler_js

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/fastjson"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
)

// filterLiveProviderWebPkgs classifies each provided package on the live
// frontend path as either a node_modules package (built into /b/pkg/) or a
// project source package (served directly by the live Vite graph). Source
// packages are marked excluded so none of their files become manifest inputs,
// and node_modules packages with zero declared entrypoints discover their
// exported subpaths from package.json.
func filterLiveProviderWebPkgs(
	sourcePath string,
	webPkgs []*bldr_web_bundler.WebPkgRefConfig,
) ([]*bldr_web_bundler.WebPkgRefConfig, bool) {
	// Classify each package without mutating the caller's slice.
	out := make([]*bldr_web_bundler.WebPkgRefConfig, 0, len(webPkgs))
	hasNodeProviders := false
	for _, pkg := range webPkgs {
		cloned := pkg.CloneVT()
		if cloned.GetExclude() {
			out = append(out, cloned)
			continue
		}
		if isLiveSourceWebPkg(sourcePath, cloned.GetId()) {
			cloned.Exclude = true
			out = append(out, cloned)
			continue
		}
		if isBldrDistWebPkg(cloned.GetId()) {
			out = append(out, cloned)
			continue
		}

		// Discover literal JS subpaths from package.json when no entrypoints are declared.
		hasNodeProviders = true
		if len(cloned.GetEntrypoints()) == 0 {
			cloned.Entrypoints = discoverNodeWebPkgEntrypoints(nodeWebPkgJSONPath(sourcePath, cloned.GetId()))
		}
		out = append(out, cloned)
	}
	return out, hasNodeProviders
}

// isBldrDistWebPkg reports whether id is a renderer package the Bldr dist
// provides.
func isBldrDistWebPkg(id string) bool {
	return slices.ContainsFunc(bldr_web_bundler.GetBldrDistWebPkgRefConfigs(), func(pkg *bldr_web_bundler.WebPkgRefConfig) bool {
		return pkg.GetId() == id
	})
}

// nodeWebPkgJSONPath returns the package.json path of id under the project's
// node_modules.
func nodeWebPkgJSONPath(sourcePath, id string) string {
	return filepath.Join(sourcePath, "node_modules", filepath.FromSlash(id), "package.json")
}

// isLiveSourceWebPkg reports whether the live Vite graph serves id from project
// source: the package is neither a Bldr dist package nor installed under
// node_modules. No plugin builds or provides such a package on the live
// frontend path, so a LookupWebPkg for it never resolves.
func isLiveSourceWebPkg(sourcePath, id string) bool {
	if isBldrDistWebPkg(id) {
		return false
	}
	_, err := os.Stat(nodeWebPkgJSONPath(sourcePath, id))
	return err != nil
}

// liveBoundWebPkgIDs returns the excluded package ids a live renderer binds
// through a provider plugin, dropping the source packages the live Vite graph
// serves at its own route.
func liveBoundWebPkgIDs(sourcePath string, excludedIDs map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(excludedIDs))
	for id := range excludedIDs {
		if !isLiveSourceWebPkg(sourcePath, id) {
			out[id] = struct{}{}
		}
	}
	return out
}

// discoverNodeWebPkgEntrypoints reads literal JS export subpaths from a
// node_modules package.json, falling back to "." when exports are absent.
func discoverNodeWebPkgEntrypoints(pkgJSONPath string) []*bldr_web_bundler.WebPkgEntrypoint {
	// Parse package.json with fastjson, falling back to the root entrypoint.
	raw, err := os.ReadFile(pkgJSONPath)
	if err != nil {
		return []*bldr_web_bundler.WebPkgEntrypoint{{Path: "."}}
	}
	val, err := fastjson.ParseBytes(raw)
	if err != nil {
		return []*bldr_web_bundler.WebPkgEntrypoint{{Path: "."}}
	}
	exportsObj := val.GetObject("exports")
	if exportsObj == nil {
		return []*bldr_web_bundler.WebPkgEntrypoint{{Path: "."}}
	}

	// Collect literal JS subpath keys, skipping wildcards, package.json, and CSS.
	var keys []string
	exportsObj.Visit(func(keyBytes []byte, _ *fastjson.Value) {
		key := string(keyBytes)
		if key != "." && !strings.HasPrefix(key, "./") {
			return
		}
		if strings.Contains(key, "*") || key == "./package.json" || strings.HasSuffix(key, ".css") {
			return
		}
		keys = append(keys, key)
	})
	if len(keys) == 0 {
		return []*bldr_web_bundler.WebPkgEntrypoint{{Path: "."}}
	}
	slices.Sort(keys)
	out := make([]*bldr_web_bundler.WebPkgEntrypoint, 0, len(keys))
	for _, key := range keys {
		out = append(out, &bldr_web_bundler.WebPkgEntrypoint{Path: key})
	}
	return out
}
