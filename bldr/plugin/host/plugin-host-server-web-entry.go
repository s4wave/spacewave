package plugin_host

import (
	"context"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	bldr_frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
)

// webAssetsDir is the assets directory of the plugin's web build, and
// webManifestPath its Vite manifest. The plugin compilers write both.
const (
	webAssetsDir    = "v/b/fe/"
	webManifestPath = webAssetsDir + ".vite/manifest.json"
)

// ResolveWebEntry resolves a web module of the running build to the path a
// browser imports it from. It reads the Vite manifest from the assets of the
// manifest this plugin runs, never a newer revision, so the path names files
// of the same build as the plugin's registrations.
func (s *PluginHostServer) ResolveWebEntry(
	ctx context.Context,
	req *bldr_plugin.ResolveWebEntryRequest,
) (*bldr_plugin.ResolveWebEntryResponse, error) {
	// Key the entry as the manifest does and pin it to the running build.
	entry := strings.TrimPrefix(req.GetEntry(), "./")
	if entry == "" {
		return nil, errors.New("web entry is empty")
	}
	root := s.manifestSnapshot.GetManifestRef().GetRootRef().GetHash().MarshalString()
	if root == "" {
		return nil, errors.New("plugin has no immutable manifest")
	}
	artifactID := bldr_plugin.PluginArtifactID(s.pluginID, root)

	// Read the build's web manifest and look up the entry.
	data, err := s.readAssetFile(ctx, bldr_plugin.PluginAssetsFsId(artifactID), webManifestPath)
	if err != nil {
		return nil, errors.Wrap(err, "read web manifest")
	}
	scriptPath, err := resolveWebManifestEntry(data, entry, artifactID)
	if err != nil {
		return nil, err
	}
	return &bldr_plugin.ResolveWebEntryResponse{ScriptPath: scriptPath}, nil
}

// resolveWebManifestEntry returns the browser import path of entry in the Vite
// manifest data of the build artifactID names: its frontend binding route
// when the build serves one, or else its built asset under that artifact.
func resolveWebManifestEntry(data []byte, entry, artifactID string) (string, error) {
	// Parse the manifest.
	manifest, err := fastjson.ParseBytes(data)
	if err != nil {
		return "", errors.Wrap(err, "parse web manifest")
	}

	// Prefer the frontend binding, then the built asset.
	if binding := manifest.Get(entry, "frontendBinding"); binding != nil {
		return (&bldr_frontend.Binding{
			Entrypoint: string(binding.GetStringBytes("entrypoint")),
		}).Path()
	}
	file := string(manifest.GetStringBytes(entry, "file"))
	if file == "" {
		return "", errors.Errorf("web entry %s is absent from the build manifest", entry)
	}
	return bldr_plugin.PluginAssetHTTPPath(artifactID, webAssetsDir+file), nil
}

// readAssetFile reads the file at filePath from the unixfs with the ID fsID.
func (s *PluginHostServer) readAssetFile(ctx context.Context, fsID, filePath string) ([]byte, error) {
	// Wait for the filesystem and open its root.
	access, ref, err := unixfs_access.ExAccessUnixFS(ctx, s.b, fsID, false, nil)
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	root, release, err := access(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer release()

	// Read the file under the root.
	file, _, err := root.LookupPath(ctx, filePath)
	if err != nil {
		return nil, err
	}
	defer file.Release()
	return unixfs.ReadFile(ctx, file)
}
