//go:build !js

package bldr_plugin_compiler_js

import (
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// assetReadStatFS provides the minimal read and stat operations needed to
// hash frontend script entrypoints and verify frontend asset closure.
type assetReadStatFS interface {
	// ReadFile returns the full contents of the named slash-separated asset.
	ReadFile(name string) ([]byte, error)
	// Stat returns file metadata for the named slash-separated asset.
	Stat(name string) (fs.FileInfo, error)
}

// subManifestAssetsFS reads and stats composed plugin assets directly from
// stored sub-manifest trees without checking them out to disk.
type subManifestAssetsFS struct {
	// ctx bounds World reads made while resolving asset paths.
	ctx context.Context
	// le scopes manifest access logs.
	le *logrus.Entry
	// accessFunc opens read cursors against the build World.
	accessFunc world.AccessWorldStateFunc
	// subManifests holds the sub-manifests in composition order.
	subManifests []bldr_plugin_compiler.SubManifestAssets
	// fallbackDir is an optional on-disk assets directory for pre-build hooks.
	fallbackDir string
}

// newSubManifestAssetsFS constructs a read-only asset view over stored
// sub-manifests and an optional on-disk fallback directory.
func newSubManifestAssetsFS(
	ctx context.Context,
	le *logrus.Entry,
	accessFunc world.AccessWorldStateFunc,
	subManifests []bldr_plugin_compiler.SubManifestAssets,
	fallbackDir string,
) *subManifestAssetsFS {
	return &subManifestAssetsFS{
		ctx:          ctx,
		le:           le,
		accessFunc:   accessFunc,
		subManifests: subManifests,
		fallbackDir:  fallbackDir,
	}
}

// ReadFile returns the bytes of the named asset from the matching sub-manifest
// or fallback directory.
func (s *subManifestAssetsFS) ReadFile(name string) ([]byte, error) {
	// Search matching sub-manifests in reverse composition order so later
	// sub-manifests override earlier ones for bldr-web-pkgs.
	clean := path.Clean(name)
	for _, sub := range slices.Backward(s.subManifests) {
		relPath, ok := resolveSubManifestAssetPath(sub.AssetsSubdir, clean)
		if !ok || sub.ManifestRef == nil {
			continue
		}
		var data []byte
		var found bool
		err := bldr_manifest_world.AccessManifest(
			s.ctx,
			s.le,
			s.accessFunc,
			sub.ManifestRef,
			func(
				ctx context.Context,
				_ *bucket_lookup.Cursor,
				_ *block.Cursor,
				_ *bldr_manifest.Manifest,
				_ *unixfs.FSHandle,
				assetsFS *unixfs.FSHandle,
			) error {
				// Read the asset bytes from the sub-manifest's assets root.
				ioFS := unixfs_iofs.NewFS(ctx, assetsFS)
				if ioFS == nil {
					return nil
				}
				raw, readErr := ioFS.ReadFile(relPath)
				if isAssetNotExist(readErr) {
					return nil
				}
				if readErr != nil {
					return readErr
				}
				data = raw
				found = true
				return nil
			},
		)
		if err != nil {
			return nil, err
		}
		if found {
			return data, nil
		}
	}

	// Fall back to any files written directly to disk by a pre-build hook.
	if s.fallbackDir != "" {
		return fs.ReadFile(os.DirFS(s.fallbackDir), clean)
	}
	return nil, &fs.PathError{Op: "read", Path: clean, Err: fs.ErrNotExist}
}

// Stat returns file metadata for the named asset from the matching
// sub-manifest or fallback directory.
func (s *subManifestAssetsFS) Stat(name string) (fs.FileInfo, error) {
	// Search matching sub-manifests in reverse composition order so later
	// sub-manifests override earlier ones for bldr-web-pkgs.
	clean := path.Clean(name)
	for _, sub := range slices.Backward(s.subManifests) {
		relPath, ok := resolveSubManifestAssetPath(sub.AssetsSubdir, clean)
		if !ok || sub.ManifestRef == nil {
			continue
		}
		var info fs.FileInfo
		err := bldr_manifest_world.AccessManifest(
			s.ctx,
			s.le,
			s.accessFunc,
			sub.ManifestRef,
			func(
				ctx context.Context,
				_ *bucket_lookup.Cursor,
				_ *block.Cursor,
				_ *bldr_manifest.Manifest,
				_ *unixfs.FSHandle,
				assetsFS *unixfs.FSHandle,
			) error {
				// Stat the asset in the sub-manifest's assets root.
				ioFS := unixfs_iofs.NewFS(ctx, assetsFS)
				if ioFS == nil {
					return nil
				}
				fi, statErr := ioFS.Stat(relPath)
				if isAssetNotExist(statErr) {
					return nil
				}
				if statErr != nil {
					return statErr
				}
				info = fi
				return nil
			},
		)
		if err != nil {
			return nil, err
		}
		if info != nil {
			return info, nil
		}
	}

	// Fall back to any files written directly to disk by a pre-build hook.
	if s.fallbackDir != "" {
		return fs.Stat(os.DirFS(s.fallbackDir), clean)
	}
	return nil, &fs.PathError{Op: "stat", Path: clean, Err: fs.ErrNotExist}
}

// resolveSubManifestAssetPath maps a composed plugin asset path to the path
// inside one sub-manifest's assets root.
func resolveSubManifestAssetPath(assetsSubdir, cleanPath string) (string, bool) {
	// Web packages live at bldr-web-pkgs/... in both the sub-manifest and parent.
	webPkgsPrefix := bldr_plugin.PluginAssetsWebPkgsDir + "/"
	if cleanPath == bldr_plugin.PluginAssetsWebPkgsDir || strings.HasPrefix(cleanPath, webPkgsPrefix) {
		return cleanPath, true
	}

	// Other sub-manifest assets live under <assetsSubdir>/... in the parent,
	// excluding bldr-web-pkgs which was promoted to the root.
	subPrefix := assetsSubdir + "/"
	if !strings.HasPrefix(cleanPath, subPrefix) {
		return "", false
	}
	rel := strings.TrimPrefix(cleanPath, subPrefix)
	if rel == bldr_plugin.PluginAssetsWebPkgsDir || strings.HasPrefix(rel, webPkgsPrefix) {
		return "", false
	}
	return rel, true
}

// isAssetNotExist reports whether err represents a missing UnixFS or OS asset.
func isAssetNotExist(err error) bool {
	if err == nil {
		return false
	}
	if os.IsNotExist(err) || err == fs.ErrNotExist || err == unixfs_errors.ErrNotExist {
		return true
	}
	if pathErr, ok := err.(*fs.PathError); ok {
		return pathErr.Err == fs.ErrNotExist || pathErr.Err == unixfs_errors.ErrNotExist || os.IsNotExist(pathErr.Err)
	}
	return false
}

// _ is a type assertion
var _ assetReadStatFS = (*subManifestAssetsFS)(nil)
