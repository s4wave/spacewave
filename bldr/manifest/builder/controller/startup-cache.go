//go:build !js

package bldr_manifest_builder_controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_build "github.com/s4wave/spacewave/bldr/manifest/build"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/volume"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startupCacheFormatEnvKey is bumped when compiler-owned output policy changes
// without changing a plugin source file. V23 rebuilds JS plugin assets from a
// clean directory so manifests stop carrying web packages from older builds.
const startupCacheFormatEnvKey = "BLDR_STARTUP_CACHE_FORMAT_V23"

// startupValidationResult contains the startup cache validation result.
type startupValidationResult struct {
	// builderResult is the validated startup builder result.
	builderResult *bldr_manifest_builder.BuilderResult
	// subManifestIDs contains recursively validated child Manifest IDs.
	subManifestIDs []string
	// reason describes why startup reuse was rejected.
	reason string
}

// validateStartupBuilderResult validates the configured startup builder result.
func (c *Controller) validateStartupBuilderResult(
	ctx context.Context,
	le *logrus.Entry,
	builderCtrl bldr_manifest_builder.Controller,
) (*startupValidationResult, error) {
	// Only cache-safe builders with a complete result can skip compilation.
	startupBuilderResult := c.c.GetStartupBuilderResult()
	if startupBuilderResult == nil {
		return &startupValidationResult{reason: "no startup builder result"}, nil
	}
	if !builderCtrl.SupportsStartupManifestCache() {
		return &startupValidationResult{reason: "builder is not startup-cache-safe"}, nil
	}
	if err := startupBuilderResult.Validate(); err != nil {
		return &startupValidationResult{
			reason: errors.Wrap(err, "invalid startup builder result").Error(),
		}, nil
	}

	// The manifest records these beside its sources, so source identity alone
	// cannot make a result for another declaration reusable.
	if !matchesDeclaration(c.c.GetBuilderConfig(), startupBuilderResult.GetManifest()) {
		return &startupValidationResult{reason: "startup manifest declaration changed"}, nil
	}

	// Validate source files and controller inputs before checking stored output.
	inputManifest := startupBuilderResult.GetInputManifest()
	if inputManifest == nil {
		return &startupValidationResult{reason: "startup builder result has no input manifest"}, nil
	}
	if err := validateStartupFiles(c.c.GetBuilderConfig().GetSourcePath(), inputManifest); err != nil {
		return &startupValidationResult{reason: err.Error()}, nil
	}
	if err := validateStartupInputs(c.c.GetControllerConfig(), c.c.GetBuilderConfig().GetBuildPolicy(), inputManifest); err != nil {
		return &startupValidationResult{reason: err.Error()}, nil
	}

	// Cached output must still exist in the active volume.
	reason, err := c.validateStartupManifestAvailability(ctx, le, startupBuilderResult)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return &startupValidationResult{reason: reason}, nil
	}

	// Nested builders remain part of the cached dependency set.
	subManifestIDs, reason, err := c.validateStartupSubManifestResults(ctx, le, startupBuilderResult)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return &startupValidationResult{reason: reason}, nil
	}

	// Return an independent snapshot for the build controller's lifetime.
	return &startupValidationResult{
		builderResult:  startupBuilderResult.CloneVT(),
		subManifestIDs: subManifestIDs,
	}, nil
}

// matchesDeclaration reports whether conf requests a manifest that would carry
// the metadata, dependencies and web packages of cached. The revision differs
// with every build. A bundler commits platform independent output for no
// platform, whichever platform the request names.
func matchesDeclaration(conf *bldr_manifest_builder.BuilderConfig, cached *bldr_manifest.Manifest) bool {
	// Compare the metadata apart from the revision.
	requested := conf.GetManifestMeta().CloneVT()
	requested.Rev = cached.GetMeta().GetRev()
	if cached.GetMeta().GetPlatformId() == bldr_platform.PlatformID_NONE {
		requested.PlatformId = bldr_platform.PlatformID_NONE
	}
	if !requested.EqualVT(cached.GetMeta()) {
		return false
	}

	// Compare what CommitManifest copies from the request.
	return slices.Equal(conf.GetDeps(), cached.GetDeps()) &&
		slices.EqualFunc(conf.GetWebPkgs(), cached.GetWebPkgs(), (*bldr_manifest.WebPkgAssets).EqualVT)
}

// validateStartupManifestAvailability verifies the cached manifest DAG is
// readable in the current world storage.
func (c *Controller) validateStartupManifestAvailability(
	ctx context.Context,
	le *logrus.Entry,
	startupBuilderResult *bldr_manifest_builder.BuilderResult,
) (string, error) {
	// Resolve the volume that must contain the cached manifest.
	builderConfig := c.c.GetBuilderConfig()
	engineID := builderConfig.GetEngineId()
	if engineID == "" {
		return "", nil
	}

	// Require a manifest reference before opening its storage.
	manifestRef := startupBuilderResult.GetManifestRef()
	if manifestRef.GetManifestRef().GetEmpty() {
		return "startup builder result has no manifest ref", nil
	}

	// Open the engine World state and identify the cached bucket.
	ws := world.NewEngineWorldState(world.NewBusEngine(ctx, c.bus, engineID), false)
	cachedBucketID := manifestRef.GetManifestRef().GetBucketId()

	// Resolve the current volume from the builder peer or the storage cursor.
	var currentVolumeID string
	if builderConfig.GetPeerId() != "" {
		peerID, err := peer.IDB58Decode(builderConfig.GetPeerId())
		if err != nil {
			return "", err
		}
		currentVolumeID = volume.NewVolumeID(volume_s4db.ControllerID, peerID)
	}
	var currentBucketID string
	if currentVolumeID == "" {
		storageCursor, err := ws.BuildStorageCursor(ctx)
		if err != nil {
			return "", err
		}
		defer storageCursor.Release()
		currentVolumeID = storageCursor.GetOpArgs().GetVolumeId()
		currentBucketID = storageCursor.GetRefWithOpArgs().GetBucketId()
	}

	// Verify the cached manifest bucket exists in the current volume.
	if currentVolumeID != "" && cachedBucketID != "" {
		le.WithFields(logrus.Fields{
			"bucket-id": cachedBucketID,
			"volume-id": currentVolumeID,
		}).Debug("validating startup manifest bucket availability")
		bh, _, bhRef, err := bucket.ExBuildBucketAPI(ctx, c.bus, true, cachedBucketID, currentVolumeID, nil)
		if err != nil {
			return "", err
		}
		if bhRef != nil {
			defer bhRef.Release()
		}
		if bh == nil || !bh.GetExists() {
			return errors.Errorf(
				"startup manifest bucket %q is not in current world volume %q",
				cachedBucketID,
				currentVolumeID,
			).Error(), nil
		}
	}

	// Reject a cached bucket that no longer matches the current bucket.
	if currentBucketID != "" && cachedBucketID != "" && currentBucketID != cachedBucketID {
		return errors.Errorf(
			"startup manifest bucket changed: %q != %q",
			cachedBucketID,
			currentBucketID,
		).Error(), nil
	}

	// Verify both the manifest DAG and the executable entrypoint remain readable.
	entrypoint := startupBuilderResult.GetManifest().GetEntrypoint()
	err := bldr_manifest_world.AccessStartupManifest(
		ctx,
		le,
		ws.AccessWorldState,
		manifestRef.GetManifestRef(),
		func(
			ctx context.Context,
			_ *bucket_lookup.Cursor,
			_ *block.Cursor,
			_ *bldr_manifest.Manifest,
			distFS,
			_ *unixfs.FSHandle,
		) error {
			// Skip validation when no entrypoint is configured.
			if entrypoint == "" {
				return nil
			}

			// Look up the entrypoint path in the dist filesystem.
			entrypointHandle, _, err := distFS.LookupPath(ctx, entrypoint)
			if err != nil {
				return errors.Wrap(err, "lookup startup entrypoint")
			}
			defer entrypointHandle.Release()

			// Stat the entrypoint to confirm it remains readable.
			if _, err := entrypointHandle.GetFileInfo(ctx); err != nil {
				return errors.Wrap(err, "stat startup entrypoint")
			}
			return nil
		},
	)
	if err != nil {
		return errors.Wrap(err, "access startup manifest").Error(), nil
	}
	return "", nil
}

// validateStartupSubManifestResults validates nested compiler inputs and stored output.
func (c *Controller) validateStartupSubManifestResults(
	ctx context.Context,
	le *logrus.Entry,
	builderResult *bldr_manifest_builder.BuilderResult,
) ([]string, string, error) {
	var manifestIDs []string
	for _, subManifestID := range slices.Sorted(maps.Keys(builderResult.GetSubManifestResults())) {
		subManifestResult := builderResult.GetSubManifestResults()[subManifestID]
		if err := subManifestResult.Validate(); err != nil {
			return nil, errors.Wrapf(err, "invalid startup sub-manifest %q", subManifestID).Error(), nil
		}

		// The parent InputManifest contains the transitive child file union.
		// Rechecking files here would hash every nested input twice.
		inputManifest := subManifestResult.GetInputManifest()
		if err := validateNestedStartupInputs(inputManifest); err != nil {
			return nil, errors.Wrapf(err, "validate startup sub-manifest %q", subManifestID).Error(), nil
		}

		// Validate stored output before recursively accepting descendant manifests.
		reason, err := c.validateStartupManifestAvailability(ctx, le, subManifestResult)
		if err != nil {
			return nil, "", err
		}
		if reason != "" {
			return nil, errors.Wrapf(errors.New(reason), "validate startup sub-manifest %q", subManifestID).Error(), nil
		}
		nestedManifestIDs, reason, err := c.validateStartupSubManifestResults(ctx, le, subManifestResult)
		if err != nil || reason != "" {
			return nil, reason, err
		}
		manifestIDs = append(manifestIDs, nestedManifestIDs...)
		manifestIDs = append(manifestIDs, subManifestResult.GetManifest().GetMeta().GetManifestId())
	}
	return manifestIDs, "", nil
}

// fileTimestampSlack is how far a file modification time may lag the wall
// clock. Linux stamps files from the coarse clock, which trails time.Now by up
// to one scheduler tick.
const fileTimestampSlack = 10 * time.Millisecond

// enrichBuilderResultForStartupReuse adds generic startup validation inputs.
//
// Identities are captured after the build, so an input modified at or after
// buildStart may hold content the build never read. In that case the result
// gets no startup inputs, validation misses on the next startup, and the path
// of the changed input is returned. Modification times within
// fileTimestampSlack before buildStart count as changed.
func enrichBuilderResultForStartupReuse(
	builderConfig *bldr_manifest_builder.BuilderConfig,
	controllerConfig *configset_proto.ControllerConfig,
	builderResult *bldr_manifest_builder.BuilderResult,
	buildStart time.Time,
) (string, error) {
	// Builders without input provenance cannot contribute startup cache metadata.
	if builderResult == nil {
		return "", nil
	}
	inputManifest := builderResult.GetInputManifest()
	if inputManifest == nil {
		return "", nil
	}

	// Capture source identities and refuse reuse when one changed mid-build.
	// An input deleted since the build read it changed too: the build still
	// stands, and the watcher rebuilds without it.
	if err := captureFileIdentities(builderConfig.GetSourcePath(), inputManifest); err != nil {
		var missing *missingInputError
		if errors.As(err, &missing) {
			return missing.path, nil
		}
		return "", err
	}
	changedSince := buildStart.Add(-fileTimestampSlack).UnixNano()
	for _, inputFile := range inputManifest.GetFiles() {
		if inputFile.GetIdentity().GetModTimeUnixNano() >= changedSince {
			return inputFile.GetPath(), nil
		}
	}

	// Bind startup reuse to the effective controller configuration and format.
	controllerConfigDigest, err := marshalStartupConfigDigest(controllerConfig, builderConfig.GetBuildPolicy())
	if err != nil {
		return "", err
	}
	inputManifest.AddStartupInput(
		bldr_manifest_builder.NewControllerConfigDigestStartupInput(controllerConfigDigest),
	)
	inputManifest.AddStartupInput(newStartupCacheFormatInput())
	inputManifest.SortStartupInputs()
	inputManifest.SortFiles()
	return "", nil
}

// addSubManifestResultForStartupReuse merges a validated sub-manifest
// result into the startup reuse result.
func addSubManifestResultForStartupReuse(
	builderResult *bldr_manifest_builder.BuilderResult,
	subManifestID string,
	subManifestResult *bldr_manifest_builder.BuilderResult,
) error {
	// Merge only complete nested results into a parent with input provenance.
	if builderResult == nil || subManifestResult == nil {
		return nil
	}
	if err := subManifestResult.Validate(); err != nil {
		return errors.Wrapf(err, "invalid sub-manifest result %q", subManifestID)
	}
	inputManifest := builderResult.GetInputManifest()
	if inputManifest == nil {
		return errors.New("builder result has no input manifest")
	}

	// Keep an independent nested result for recursive validation.
	if builderResult.SubManifestResults == nil {
		builderResult.SubManifestResults = make(map[string]*bldr_manifest_builder.BuilderResult)
	}
	builderResult.SubManifestResults[subManifestID] = subManifestResult.CloneVT()

	// Union child file identities into the parent without duplicating watched paths.
	seenPaths := make(map[string]struct{}, len(inputManifest.GetFiles()))
	for _, inputFile := range inputManifest.GetFiles() {
		seenPaths[path.Clean(inputFile.GetPath())] = struct{}{}
	}
	for _, inputFile := range subManifestResult.GetInputManifest().GetFiles() {
		cleanPath := path.Clean(inputFile.GetPath())
		if _, ok := seenPaths[cleanPath]; ok {
			continue
		}

		// Nested inputs invalidate startup reuse without becoming direct compiler inputs.
		startupFile := inputFile.CloneVT()
		startupFile.StartupOnly = true
		inputManifest.Files = append(inputManifest.Files, startupFile)
		seenPaths[cleanPath] = struct{}{}
	}
	inputManifest.SortFiles()
	return nil
}

// startupValidateMaxWorkers bounds concurrent SHA-256 reads during startup
// cache validation so hashing scales without saturating file descriptors.
const startupValidateMaxWorkers = 8

// validateStartupFiles validates cached file identities against the filesystem
// using a bounded worker pool while preserving deterministic first-mismatch
// error reporting.
func validateStartupFiles(sourcePath string, inputManifest *bldr_manifest_builder.InputManifest) error {
	// Check every recorded file using the bounded worker helper.
	_, err := findFirstInvalidStartupFile(
		inputManifest.GetFiles(),
		func(inputFile *bldr_manifest_builder.InputManifest_File) error {
			return validateStartupFile(sourcePath, inputFile)
		},
	)
	return err
}

// findFirstInvalidStartupFile runs check over files using a bounded worker pool
// and returns the lowest-index file and error that failed, stopping early once
// a failure is recorded.
func findFirstInvalidStartupFile(
	files []*bldr_manifest_builder.InputManifest_File,
	check func(*bldr_manifest_builder.InputManifest_File) error,
) (*bldr_manifest_builder.InputManifest_File, error) {
	// Handle empty and single-file manifests inline without spawning goroutines.
	if len(files) == 0 {
		return nil, nil
	}
	if len(files) == 1 {
		if err := check(files[0]); err != nil {
			return files[0], err
		}
		return nil, nil
	}

	// Prepare atomic work distribution and lowest-index error tracking.
	workers := min(len(files), min(max(runtime.GOMAXPROCS(0), 1), startupValidateMaxWorkers))
	var nextIdx atomic.Int64
	var firstErrIdx atomic.Int64
	firstErrIdx.Store(math.MaxInt64)
	var errMtx sync.Mutex
	var firstFile *bldr_manifest_builder.InputManifest_File
	var firstErr error

	// Run bounded workers until all files are checked or an earlier failure wins.
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			// Claim file indices in order and stop once an earlier index failed.
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(files) || int64(idx) >= firstErrIdx.Load() {
					return
				}
				inputFile := files[idx]
				if err := check(inputFile); err != nil {
					errMtx.Lock()
					if int64(idx) < firstErrIdx.Load() {
						firstErrIdx.Store(int64(idx))
						firstFile = inputFile
						firstErr = err
					}
					errMtx.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	return firstFile, firstErr
}

// validateStartupFile validates one recorded input file's SHA-256 identity.
func validateStartupFile(sourcePath string, inputFile *bldr_manifest_builder.InputManifest_File) error {
	// Require a recorded digest before reading the file on disk.
	if inputFile.GetIdentity().SizeVT() == 0 {
		return errors.Errorf("startup file %q is missing cached identity", inputFile.GetPath())
	}

	// Compare the live SHA-256 digest against the recorded identity.
	filePath := resolveStartupInputPath(sourcePath, inputFile.GetPath())
	match, err := inputFile.MatchesPath(filePath)
	if err != nil {
		return errors.Wrapf(err, "validate startup file %q", inputFile.GetPath())
	}
	if !match {
		return errors.Errorf("startup file %q changed", inputFile.GetPath())
	}
	return nil
}

// recheckStartupFilesAfterWatch checks for any input file modified between
// validateStart, when its validation or build began, and watch registration,
// against the identity recorded for it. Untouched files with unchanged size and
// older mtime are skipped after stat; any changed, missing, DirSuffix, or
// recently-touched file is verified with its full SHA-256 digest.
func recheckStartupFilesAfterWatch(
	sourcePath string,
	inputManifest *bldr_manifest_builder.InputManifest,
	validateStart time.Time,
) (*bldr_manifest_builder.InputManifest_File, error) {
	// Re-verify any file that changed or was modified near validation start.
	recentCutoff := validateStart.Add(-time.Second)
	return findFirstInvalidStartupFile(
		inputManifest.GetFiles(),
		func(inputFile *bldr_manifest_builder.InputManifest_File) error {
			return recheckStartupFileAfterWatch(sourcePath, inputFile, recentCutoff)
		},
	)
}

// recheckStartupFileAfterWatch verifies one input file after watch setup.
func recheckStartupFileAfterWatch(
	sourcePath string,
	inputFile *bldr_manifest_builder.InputManifest_File,
	recentCutoff time.Time,
) error {
	// DirSuffix inputs always re-check directory listings.
	if inputFile.GetDirSuffix() != "" {
		return validateStartupFile(sourcePath, inputFile)
	}
	recorded := inputFile.GetIdentity()
	if recorded.SizeVT() == 0 {
		return errors.Errorf("startup file %q is missing cached identity", inputFile.GetPath())
	}

	// Fast-path skip when stat matches recorded size+mtime and predates validation.
	filePath := resolveStartupInputPath(sourcePath, inputFile.GetPath())
	info, err := os.Stat(filePath)
	if err != nil {
		return errors.Wrapf(err, "stat startup file %q", inputFile.GetPath())
	}
	if !info.IsDir() &&
		info.Size() >= 0 &&
		// #nosec G115 -- info.Size() is checked non-negative immediately above.
		uint64(info.Size()) == recorded.GetSizeBytes() &&
		info.ModTime().UnixNano() == recorded.GetModTimeUnixNano() &&
		info.ModTime().Before(recentCutoff) {
		return nil
	}
	return validateStartupFile(sourcePath, inputFile)
}

// validateStartupInputs validates typed non-file startup inputs.
func validateStartupInputs(
	controllerConfig *configset_proto.ControllerConfig,
	buildPolicy *bldr_manifest_build.BuildPolicy,
	inputManifest *bldr_manifest_builder.InputManifest,
) error {
	return validateStartupInputsWithControllerConfig(controllerConfig, buildPolicy, inputManifest, true)
}

// validateNestedStartupInputs validates child inputs whose effective config is
// derived from and covered by the validated parent controller config.
func validateNestedStartupInputs(inputManifest *bldr_manifest_builder.InputManifest) error {
	return validateStartupInputsWithControllerConfig(nil, nil, inputManifest, false)
}

// validateStartupInputsWithControllerConfig validates the startup input
// manifest against the controller config digest and cache format.
func validateStartupInputsWithControllerConfig(
	controllerConfig *configset_proto.ControllerConfig,
	buildPolicy *bldr_manifest_build.BuildPolicy,
	inputManifest *bldr_manifest_builder.InputManifest,
	validateControllerConfig bool,
) error {
	// Every recorded environment and controller input must still match.
	var controllerConfigDigest []byte
	var foundControllerConfigDigest bool
	var foundStartupCacheFormat bool
	for _, input := range inputManifest.GetStartupInputs() {
		switch input.GetKind() {
		case bldr_manifest_builder.InputManifest_StartupInputKind_ENV_VAR:
			if input.GetKey() == startupCacheFormatEnvKey {
				foundStartupCacheFormat = true
			}
			if os.Getenv(input.GetKey()) != input.GetStringValue() {
				return errors.Errorf("startup env %q changed", input.GetKey())
			}
		case bldr_manifest_builder.InputManifest_StartupInputKind_CONTROLLER_CONFIG_DIGEST:
			foundControllerConfigDigest = true
			if !validateControllerConfig {
				continue
			}
			if len(controllerConfigDigest) == 0 {
				digest, err := marshalStartupConfigDigest(controllerConfig, buildPolicy)
				if err != nil {
					return err
				}
				controllerConfigDigest = digest
			}
			if !bytes.Equal(controllerConfigDigest, input.GetBytesValue()) {
				return errors.New("builder controller config or build policy changed")
			}
		default:
			return errors.Errorf("unsupported startup input kind: %s", input.GetKind().String())
		}
	}

	// Missing validation metadata cannot authorize a cache hit.
	if !foundControllerConfigDigest {
		return errors.New("missing builder controller config digest")
	}
	if !foundStartupCacheFormat {
		return errors.New("missing startup cache format marker")
	}
	return nil
}

// newStartupCacheFormatInput builds the env startup input carrying the
// cache format version.
func newStartupCacheFormatInput() *bldr_manifest_builder.InputManifest_StartupInput {
	return bldr_manifest_builder.NewEnvStartupInput(
		startupCacheFormatEnvKey,
		os.Getenv(startupCacheFormatEnvKey),
	)
}

// missingInputError is an input manifest file that no longer exists.
type missingInputError struct {
	path string
}

// Error returns the error message.
func (e *missingInputError) Error() string {
	return "input file no longer exists: " + e.path
}

// captureFileIdentities captures file identities on all input manifest files.
// It returns a *missingInputError when an input no longer exists.
func captureFileIdentities(sourcePath string, inputManifest *bldr_manifest_builder.InputManifest) error {
	for _, inputFile := range inputManifest.GetFiles() {
		fileIdentity, err := inputFile.CaptureIdentity(
			resolveStartupInputPath(sourcePath, inputFile.GetPath()),
		)
		if os.IsNotExist(err) {
			return &missingInputError{path: inputFile.GetPath()}
		}
		if err != nil {
			return errors.Wrapf(err, "capture startup identity for %q", inputFile.GetPath())
		}
		inputFile.Identity = fileIdentity
	}
	return nil
}

// resolveStartupInputPath resolves manifest file paths relative to the source root.
// Bundler paths that escape and re-enter the root are rebased when the original
// path does not exist, while local replacement inputs keep their external path.
func resolveStartupInputPath(sourcePath, inputPath string) string {
	// Resolve ordinary paths directly beneath the source root.
	cleanPath := filepath.Clean(inputPath)
	filePath := filepath.Join(sourcePath, cleanPath)
	if strings.HasPrefix(cleanPath, "..") {
		if fileInfo, err := os.Stat(filePath); err == nil && !fileInfo.IsDir() {
			return filePath
		}
	}
	if !strings.HasPrefix(cleanPath, "..") {
		return filePath
	}

	// Rebase bundler paths that walk out of the source tree and then re-enter it.
	pathParts := strings.FieldsFunc(cleanPath, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	for i, part := range pathParts {
		if part == ".." {
			continue
		}
		candidate := filepath.Join(pathParts[i:]...)
		for _, basePath := range []string{sourcePath, filepath.Join(sourcePath, ".bldr")} {
			candidatePath := filepath.Join(basePath, candidate)
			fileInfo, err := os.Stat(candidatePath)
			if err != nil || fileInfo.IsDir() {
				continue
			}
			return candidatePath
		}
	}

	// Keep the original path when no rebased file exists.
	return filePath
}

// marshalStartupConfigDigest fingerprints compiler configuration and build policy.
func marshalStartupConfigDigest(
	controllerConfig *configset_proto.ControllerConfig,
	buildPolicy *bldr_manifest_build.BuildPolicy,
) ([]byte, error) {
	// Marshal each input into its binary form.
	var controllerConfigBin []byte
	if controllerConfig != nil {
		var err error
		controllerConfigBin, err = controllerConfig.MarshalVT()
		if err != nil {
			return nil, err
		}
	}
	var buildPolicyBin []byte
	if buildPolicy != nil {
		var err error
		buildPolicyBin, err = buildPolicy.MarshalVT()
		if err != nil {
			return nil, err
		}
	}

	// A fixed-width policy digest separates the two serialized inputs.
	policyDigest := sha256.Sum256(buildPolicyBin)
	digest := sha256.Sum256(append(controllerConfigBin, policyDigest[:]...))
	return digest[:], nil
}
