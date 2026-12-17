//go:build !js

package bldr_plugin_compiler_go

import (
	"context"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6/osfs"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// commitPluginManifest commits the plugin's dist and assets directories into
// the build world, merging any pre-stored dist directory references by ref
// without copying or re-hashing their subtrees.
func commitPluginManifest(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	builderConf *bldr_manifest_builder.BuilderConfig,
	meta *bldr_manifest.ManifestMeta,
	entrypointName, outDistPath, outAssetsPath string,
	distMergeRefs []*block.BlockRef,
) (*bldr_manifest.Manifest, *bucket.ObjectRef, error) {
	// Delegate directly to path-based commit when no stored subtrees need merging.
	if len(distMergeRefs) == 0 {
		return builderConf.CommitManifestWithPaths(
			ctx,
			le,
			ws,
			meta,
			entrypointName,
			outDistPath,
			outAssetsPath,
		)
	}

	// Write local dist files, then attach each stored dist directory by ref.
	writeDist := func(ctx context.Context, bcs *block.Cursor, ts *timestamp.Timestamp) error {
		// Initialize the dist root directory and copy on-disk dist files into it.
		rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, ts)
		bcs.SetBlock(rootNode, true)
		distTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		if outDistPath != "" {
			if err := unixfs_block.CopyBillyFSToFSTree(ctx, osfs.New(outDistPath), distTree, nil, ts); err != nil {
				return err
			}
		}

		// Merge each stored directory tree by reference without re-reading its blocks.
		for _, ref := range distMergeRefs {
			if err := unixfs_block.MergeDirectoryByRef(ctx, distTree, ref, nil, ts); err != nil {
				return err
			}
		}
		return nil
	}

	// Copy the optional on-disk assets directory with the same semantics as CommitManifestWithPaths.
	var writeAssets bldr_manifest.ManifestTreeWriter
	if outAssetsPath != "" {
		writeAssets = func(ctx context.Context, bcs *block.Cursor, ts *timestamp.Timestamp) error {
			return unixfs_block.CreateFromBillyFS(ctx, bcs, osfs.New(outAssetsPath), ts)
		}
	}
	return builderConf.CommitManifestWithWriters(
		ctx,
		le,
		ws,
		meta,
		entrypointName,
		writeDist,
		writeAssets,
	)
}
