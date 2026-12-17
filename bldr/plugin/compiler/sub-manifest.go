package bldr_plugin_compiler

import (
	"context"
	"path/filepath"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/util/fsutil"
	"github.com/pkg/errors"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	"github.com/s4wave/spacewave/db/bucket"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// SubManifestBuild holds the outputs of a built sub-manifest before its assets
// are checked out or composed into a parent manifest.
type SubManifestBuild[OutputMetaT any] struct {
	// Result is the sub-manifest builder result stored in the build world.
	Result *bldr_manifest_builder.BuilderResult
	// WebPkgRefs lists the web packages emitted by the sub-manifest.
	WebPkgRefs web_pkg.WebPkgRefSlice
	// SrcFiles lists the source file paths recorded in the sub-manifest input.
	SrcFiles []string
	// OutputMeta is the parsed compiler output metadata.
	OutputMeta OutputMetaT
	// AssetsSubdir is the directory name under the parent assets root.
	AssetsSubdir string
}

// AssetsRef returns the SubManifestAssets descriptor for this sub-manifest build.
func (b *SubManifestBuild[OutputMetaT]) AssetsRef() SubManifestAssets {
	return SubManifestAssets{
		AssetsSubdir: b.AssetsSubdir,
		AssetsFsRef:  b.Result.GetManifest().GetAssetsFsRef(),
		ManifestRef:  b.ManifestRef(),
	}
}

// ManifestRef returns the stored sub-manifest World object reference.
func (b *SubManifestBuild[OutputMetaT]) ManifestRef() *bucket.ObjectRef {
	return b.Result.GetManifestRef().GetManifestRef()
}

// BuildSubManifest builds a sub-manifest with the given builder config and
// returns its stored result, web package references, source files, and parsed
// output metadata without checking its assets out to disk.
func BuildSubManifest[OutputMetaT any](
	ctx context.Context,
	le *logrus.Entry,
	host bldr_manifest_builder.BuildManifestHost,
	subManifestID string,
	builderProto *configset_proto.ControllerConfig,
	assetsSubdir string,
	parseMeta func(metadata []byte) (web_pkg.WebPkgRefSlice, OutputMetaT, error),
) (*SubManifestBuild[OutputMetaT], error) {
	// Start the sub-manifest build on the host.
	le.Debugf("waiting for %s sub-manifest", subManifestID)
	subManifestPromise, err := host.BuildSubManifest(ctx, subManifestID, &bldr_project.ManifestConfig{
		Builder: builderProto,
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to start %s sub-manifest build", subManifestID)
	}

	// Wait for the sub-manifest result and decode its input metadata.
	subManifestResult, err := subManifestPromise.Await(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "%s sub-manifest build failed", subManifestID)
	}
	subManifestInput := subManifestResult.GetInputManifest()
	webPkgRefs, outputMeta, err := parseMeta(subManifestInput.GetMetadata())
	if err != nil {
		return nil, err
	}

	// Collect source files recorded in the sub-manifest's input manifest.
	files := subManifestInput.GetFiles()
	srcFiles := make([]string, 0, len(files))
	for _, inputFile := range files {
		srcFiles = append(srcFiles, inputFile.GetPath())
	}
	return &SubManifestBuild[OutputMetaT]{
		Result:       subManifestResult,
		WebPkgRefs:   webPkgRefs,
		SrcFiles:     srcFiles,
		OutputMeta:   outputMeta,
		AssetsSubdir: assetsSubdir,
	}, nil
}

// BuildAndCheckoutSubManifest builds a sub-manifest with the given builder
// config and checks out the results into the assets directory.
// It returns the web package references, source files, and output metadata
// parsed from the sub-manifest input metadata.
func BuildAndCheckoutSubManifest[OutputMetaT any](
	ctx context.Context,
	le *logrus.Entry,
	host bldr_manifest_builder.BuildManifestHost,
	buildWorld world.Engine,
	outAssetsPath string,
	subManifestID string,
	builderProto *configset_proto.ControllerConfig,
	assetsSubdir string,
	parseMeta func(metadata []byte) (web_pkg.WebPkgRefSlice, OutputMetaT, error),
) (web_pkg.WebPkgRefSlice, []string, OutputMetaT, error) {
	// Build the sub-manifest and parse its output metadata.
	var zeroOutputMeta OutputMetaT
	built, err := BuildSubManifest(
		ctx,
		le,
		host,
		subManifestID,
		builderProto,
		assetsSubdir,
		parseMeta,
	)
	if err != nil {
		return nil, nil, zeroOutputMeta, err
	}

	// Sync the latest sub-manifest contents into the assets directory.
	le.Debugf("%s sub-manifest build complete, checking out assets", subManifestID)
	outAssetsSubPath := filepath.Join(outAssetsPath, assetsSubdir)
	_, err = bldr_manifest_world.CheckoutManifest(
		ctx,
		le,
		buildWorld.AccessWorldState,
		built.ManifestRef(),
		"", // No dist path for the sub-manifest
		outAssetsSubPath,
		unixfs_sync.DeleteMode_DeleteMode_DURING,
		nil, // No dist filter for the sub-manifest
		nil,
	)
	if err != nil {
		return nil, nil, zeroOutputMeta, errors.Wrapf(err, "unable to extract %s sub-manifest", subManifestID)
	}

	// Move any web-pkgs to the top-level directory; these helpers ignore absent
	// source directories.
	webPkgsDir := filepath.Join(outAssetsPath, bldr_plugin.PluginAssetsWebPkgsDir)
	outAssetsSubWebPkgsDir := filepath.Join(outAssetsSubPath, bldr_plugin.PluginAssetsWebPkgsDir)
	if err := fsutil.CopyRecursive(webPkgsDir, outAssetsSubWebPkgsDir, nil); err != nil {
		return nil, nil, zeroOutputMeta, err
	}
	if err := fsutil.CleanDir(outAssetsSubWebPkgsDir); err != nil {
		return nil, nil, zeroOutputMeta, err
	}

	return built.WebPkgRefs, built.SrcFiles, built.OutputMeta, nil
}
