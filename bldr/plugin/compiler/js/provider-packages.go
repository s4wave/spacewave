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
	// Collect Bldr dist package IDs so renderer packages stay provided.
	distIDs := make(map[string]struct{})
	for _, distPkg := range bldr_web_bundler.GetBldrDistWebPkgRefConfigs() {
		distIDs[distPkg.GetId()] = struct{}{}
	}

	// Classify each package without mutating the caller's slice.
	out := make([]*bldr_web_bundler.WebPkgRefConfig, 0, len(webPkgs))
	hasNodeProviders := false
	for _, pkg := range webPkgs {
		cloned := pkg.CloneVT()
		if cloned.GetExclude() {
			out = append(out, cloned)
			continue
		}
		if _, isDist := distIDs[cloned.GetId()]; isDist {
			out = append(out, cloned)
			continue
		}

		// Check whether the package exists in node_modules; otherwise it is a
		// project source package served by the live Vite graph.
		pkgJSONPath := filepath.Join(sourcePath, "node_modules", filepath.FromSlash(cloned.GetId()), "package.json")
		if _, err := os.Stat(pkgJSONPath); err != nil {
			cloned.Exclude = true
			out = append(out, cloned)
			continue
		}

		// Discover literal JS subpaths from package.json when no entrypoints are declared.
		hasNodeProviders = true
		if len(cloned.GetEntrypoints()) == 0 {
			cloned.Entrypoints = discoverNodeWebPkgEntrypoints(pkgJSONPath)
		}
		out = append(out, cloned)
	}
	return out, hasNodeProviders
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
