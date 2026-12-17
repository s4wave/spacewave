package bldr_plugin_compiler

import (
	"context"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
)

// SubManifestAssets identifies one stored sub-manifest assets tree to compose
// under AssetsSubdir in a parent plugin manifest.
type SubManifestAssets struct {
	// AssetsSubdir is the parent assets subdirectory name (e.g. "v" or "esb").
	AssetsSubdir string
	// AssetsFsRef is the root BlockRef of the sub-manifest's assets UnixFS tree.
	AssetsFsRef *block.BlockRef
	// ManifestRef is the sub-manifest's World object reference.
	ManifestRef *bucket.ObjectRef
}

// ComposeSubManifestAssets composes one or more stored sub-manifest assets
// trees into dst by reference. Non-web-package entries land under each
// sub-manifest's AssetsSubdir, and any bldr-web-pkgs subtree is promoted to
// dst's root bldr-web-pkgs directory.
func ComposeSubManifestAssets(
	ctx context.Context,
	dst *unixfs_block.FSTree,
	subManifests []SubManifestAssets,
	ts *timestamp.Timestamp,
) error {
	// Compose each sub-manifest in order, mirroring BuildAndCheckoutSubManifest.
	excludeWebPkgs := map[string]bool{bldr_plugin.PluginAssetsWebPkgsDir: true}
	dirPerm := unixfs.DefaultPermissions(unixfs_block.NodeType_NodeType_DIRECTORY)
	for _, sub := range subManifests {
		// Ensure the sub-manifest subdirectory exists even when all files moved
		// to bldr-web-pkgs, matching unixfs_sync.Sync + fsutil.CleanDir.
		subDir, existingDirent, err := dst.LookupFollowDirent(sub.AssetsSubdir)
		if err != nil {
			return err
		}
		if existingDirent == nil {
			subDir, err = dst.Mknod(sub.AssetsSubdir, unixfs_block.NodeType_NodeType_DIRECTORY, nil, dirPerm, ts)
			if err != nil {
				return err
			}
		}
		if sub.AssetsFsRef.GetEmpty() {
			continue
		}

		// Attach every non-web-package subtree under AssetsSubdir by reference.
		if err := unixfs_block.MergeDirectoryByRef(ctx, subDir, sub.AssetsFsRef, excludeWebPkgs, ts); err != nil {
			return err
		}

		// Promote the sub-manifest's bldr-web-pkgs subtree to the root by reference.
		subTree, err := dst.OpenVersion(ctx, sub.AssetsFsRef)
		if err != nil {
			return err
		}
		wpDirent, err := subTree.Lookup(bldr_plugin.PluginAssetsWebPkgsDir)
		if err != nil {
			return err
		}
		if wpDirent != nil && !wpDirent.GetNodeRef().GetEmpty() {
			if err := unixfs_block.AttachOrMergeDirectoryByRef(
				ctx,
				dst,
				bldr_plugin.PluginAssetsWebPkgsDir,
				wpDirent.GetNodeRef(),
				ts,
			); err != nil {
				return err
			}
		}
	}
	return nil
}
