//go:build !js

package bldr_project_controller

import (
	"maps"
	"slices"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	go_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler/go"
	js_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	"github.com/sirupsen/logrus"
)

// resolveWebPkgDeps computes the webPkg dependency graph from manifest configs.
//
// Returns a map of consumer manifest ID -> sorted provider manifest IDs.
// A consumer is a manifest with excluded webPkgs. A provider is a
// manifest that declares the same webPkg ID without exclude.
func resolveWebPkgDeps(le *logrus.Entry, manifests map[string]*bldr_project.ManifestConfig) map[string][]string {
	// providers maps webPkg ID -> manifest ID that provides it.
	providers := make(map[string]string)

	// consumers maps manifest ID -> list of excluded webPkg IDs.
	consumers := make(map[string][]string)

	// Classify each manifest's web packages as providers or consumers, in order,
	// so two manifests that declare one package always resolve alike.
	for _, manifestID := range slices.Sorted(maps.Keys(manifests)) {
		for _, webPkg := range readCompilerWebPkgs(le, manifestID, manifests[manifestID].GetBuilder()) {
			pkgID := webPkg.GetId()
			if pkgID == "" {
				continue
			}
			if webPkg.GetExclude() {
				consumers[manifestID] = append(consumers[manifestID], pkgID)
			} else {
				providers[pkgID] = manifestID
			}
		}
	}

	// Resolve consumers to provider manifest IDs.
	result := make(map[string][]string)
	for consumerID, excludedPkgs := range consumers {
		var deps []string
		for _, pkgID := range excludedPkgs {
			providerID, ok := providers[pkgID]
			if ok && providerID != consumerID {
				deps = append(deps, providerID)
			}
		}
		if len(deps) != 0 {
			slices.Sort(deps)
			result[consumerID] = slices.Compact(deps)
		}
	}

	return result
}

// resolveProvidedWebPkgs returns the static web packages a manifest provides
// under its assets filesystem, sorted and deduplicated, or nil when none.
func resolveProvidedWebPkgs(le *logrus.Entry, manifestID string, builder *configset_proto.ControllerConfig) []*bldr_manifest.WebPkgAssets {
	// Collect non-excluded web package IDs declared by the compiler config.
	var pkgIDs []string
	for _, webPkg := range readCompilerWebPkgs(le, manifestID, builder) {
		pkgID := webPkg.GetId()
		if pkgID == "" || webPkg.GetExclude() {
			continue
		}
		pkgIDs = append(pkgIDs, pkgID)
	}
	if len(pkgIDs) == 0 {
		return nil
	}

	// Return one canonical WebPkgAssets entry under the standard web-pkgs dir.
	slices.Sort(pkgIDs)
	pkgIDs = slices.Compact(pkgIDs)
	return []*bldr_manifest.WebPkgAssets{{
		Path:   bldr_plugin.PluginAssetsWebPkgsDir,
		PkgIds: pkgIDs,
	}}
}

// findDepCycle returns a dependency path from id back to itself, or nil when
// id reaches no cycle through deps.
func findDepCycle(deps map[string][]string, id string) []string {
	visited := make(map[string]bool)
	var walk func(path []string) []string
	walk = func(path []string) []string {
		for _, dep := range deps[path[len(path)-1]] {
			if dep == id {
				return append(path, dep)
			}
			if visited[dep] {
				continue
			}
			visited[dep] = true
			if cycle := walk(append(path, dep)); cycle != nil {
				return cycle
			}
		}
		return nil
	}
	return walk([]string{id})
}

// readCompilerWebPkgs reads the web package refs declared by a compiler
// config, returning nil when the compiler is unknown or has none.
func readCompilerWebPkgs(le *logrus.Entry, manifestID string, builder *configset_proto.ControllerConfig) []*bldr_web_bundler.WebPkgRefConfig {
	switch builder.GetId() {
	case js_compiler.ConfigID:
		conf := &js_compiler.Config{}
		if unmarshalBuilderConfig(le, manifestID, "JS", builder.GetConfig(), conf) != nil {
			return nil
		}
		return conf.GetWebPkgs()
	case go_compiler.ConfigID:
		conf := &go_compiler.Config{}
		if unmarshalBuilderConfig(le, manifestID, "Go", builder.GetConfig(), conf) != nil {
			return nil
		}
		return conf.GetWebPkgs()
	default:
		return nil
	}
}

// compilerConfig is implemented by compiler configs that support both
// JSON and binary VT decoding.
type compilerConfig interface {
	// UnmarshalJSON decodes a JSON-encoded compiler config.
	UnmarshalJSON([]byte) error
	// UnmarshalVT decodes a protobuf-encoded compiler config.
	UnmarshalVT([]byte) error
}

// unmarshalBuilderConfig decodes builder config bytes as JSON or binary
// VT based on the leading byte. An empty payload is a no-op. Failures are
// logged, not returned: dep resolution is best effort.
func unmarshalBuilderConfig(le *logrus.Entry, manifestID, compilerName string, configData []byte, conf compilerConfig) error {
	// Empty config data leaves the compiler config untouched.
	if len(configData) == 0 {
		return nil
	}

	// Decode JSON or binary proto config depending on the first byte.
	var err error
	if configData[0] == '{' {
		err = conf.UnmarshalJSON(configData)
	} else {
		err = conf.UnmarshalVT(configData)
	}
	if err != nil {
		le.WithError(err).WithField("manifest-id", manifestID).
			Warnf("failed to unmarshal %s compiler config for webPkg dep resolution", compilerName)
	}
	return err
}
