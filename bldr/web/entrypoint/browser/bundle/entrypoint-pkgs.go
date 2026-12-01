//go:build !js

package entrypoint_browser_bundle

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	web_entrypoint_index "github.com/s4wave/spacewave/bldr/web/entrypoint/index"
	"github.com/sirupsen/logrus"
)

// EntrypointHashPlaceholder is the path segment a staged web package tree
// embeds where the release's content-derived directory name will go. It is
// not a base32 digest, so substituting the directory name cannot collide with
// a name the hash itself would produce.
const EntrypointHashPlaceholder = "BLDR_ENTRYPOINT_HASH_PLACEHOLDER"

// PreparedWebPkgs is a web package tree already written under the entrypoint
// directory for one content hash. BuildBrowserBundle uses it instead of
// building packages again.
type PreparedWebPkgs struct {
	// ImportMap maps logical specifiers to URLs under the entrypoint hash.
	ImportMap web_entrypoint_index.ImportMap
	// ReactVersion is the React version of the staged Development React build.
	ReactVersion string
}

// StageEntrypointWebPkgs builds the release web packages into dir. Their URLs
// embed EntrypointHashPlaceholder. The caller hashes dir, then calls
// BindEntrypointWebPkgs with the directory name.
func StageEntrypointWebPkgs(
	ctx context.Context,
	le *logrus.Entry,
	stateDir, bldrDistRoot, dir string,
	minify, sourcemaps bool,
) (web_entrypoint_index.ImportMap, string, error) {
	// Parse the platform the shared packages are built for.
	plat, err := bldr_platform.ParseNativePlatform("desktop/linux/amd64")
	if err != nil {
		return web_entrypoint_index.ImportMap{}, "", err
	}

	// Read the React version from the installed dist dependencies.
	buildPkgsDir, err := EnsureBldrDistDepsInstall(ctx, le, stateDir, bldrDistRoot)
	if err != nil {
		return web_entrypoint_index.ImportMap{}, "", err
	}
	reactVersion, err := readReactVersion(buildPkgsDir)
	if err != nil {
		return web_entrypoint_index.ImportMap{}, "", err
	}

	// Build production packages and Development React under the placeholder.
	importMap, err := BuildWebPkgsBundle(
		ctx,
		le,
		stateDir,
		plat,
		bldrDistRoot,
		dir,
		"/entrypoint/"+EntrypointHashPlaceholder,
		filepath.Join(dir, ReactDevDir),
		minify,
		sourcemaps,
		false,
	)
	if err != nil {
		return web_entrypoint_index.ImportMap{}, "", err
	}
	return importMap, reactVersion, nil
}

// BindEntrypointWebPkgs substitutes hash for the staging placeholder in dir
// and importMap, and rewrites the Development React file list so it matches
// the substituted bytes.
func BindEntrypointWebPkgs(dir, hash string, importMap web_entrypoint_index.ImportMap) (web_entrypoint_index.ImportMap, error) {
	// Reject a hash that still contains the placeholder, which would leave
	// staged URLs unbound.
	if hash == "" || strings.Contains(hash, EntrypointHashPlaceholder) {
		return web_entrypoint_index.ImportMap{}, errors.Errorf("entrypoint hash %q cannot replace the staging placeholder", hash)
	}

	// Substitute the directory name in every staged file.
	if err := replaceEntrypointHashPlaceholder(dir, hash); err != nil {
		return web_entrypoint_index.ImportMap{}, err
	}

	// Substitute the directory name in the import map the renderer embeds.
	bound := importMap
	if importMap.Imports != nil {
		bound.Imports = make(map[string]string, len(importMap.Imports))
		for spec, url := range importMap.Imports {
			bound.Imports[spec] = strings.ReplaceAll(url, EntrypointHashPlaceholder, hash)
		}
	}

	// Refresh the Development React list after substitution, so its hashes
	// match the bytes the browser will fetch.
	reactDev := filepath.Join(dir, ReactDevDir)
	info, err := os.Stat(reactDev)
	if os.IsNotExist(err) {
		return bound, nil
	}
	if err != nil {
		return web_entrypoint_index.ImportMap{}, err
	}
	if info.IsDir() {
		if err := writeReactDevFileList(reactDev); err != nil {
			return web_entrypoint_index.ImportMap{}, err
		}
	}
	return bound, nil
}

// replaceEntrypointHashPlaceholder substitutes hash for the staging
// placeholder in every regular file under dir.
func replaceEntrypointHashPlaceholder(dir, hash string) error {
	// Open the staged tree before substituting the directory name.
	placeholder := []byte(EntrypointHashPlaceholder)
	replacement := []byte(hash)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	// Walk the root so a symlink cannot escape the staged tree.
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		// Skip directories and stop on a walk error.
		if err != nil || !d.Type().IsRegular() {
			return err
		}

		// Leave a file that does not embed the placeholder unchanged.
		data, err := fs.ReadFile(root.FS(), name)
		if err != nil {
			return err
		}
		if !bytes.Contains(data, placeholder) {
			return nil
		}

		// Substitute the directory name and keep the file mode.
		info, err := d.Info()
		if err != nil {
			return err
		}
		return root.WriteFile(name, bytes.ReplaceAll(data, placeholder, replacement), info.Mode().Perm())
	})
}
