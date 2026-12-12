//go:build !js

package bldr_project_validate

import (
	"io/fs"

	"github.com/pkg/errors"
	bldr_plugin_compiler_js "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
)

// SpaceAppBackendEntryPath is the virtual backend entrypoint synthesized for a
// two-file Space app folder.
const SpaceAppBackendEntryPath = ".spacewave-app-backend.ts"

// SpaceAppViewEntryPath is the virtual frontend entrypoint synthesized for a
// two-file Space app folder to apply its build-compiled stylesheet scope.
const SpaceAppViewEntryPath = ".spacewave-app-view.tsx"

// SpaceAppBackendSource is the generated text entrypoint that registers what
// app.ts exports without evaluating app.ts during the build.
const SpaceAppBackendSource = "import { defineAppPlugin } from 'spacewave/app/plugin'\n" +
	"import app from './app'\n" +
	"export default defineAppPlugin(app, './" + SpaceAppViewEntryPath + "')\n"

// IsSpaceAppFolder reports whether fsys should be admitted on the two-file
// Space app path rather than as a bldr.star or bldr.yaml project.
func IsSpaceAppFolder(fsys fs.FS) (bool, error) {
	// Folders with a project file always build on their existing path.
	for _, projectName := range []string{"bldr.star", "bldr.yaml"} {
		if exists, err := fileExists(fsys, projectName); err != nil {
			return false, err
		} else if exists {
			return false, nil
		}
	}

	// Admit folders that contain app.ts or view.tsx at the root.
	hasApp, err := fileExists(fsys, "app.ts")
	if err != nil {
		return false, err
	}
	hasView, err := fileExists(fsys, "view.tsx")
	if err != nil {
		return false, err
	}
	return hasApp || hasView, nil
}

// ValidateSpaceApp checks a two-file Space app folder without executing any
// project code and derives its in-memory JavaScript plugin configuration.
func ValidateSpaceApp(fsys fs.FS, manifestID string) (*bldr_plugin_compiler_js.Config, *Validation, error) {
	// Require both app.ts and view.tsx at the folder root.
	v := &Validation{}
	hasApp, err := fileExists(fsys, "app.ts")
	if err != nil {
		return nil, nil, err
	}
	hasView, err := fileExists(fsys, "view.tsx")
	if err != nil {
		return nil, nil, err
	}
	if !hasApp {
		v.refuse(RefusalKind_REFUSAL_KIND_CONFIG, "The folder is missing app.ts. Add app.ts to declare the app's collections, queries, and mutations.")
	}
	if !hasView {
		v.refuse(RefusalKind_REFUSAL_KIND_CONFIG, "The folder is missing view.tsx. Add view.tsx to draw the app's view.")
	}

	// Refuse root build configs, stray bun.lock without package.json, lifecycle scripts, and unpinned deps.
	if err := v.checkRootFiles(fsys); err != nil {
		return nil, nil, err
	}
	hasPkg, err := fileExists(fsys, "package.json")
	if err != nil {
		return nil, nil, err
	}
	hasLock, err := fileExists(fsys, "bun.lock")
	if err != nil {
		return nil, nil, err
	}
	if hasLock && !hasPkg {
		v.refuse(RefusalKind_REFUSAL_KIND_CONFIG, "The folder has bun.lock without package.json. Add package.json or remove bun.lock.")
	}
	if err := v.checkPackage(fsys); err != nil {
		return nil, nil, err
	}
	if len(v.Refusals) != 0 {
		return nil, v, nil
	}

	// Derive the in-memory two-module JS plugin configuration.
	conf := &bldr_plugin_compiler_js.Config{
		WebPluginId: "web",
		WebPkgs: []*bldr_web_bundler.WebPkgRefConfig{
			{Id: "@s4wave/web", Exclude: true},
			{Id: "@s4wave/ui", Exclude: true},
			{Id: "spacewave/view", Exclude: true},
			{Id: "sonner", Exclude: true},
		},
		Modules: []*bldr_plugin_compiler_js.JsModule{
			{
				Kind:       bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_BACKEND,
				Path:       "./" + SpaceAppBackendEntryPath,
				Entrypoint: true,
			},
			{
				Kind: bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_FRONTEND,
				Path: "./" + SpaceAppViewEntryPath,
			},
		},
	}
	v.Plugins = append(v.Plugins, &Plugin{
		ManifestId: manifestID,
		Modules: []*Module{
			{Kind: bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_BACKEND, Path: "./" + SpaceAppBackendEntryPath},
			{Kind: bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_FRONTEND, Path: "./" + SpaceAppViewEntryPath},
		},
	})
	return conf, v, nil
}

// fileExists checks whether a regular file exists at name inside fsys.
func fileExists(fsys fs.FS, name string) (bool, error) {
	info, err := fs.Stat(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.Wrap(err, "stat "+name)
	}
	return !info.IsDir(), nil
}
