//go:build !js

package bldr_plugin_compiler_js

import (
	"bytes"
	"context"

	"github.com/aperturerobotics/fastjson"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
	"github.com/s4wave/spacewave/db/block/file"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// writeFrontendBindingsToFSTree records stable source attachments directly into
// the composed assets UnixFS tree without writing through disk. Explicit
// bundles retain their entries when preserve is true; obsolete automatic
// outputs under v/b/fe are removed otherwise.
func writeFrontendBindingsToFSTree(
	ctx context.Context,
	assetsTree *unixfs_block.FSTree,
	bindings map[string]*frontend.Binding,
	preserve bool,
	ts *timestamp.Timestamp,
) error {
	// Ensure v/b exists, and either preserve or reset v/b/fe.
	ts = unixfs_block.FillPlaceholderTimestamp(ts)
	bundlesDir, err := ensureFSTreeDirPath(assetsTree, []string{bldr_plugin_compiler.ViteAssetSubdir, "b"}, ts)
	if err != nil {
		return err
	}
	var existingData []byte
	if preserve {
		manifestNode, _, lookupErr := unixfs_block.LookupFSTreePath(bundlesDir, []string{"fe", ".vite", "manifest.json"})
		if lookupErr != nil && lookupErr != unixfs_errors.ErrNotExist {
			return lookupErr
		}
		if lookupErr == nil && manifestNode != nil {
			fh, err := manifestNode.BuildFileHandle(ctx)
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			if err := file.FetchToBuffer(ctx, fh.GetCursor(), &buf); err != nil {
				return err
			}
			existingData = buf.Bytes()
		}
	} else {
		if _, err := bundlesDir.Remove([]string{"fe"}, ts); err != nil {
			return err
		}
	}

	// Encode the updated bindings manifest JSON.
	encoded, err := encodeFrontendBindingsManifest(existingData, bindings)
	if err != nil {
		return err
	}

	// Write v/b/fe/.vite/manifest.json into the composed assets tree.
	viteMetaDir, err := ensureFSTreeDirPath(bundlesDir, []string{"fe", ".vite"}, ts)
	if err != nil {
		return err
	}
	if _, err := viteMetaDir.Remove([]string{"manifest.json"}, ts); err != nil {
		return err
	}
	manifestNode, err := viteMetaDir.Mknod("manifest.json", unixfs_block.NodeType_NodeType_FILE, nil, 0o644, ts)
	if err != nil {
		return err
	}
	return manifestNode.InitFileWithBytes(ctx, encoded)
}

// encodeFrontendBindingsManifest merges bindings into an optional existing
// Vite manifest JSON document.
func encodeFrontendBindingsManifest(existingData []byte, bindings map[string]*frontend.Binding) ([]byte, error) {
	// Start from the existing manifest object when present.
	var arena fastjson.Arena
	var parser fastjson.Parser
	entries := arena.NewObject()
	if len(existingData) != 0 {
		var err error
		entries, err = parser.ParseBytes(existingData)
		if err != nil {
			return nil, err
		}
		if _, err := entries.Object(); err != nil {
			return nil, err
		}
	}

	// Record each binding's entrypoint under its source path.
	for source, binding := range bindings {
		entry := arena.NewObject()
		attachment := arena.NewObject()
		attachment.Set("entrypoint", arena.NewString(binding.GetEntrypoint()))
		entry.Set("frontendBinding", attachment)
		entries.Set(source, entry)
	}
	return entries.MarshalTo(nil), nil
}

// ensureFSTreeDirPath creates any missing 0755 directories along segments and
// returns the leaf directory node.
func ensureFSTreeDirPath(root *unixfs_block.FSTree, segments []string, ts *timestamp.Timestamp) (*unixfs_block.FSTree, error) {
	curr := root
	for _, seg := range segments {
		next, dirent, err := curr.LookupFollowDirent(seg)
		if err != nil {
			return nil, err
		}
		if dirent == nil {
			next, err = curr.Mknod(seg, unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, ts)
			if err != nil {
				return nil, err
			}
		}
		curr = next
	}
	return curr, nil
}
