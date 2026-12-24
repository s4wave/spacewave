// Package plugin_assets_webpkg finds which mounted plugin serves each web
// package, for a web server that serves plugin assets without running the
// plugins that would register their packages.
package plugin_assets_webpkg

import (
	"context"
	"io/fs"
	"path"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	web_pkg_external "github.com/s4wave/spacewave/bldr/web/pkg/external"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// Routes maps web package IDs to the URL prefixes that serve them.
type Routes struct {
	// DefaultBase is the prefix for a package that no artifact lists. It is
	// empty when there is no default artifact.
	DefaultBase string
	// Bases maps each listed package ID to the prefix of the first artifact
	// that holds it.
	Bases map[string]string
}

// Resolve lists the web packages of artifactIDs, whose assets the caller has
// mounted. An earlier artifact wins a package that several hold. The first
// artifact supplies DefaultBase, and an empty ID stands for a missing plugin.
func Resolve(ctx context.Context, b bus.Bus, artifactIDs ...string) (*Routes, error) {
	routes := &Routes{Bases: make(map[string]string)}
	for i, artifactID := range artifactIDs {
		// Skip a missing plugin, which leaves DefaultBase empty when it is the first.
		if artifactID == "" {
			continue
		}
		base := bldr_plugin.PluginAssetsHttpPrefix + artifactID + "/" + bldr_plugin.PluginAssetsWebPkgsDir + "/"
		if i == 0 {
			routes.DefaultBase = base
		}

		// Route each package that no earlier artifact holds.
		pkgIDs, err := listPackages(ctx, b, artifactID)
		if err != nil {
			return nil, errors.Wrapf(err, "list %s web packages", artifactID)
		}
		for _, pkgID := range pkgIDs {
			if _, ok := routes.Bases[pkgID]; !ok {
				routes.Bases[pkgID] = base
			}
		}
	}
	return routes, nil
}

// Base returns the prefix that serves the package file at pkgPath, a path such
// as "@scope/name/file.mjs".
func (r *Routes) Base(pkgPath string) string {
	// A scoped package ID spans the first two path segments.
	pkgID, rest, _ := strings.Cut(pkgPath, "/")
	if strings.HasPrefix(pkgID, "@") {
		name, _, _ := strings.Cut(rest, "/")
		pkgID += "/" + name
	}

	// Fall back to the default artifact for a package that no artifact lists.
	if base, ok := r.Bases[pkgID]; ok {
		return base
	}
	return r.DefaultBase
}

// ImportMap returns the browser import map that loads shared and emitted
// packages from their pinned prefixes, or nil when there is no default artifact.
func (r *Routes) ImportMap() map[string]string {
	// Without a default artifact the page keeps the import map it was built with.
	if r == nil || r.DefaultBase == "" {
		return nil
	}

	// Send every package to the default artifact, then give a package that
	// another artifact holds its own longer prefix, which the browser prefers.
	imports := web_pkg_external.BldrDistImportMap(r.DefaultBase)
	imports["bldr-web-pkg/"] = r.DefaultBase
	for pkgID, base := range r.Bases {
		if base != r.DefaultBase {
			imports["bldr-web-pkg/"+pkgID+"/"] = base + pkgID + "/"
		}
	}
	return imports
}

// listPackages lists the web packages in a mounted assets artifact: each
// entry of its web packages directory, and each entry of a scope directory
// such as @pierre. An artifact without the directory holds no packages.
func listPackages(ctx context.Context, b bus.Bus, artifactID string) ([]string, error) {
	// Open the artifact's assets filesystem while its mount is held.
	access, accessRef, err := unixfs_access.ExAccessUnixFS(ctx, b, bldr_plugin.PluginAssetsFsId(artifactID), true, nil)
	if err != nil {
		return nil, err
	}
	if accessRef == nil {
		return nil, errors.Wrap(unixfs_errors.ErrFsNotFound, artifactID)
	}
	defer accessRef.Release()
	handle, releaseHandle, err := access(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()
	fsys := unixfs_iofs.NewFS(ctx, handle)

	// Read the package directory and one level below each scope.
	entries, err := fs.ReadDir(fsys, bldr_plugin.PluginAssetsWebPkgsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pkgIDs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "@") {
			pkgIDs = append(pkgIDs, name)
			continue
		}
		scoped, err := fs.ReadDir(fsys, path.Join(bldr_plugin.PluginAssetsWebPkgsDir, name))
		if err != nil {
			return nil, err
		}
		for _, pkg := range scoped {
			if pkg.IsDir() {
				pkgIDs = append(pkgIDs, name+"/"+pkg.Name())
			}
		}
	}
	return pkgIDs, nil
}
