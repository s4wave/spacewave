package esbuild

import (
	"path"
	"slices"
	"strings"

	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	external "github.com/s4wave/spacewave/bldr/web/pkg/external"
)

// hostModules maps the names a Space app imports from its host to the modules
// of the shared @s4wave/web package that implement them. The names are the
// contract with app authors. The modules may move.
var hostModules = map[string]string{
	"@s4wave/ui":     "@s4wave/web/app-view/kit.js",
	"spacewave/view": "@s4wave/web/app-view/index.js",
}

// hostPackage returns the web package that serves the shared package or module
// name id.
func hostPackage(id string) string {
	if module, ok := hostModules[id]; ok {
		id, _, _ = web_pkg.CheckStripWebPkgIdPrefix(module)
	}
	return id
}

// hostImport returns the specifier that a page resolves to the shared module
// that source code imports as specifier. The page's import map binds the
// packages Bldr ships by their own names and every other package under
// web_pkg.ImportSpecifierPrefix, where a source file is served as .mjs.
func hostImport(specifier string) string {
	// Find the package that serves the module.
	if module, ok := hostModules[specifier]; ok {
		specifier = module
	}
	id, subpath, err := web_pkg.CheckStripWebPkgIdPrefix(specifier)
	if err != nil || slices.Contains(external.BldrExternal, id) {
		return specifier
	}

	// Name the file the host serves for the module.
	switch ext := path.Ext(subpath); ext {
	case ".js", ".mjs", ".jsx", ".ts", ".tsx":
		subpath = strings.TrimSuffix(subpath, ext)
	}
	if subpath == "" {
		subpath = "index"
	}
	return web_pkg.ImportSpecifierPrefix + id + "/" + subpath + ".mjs"
}
