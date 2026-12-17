//go:build !js

package bldr_web_plugin_compiler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/fsutil"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/bldr/util/gocompiler"
	entrypoint_electron_bundle "github.com/s4wave/spacewave/bldr/web/entrypoint/electron/bundle"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/util/confparse"
	"github.com/sirupsen/logrus"
)

const (
	// electronRedistCacheFormatVersion bumps whenever the stored layout of the
	// cached Electron redistributable tree changes.
	electronRedistCacheFormatVersion = "v1"
	// electronRedistCacheKeyPrefix scopes cached Electron redistributable
	// manifests inside the build world without linking them to a plugin host.
	electronRedistCacheKeyPrefix = "bldr/electron-redist/"
	// electronRedistSubdir is the directory name attached under a plugin's dist
	// root for the Electron runtime files.
	electronRedistSubdir = "electron"
)

// prepareElectronRedist ensures the branded and signed Electron redistributable
// exists in worldEng under a deterministic content key, returning the stored
// UnixFS directory reference (containing the "electron/" entry) and the
// executable path relative to "electron/".
func prepareElectronRedist(
	ctx context.Context,
	le *logrus.Entry,
	builderConf *bldr_manifest_builder.BuilderConfig,
	worldEng world.Engine,
	buildPlatform bldr_platform.Platform,
	workingDir string,
	electronPkg string,
	nativeApp *NativeAppConfig,
) (*block.BlockRef, string, error) {
	// Ensure the requested Electron version is installed locally so we have the
	// exact resolved version before keying the world cache.
	stateDir := builderConf.GetWorkingPath()
	srcDistPath, resolvedVersion, err := entrypoint_electron_bundle.EnsureElectronRedist(
		ctx,
		le,
		stateDir,
		buildPlatform,
		workingDir,
		electronPkg,
	)
	if err != nil {
		return nil, "", err
	}

	// Resolve optional branding inputs and compute the cache object key.
	var appName, iconPath string
	if nativeApp != nil && nativeApp.GetAppName() != "" {
		appName = nativeApp.GetAppName()
		if relIcon := nativeApp.GetIconPath(); relIcon != "" {
			iconPath = filepath.Join(builderConf.GetSourcePath(), relIcon)
		}
	}
	platformID := buildPlatform.GetPlatformID()
	commitTS := bldr_manifest_builder.FixedManifestCommitTimestamp(ctx)
	cacheObjKey, err := electronRedistCacheKey(
		electronPkg,
		resolvedVersion,
		platformID,
		appName,
		iconPath,
		buildPlatform,
		commitTS,
	)
	if err != nil {
		return nil, "", err
	}

	// Reuse the stored redistributable tree when all inputs match and the stored
	// directory is readable in the current build world.
	if cachedRef, cachedBin, ok, err := lookupCachedElectronRedist(ctx, le, worldEng, cacheObjKey); err != nil {
		return nil, "", err
	} else if ok {
		le.WithField("object-key", cacheObjKey).Debug("reused cached electron redistributable")
		return cachedRef, cachedBin, nil
	}

	// Stage, brand, and sign the redistributable in a fresh staging root holding
	// an "electron/" directory with identical permissions to a direct dist copy.
	stagingRoot := filepath.Join(workingDir, "electron-redist-stage")
	if err := fsutil.CleanCreateDir(stagingRoot); err != nil {
		return nil, "", err
	}
	defer func() {
		_ = os.RemoveAll(stagingRoot)
	}()
	stagingElectronDir := filepath.Join(stagingRoot, electronRedistSubdir)
	if err := fsutil.CleanCreateDir(stagingElectronDir); err != nil {
		return nil, "", err
	}
	if err := fsutil.CopyRecursive(stagingElectronDir, srcDistPath, nil); err != nil {
		return nil, "", err
	}
	le.Debug("successfully downloaded electron")

	// Apply optional dev-mode branding before signing the executable bundle.
	electronBinName := entrypoint_electron_bundle.GetElectronBinName(buildPlatform)
	if appName != "" {
		brandedName, err := entrypoint_electron_bundle.ApplyDevBranding(
			ctx, le, stagingElectronDir, stateDir,
			buildPlatform, appName, iconPath,
		)
		if err != nil {
			return nil, "", errors.Wrap(err, "apply dev branding")
		}
		electronBinName = brandedName
	}
	if err := entrypoint_electron_bundle.SignElectron(ctx, le, stateDir, buildPlatform, stagingElectronDir, electronBinName); err != nil {
		return nil, "", err
	}

	// Store the staged tree once in the build world so subsequent Go-only web
	// plugin rebuilds attach it by reference.
	distRef, err := storeCachedElectronRedist(
		ctx,
		le,
		worldEng,
		builderConf,
		cacheObjKey,
		platformID,
		electronBinName,
		stagingRoot,
	)
	if err != nil {
		return nil, "", err
	}
	le.WithField("object-key", cacheObjKey).Debug("stored cached electron redistributable")
	return distRef, electronBinName, nil
}

// electronRedistCacheKey hashes every input that determines the bytes, modes,
// symlinks, timestamps, or signatures of the cached Electron redistributable.
func electronRedistCacheKey(
	electronPkg string,
	resolvedVersion string,
	platformID string,
	appName string,
	iconPath string,
	buildPlatform bldr_platform.Platform,
	commitTS *timestamp.Timestamp,
) (string, error) {
	// Hash all version, platform, and branding identifiers in fixed order.
	h := sha256.New()
	writeField := func(label, val string) {
		// Length-prefix each field so adjacent values cannot collide.
		_, _ = h.Write([]byte(label))
		_, _ = h.Write([]byte{'='})
		_, _ = h.Write([]byte(strconv.Itoa(len(val))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(val))
		_, _ = h.Write([]byte{'\n'})
	}
	writeField("format", electronRedistCacheFormatVersion)
	writeField("pkg", electronPkg)
	writeField("version", resolvedVersion)
	writeField("platform", platformID)
	writeField("app_name", appName)

	// Hash the icon bytes when branding uses an icon so icon edits invalidate.
	if appName != "" && iconPath != "" {
		iconBytes, err := os.ReadFile(iconPath)
		if err != nil {
			if !os.IsNotExist(err) {
				return "", errors.Wrap(err, "read native app icon")
			}
			writeField("icon", "missing")
		} else {
			iconSum := sha256.Sum256(iconBytes)
			writeField("icon", hex.EncodeToString(iconSum[:]))
		}
	} else {
		writeField("icon", "")
	}

	// Include signing environment variables for the target native OS.
	if np, ok := buildPlatform.(*bldr_platform.NativePlatform); ok {
		switch np.GetGOOS() {
		case "darwin":
			for _, envKey := range gocompiler.MacOSSignStartupCacheEnvKeys() {
				writeField("env:"+envKey, os.Getenv(envKey))
			}
		case "windows":
			for _, envKey := range gocompiler.WindowsSignStartupCacheEnvKeys() {
				writeField("env:"+envKey, os.Getenv(envKey))
			}
		}
	}

	// Include the fixed commit timestamp when SOURCE_DATE_EPOCH is active so
	// reproducible builds preserve identical UnixFS inode timestamps.
	if commitTS != nil {
		writeField(
			"ts",
			strconv.FormatInt(commitTS.GetSeconds(), 10)+"."+strconv.FormatInt(int64(commitTS.GetNanos()), 10),
		)
	} else {
		writeField("ts", "")
	}

	// Format the SHA-256 digest under the Electron cache object-key prefix.
	sum := h.Sum(nil)
	return electronRedistCacheKeyPrefix + hex.EncodeToString(sum), nil
}

// lookupCachedElectronRedist reads a previously stored Electron redistributable
// manifest from worldEng and verifies that its "electron" directory block is
// present in the current block store.
func lookupCachedElectronRedist(
	ctx context.Context,
	le *logrus.Entry,
	worldEng world.Engine,
	objKey string,
) (*block.BlockRef, string, bool, error) {
	// Open a read-only transaction to look up the cached manifest object.
	tx, err := worldEng.NewTransaction(ctx, false)
	if err != nil {
		return nil, "", false, err
	}
	defer tx.Discard()

	// Treat a missing object as a cache miss.
	cachedManifest, _, err := bldr_manifest_world.LookupManifest(ctx, tx, objKey)
	if err != nil {
		if errors.Is(err, world.ErrObjectNotFound) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	distRef := cachedManifest.GetDistFsRef()
	binName := cachedManifest.GetEntrypoint()
	if distRef.GetEmpty() || binName == "" {
		return nil, "", false, nil
	}

	// Verify the stored dist root is readable and contains the "electron" entry.
	var hasElectronDir bool
	_, err = world.AccessObject(
		ctx,
		tx.AccessWorldState,
		&bucket.ObjectRef{RootRef: distRef.Clone()},
		func(bcs *block.Cursor) error {
			// Open the cached dist root and require its "electron" directory entry.
			distTree, openErr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if openErr != nil {
				return openErr
			}
			_, dirent, lookupErr := distTree.LookupFollowDirent(electronRedistSubdir)
			if lookupErr != nil {
				return lookupErr
			}
			hasElectronDir = dirent != nil && dirent.GetNodeType() == unixfs_block.NodeType_NodeType_DIRECTORY
			return nil
		},
	)
	if err != nil || !hasElectronDir {
		le.WithError(err).WithField("object-key", objKey).Warn("cached electron redistributable unreadable, rebuilding")
		return nil, "", false, nil
	}
	return distRef.Clone(), binName, true, nil
}

// storeCachedElectronRedist commits stagingRoot (containing "electron/") into
// worldEng under objKey as an unlinked Manifest so GC retains its blocks.
func storeCachedElectronRedist(
	ctx context.Context,
	le *logrus.Entry,
	worldEng world.Engine,
	builderConf *bldr_manifest_builder.BuilderConfig,
	objKey string,
	platformID string,
	binName string,
	stagingRoot string,
) (*block.BlockRef, error) {
	// Parse the peer identity and open a write transaction on the build world.
	pid, err := confparse.ParsePeerID(builderConf.GetPeerId())
	if err != nil {
		return nil, err
	}
	tx, err := worldEng.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Stage the manifest block and its Electron dist UnixFS tree.
	stage, err := tx.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	meta := bldr_manifest.NewManifestMeta("electron-redist", bldr_manifest.BuildType_DEV, platformID, 1)
	manifestValue := bldr_manifest.NewManifest(meta, binName)
	commitTS := bldr_manifest_builder.ManifestCommitTimestamp(ctx)
	manifestRef, err := world.AccessObject(ctx, stage.AccessWorldState, nil, func(bcs *block.Cursor) error {
		return bldr_manifest.CreateManifestWithBilly(
			ctx,
			bcs,
			manifestValue,
			osfs.New(stagingRoot),
			nil,
			commitTS,
		)
	})
	if err != nil {
		return nil, err
	}

	// Store the manifest under objKey without linking it to any plugin host.
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx,
		tx,
		pid,
		objKey,
		nil,
		bldr_manifest.NewManifestRef(meta, manifestRef),
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return manifestValue.GetDistFsRef().Clone(), nil
}
