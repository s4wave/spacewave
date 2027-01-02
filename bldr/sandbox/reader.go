package bldr_sandbox

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/db/unixfs"
)

// readBudget tracks cumulative untrusted file and byte consumption while
// walking /out.
type readBudget struct {
	// limits holds the effective safety bounds for this ingestion.
	limits BundleLimits
	// totalBytes counts all regular file bytes read under dist and assets.
	totalBytes int64
	// totalFiles counts all regular files read under dist and assets.
	totalFiles int
	// totalDirs counts all directories visited under dist and assets.
	totalDirs int
}

// walkedFile holds one validated regular file read from /out/dist or /out/assets.
type walkedFile struct {
	// entry is the normalized SandboxBuildEntry metadata and SHA-256 digest.
	entry *SandboxBuildEntry
	// data holds the regular file bytes verified against entry.Sha256.
	data []byte
}

// ReadAndValidateBundle reads the untrusted /out UnixFS cursor produced by a
// sandboxed build, strictly validates every file, path, size, platform ID,
// manifest ID, entrypoint, and canonical SHA-256 digest, and returns a
// sanitized in-memory ValidatedBundle ready for trusted Worker commit.
func ReadAndValidateBundle(
	ctx context.Context,
	outCursor unixfs.FSCursor,
	expectedManifestID string,
	expectedPlatformID string,
	expectedBuildType string,
	limits BundleLimits,
) (*ValidatedBundle, error) {
	// Enforce effective safety bounds and require a live directory cursor.
	eff := limits.Effective()
	if outCursor == nil {
		return nil, errors.Wrap(ErrInvalidBundle, "output cursor is nil")
	}
	rootOps, err := outCursor.GetCursorOps(ctx)
	if err != nil {
		return nil, errors.Wrap(ErrInvalidBundle, err.Error())
	}
	if !rootOps.GetIsDirectory() || rootOps.GetIsSymlink() {
		return nil, errors.Wrap(ErrInvalidBundle, "output root is not a directory")
	}

	// Allow only the four canonical top-level names inside /out.
	topNames, err := listTopLevelNames(ctx, rootOps)
	if err != nil {
		return nil, err
	}
	hasBundle := false
	hasDist := false
	hasAssets := false
	for _, name := range topNames {
		switch name {
		case BundleFileName:
			hasBundle = true
		case LogFileName:
			if err := validateTopLevelLogFile(ctx, rootOps, eff.MaxLogBytes); err != nil {
				return nil, err
			}
		case DistDirName:
			hasDist = true
		case AssetsDirName:
			hasAssets = true
		default:
			return nil, errors.Wrapf(ErrUnexpectedOutput, "unexpected entry %q", name)
		}
	}
	if !hasBundle {
		return nil, errors.Wrapf(ErrInvalidBundle, "missing %s", BundleFileName)
	}

	// Read and unmarshal bundle.pb within its strict byte budget.
	bundleBytes, err := readCursorRegularFile(ctx, rootOps, BundleFileName, eff.MaxBundleBytes)
	if err != nil {
		return nil, errors.Wrap(err, "read bundle.pb")
	}
	bundle := &SandboxBuildBundle{}
	if err := bundle.UnmarshalVT(bundleBytes); err != nil {
		return nil, errors.Wrap(ErrInvalidBundle, err.Error())
	}
	if err := validateBundleHeader(bundle, expectedManifestID, expectedPlatformID, expectedBuildType); err != nil {
		return nil, err
	}

	// Walk /out/dist and /out/assets from the cursor and verify exact 1:1
	// parity with the bundle's declared entry tables.
	budget := &readBudget{limits: eff}
	distFiles, err := readValidatedTree(ctx, rootOps, DistDirName, hasDist, budget)
	if err != nil {
		return nil, errors.Wrap(err, "validate dist tree")
	}
	assetsFiles, err := readValidatedTree(ctx, rootOps, AssetsDirName, hasAssets, budget)
	if err != nil {
		return nil, errors.Wrap(err, "validate assets tree")
	}
	if err := verifyEntryTable(DistDirName, bundle.GetDistEntries(), distFiles); err != nil {
		return nil, err
	}
	if err := verifyEntryTable(AssetsDirName, bundle.GetAssetsEntries(), assetsFiles); err != nil {
		return nil, err
	}

	// Verify the declared entrypoint exists as a regular file inside dist.
	if ep := bundle.GetEntrypoint(); ep != "" {
		foundEntrypoint := false
		for _, f := range distFiles {
			if f.entry.GetPath() == ep {
				foundEntrypoint = true
				break
			}
		}
		if !foundEntrypoint {
			return nil, errors.Wrapf(ErrMissingEntrypoint, "%q", ep)
		}
	}

	// Recompute the canonical SHA-256 manifest digest and compare in constant time.
	expectedDigest := ComputeManifestDigest(bundle)
	gotDigest := bundle.GetManifestDigest()
	if len(gotDigest) != sha256.Size || subtle.ConstantTimeCompare(gotDigest, expectedDigest) != 1 {
		return nil, ErrDigestMismatch
	}

	// Validate the reported InputManifest and materialize verified dist/assets trees in memory.
	inputManifest, err := validateInputManifest(bundle.GetInputManifest(), eff.MaxArtifactFiles)
	if err != nil {
		return nil, errors.Wrap(err, "validate input_manifest")
	}
	distFS, err := buildMemFS(distFiles)
	if err != nil {
		return nil, errors.Wrap(err, "build validated dist filesystem")
	}
	assetsFS, err := buildMemFS(assetsFiles)
	if err != nil {
		return nil, errors.Wrap(err, "build validated assets filesystem")
	}

	// Assemble the sanitized ValidatedBundle for trusted Worker commit.
	builtManifest := bldr_manifest.NewManifest(bundle.GetManifestMeta().CloneVT(), bundle.GetEntrypoint())
	builtManifest.Deps = slices.Clone(bundle.GetDeps())
	builtManifest.WebPkgs = cloneWebPkgs(bundle.GetWebPkgs())
	return &ValidatedBundle{
		Bundle:         bundle,
		Manifest:       builtManifest,
		InputManifest:  inputManifest,
		DistFS:         distFS,
		AssetsFS:       assetsFS,
		ManifestDigest: slices.Clone(expectedDigest),
		Logs:           sanitizeLogs(bundle.GetLogs(), eff),
	}, nil
}

// listTopLevelNames lists and validates every entry name directly under /out.
func listTopLevelNames(ctx context.Context, rootOps unixfs.FSCursorOps) ([]string, error) {
	// Read and validate every top-level entry name under /out, rejecting
	// unexpected entries immediately so an untrusted directory cannot grow
	// unboundedly before validation.
	var names []string
	err := rootOps.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		// Reject malformed or unexpected top-level names immediately.
		name := ent.GetName()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
			return errors.Wrapf(ErrUnsafePath, "invalid top-level name %q", name)
		}
		switch name {
		case BundleFileName, LogFileName, DistDirName, AssetsDirName:
		default:
			return errors.Wrapf(ErrUnexpectedOutput, "unexpected entry %q", name)
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// validateTopLevelLogFile checks that /out/build.log is a regular file within
// maxBytes without symlinks.
func validateTopLevelLogFile(ctx context.Context, rootOps unixfs.FSCursorOps, maxBytes int64) error {
	// Look up build.log and release its cursor before returning.
	child, err := rootOps.Lookup(ctx, LogFileName)
	if err != nil {
		return err
	}
	defer child.Release()

	// Require a regular file within the configured log byte cap.
	ops, err := child.GetCursorOps(ctx)
	if err != nil {
		return err
	}
	if ops.GetIsSymlink() || !ops.GetIsFile() {
		return errors.Wrapf(ErrSymlinkNotAllowed, "%s must be a regular file", LogFileName)
	}
	size, err := ops.GetSize(ctx)
	if err != nil {
		return err
	}
	if maxBytes < 0 || size > uint64(maxBytes) {
		return errors.Wrapf(ErrLimitExceeded, "%s size %d exceeds %d", LogFileName, size, maxBytes)
	}
	return nil
}

// validateBundleHeader validates schema version, manifest identity, platform
// identity, entrypoint syntax, dependencies, and web_pkgs declarations.
func validateBundleHeader(
	bundle *SandboxBuildBundle,
	expectedManifestID string,
	expectedPlatformID string,
	expectedBuildType string,
) error {
	// Check schema version and required ManifestMeta fields.
	if bundle.GetFormatVersion() != BundleFormatVersion {
		return errors.Wrapf(ErrInvalidBundle, "unsupported format version %d", bundle.GetFormatVersion())
	}
	meta := bundle.GetManifestMeta()
	if meta == nil {
		return errors.Wrap(ErrInvalidBundle, "missing manifest_meta")
	}
	if err := meta.Validate(false); err != nil {
		return errors.Wrap(ErrInvalidBundle, err.Error())
	}

	// Validate build type and platform ID unconditionally and against requested targets.
	if err := bldr_manifest.BuildType(meta.GetBuildType()).Validate(false); err != nil {
		return errors.Wrap(ErrInvalidBundle, err.Error())
	}
	if expectedBuildType != "" && meta.GetBuildType() != expectedBuildType {
		return errors.Wrapf(ErrBuildTypeMismatch, "got %q, want %q", meta.GetBuildType(), expectedBuildType)
	}
	if meta.GetPlatformId() != bldr_platform.PlatformID_JS {
		if _, err := bldr_platform.ParseNativePlatform(meta.GetPlatformId()); err != nil {
			return errors.Wrapf(ErrPlatformMismatch, "invalid platform id %q: %v", meta.GetPlatformId(), err)
		}
	}
	if expectedManifestID != "" && meta.GetManifestId() != expectedManifestID {
		return errors.Wrapf(ErrManifestIDMismatch, "got %q, want %q", meta.GetManifestId(), expectedManifestID)
	}
	if expectedPlatformID != "" && meta.GetPlatformId() != expectedPlatformID {
		return errors.Wrapf(ErrPlatformMismatch, "got %q, want %q", meta.GetPlatformId(), expectedPlatformID)
	}

	// Validate entrypoint path safety and presence when no static web_pkgs exist.
	ep := bundle.GetEntrypoint()
	if ep == "" && len(bundle.GetWebPkgs()) == 0 {
		return errors.Wrap(ErrMissingEntrypoint, "bundle has neither entrypoint nor web_pkgs")
	}
	if ep != "" {
		if _, err := NormalizeRelativePath(ep); err != nil {
			return errors.Wrap(err, "entrypoint")
		}
	}

	// Validate declared dependencies and static web_pkgs paths.
	for i, dep := range bundle.GetDeps() {
		if err := bldr_manifest.ValidateManifestID(dep, false); err != nil {
			return errors.Wrapf(ErrInvalidBundle, "deps[%d]: %v", i, err)
		}
	}
	for i, wp := range bundle.GetWebPkgs() {
		if p := wp.GetPath(); p != "" && p != "." {
			if _, err := NormalizeRelativePath(p); err != nil {
				return errors.Wrapf(err, "web_pkgs[%d]", i)
			}
		}
	}
	return nil
}

// readValidatedTree walks one top-level artifact directory (dist or assets)
// from rootOps while enforcing symlink, path, depth, file count, and byte caps.
func readValidatedTree(
	ctx context.Context,
	rootOps unixfs.FSCursorOps,
	dirName string,
	present bool,
	budget *readBudget,
) ([]walkedFile, error) {
	// Return an empty file list when the optional directory is absent.
	if !present {
		return nil, nil
	}
	child, err := rootOps.Lookup(ctx, dirName)
	if err != nil {
		return nil, err
	}
	defer child.Release()

	// Walk the directory tree in sorted path order and reject non-directories.
	ops, err := child.GetCursorOps(ctx)
	if err != nil {
		return nil, err
	}
	if ops.GetIsSymlink() || !ops.GetIsDirectory() {
		return nil, errors.Wrapf(ErrSymlinkNotAllowed, "%s must be a directory", dirName)
	}
	var files []walkedFile
	if err := walkCursorDir(ctx, ops, "", 0, budget, &files); err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b walkedFile) int {
		return cmp.Compare(a.entry.GetPath(), b.entry.GetPath())
	})
	return files, nil
}

// walkCursorDir recursively reads regular files beneath dirOps, rejecting
// symlinks, special files, escaping names, and limit violations.
func walkCursorDir(
	ctx context.Context,
	dirOps unixfs.FSCursorOps,
	prefix string,
	depth int,
	budget *readBudget,
	out *[]walkedFile,
) error {
	// Check cancellation and directory nesting depth before listing children.
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > budget.limits.MaxPathDepth {
		return errors.Wrapf(ErrLimitExceeded, "path depth exceeds %d at %q", budget.limits.MaxPathDepth, prefix)
	}
	maxEntries := budget.limits.MaxArtifactFiles + budget.limits.MaxArtifactDirs
	var names []string
	err := dirOps.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		// Reject unsafe names and enforce the entry count cap during listing.
		name := ent.GetName()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
			return errors.Wrapf(ErrUnsafePath, "invalid entry name %q", name)
		}
		if len(names) >= maxEntries {
			return errors.Wrapf(ErrLimitExceeded, "directory entry count exceeds %d at %q", maxEntries, prefix)
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(names)

	// Visit each child in deterministic order and release its cursor promptly.
	for _, name := range names {
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		normRel, err := NormalizeRelativePath(rel)
		if err != nil {
			return err
		}
		if err := visitCursorChild(ctx, dirOps, name, normRel, depth, budget, out); err != nil {
			return err
		}
	}
	return nil
}

// visitCursorChild inspects one named entry under dirOps and either recurses
// into a directory or reads and hashes a regular file within budget.
func visitCursorChild(
	ctx context.Context,
	dirOps unixfs.FSCursorOps,
	name string,
	normRel string,
	depth int,
	budget *readBudget,
	out *[]walkedFile,
) error {
	// Look up the child cursor and ensure it is released before returning.
	child, err := dirOps.Lookup(ctx, name)
	if err != nil {
		return err
	}
	defer child.Release()
	ops, err := child.GetCursorOps(ctx)
	if err != nil {
		return err
	}
	if ops.GetIsSymlink() {
		return errors.Wrapf(ErrSymlinkNotAllowed, "symlink %q", normRel)
	}
	if ops.GetIsDirectory() {
		budget.totalDirs++
		if budget.totalDirs > budget.limits.MaxArtifactDirs {
			return errors.Wrapf(ErrLimitExceeded, "directory count exceeds %d", budget.limits.MaxArtifactDirs)
		}
		return walkCursorDir(ctx, ops, normRel, depth+1, budget, out)
	}
	if !ops.GetIsFile() {
		return errors.Wrapf(ErrSymlinkNotAllowed, "special file %q", normRel)
	}

	// Enforce total file count and byte budgets before reading file bytes.
	budget.totalFiles++
	if budget.totalFiles > budget.limits.MaxArtifactFiles {
		return errors.Wrapf(ErrLimitExceeded, "file count exceeds %d", budget.limits.MaxArtifactFiles)
	}
	size, err := ops.GetSize(ctx)
	if err != nil {
		return err
	}
	remaining := budget.limits.MaxArtifactBytes - budget.totalBytes
	if remaining < 0 || size > math.MaxInt64 || size > uint64(remaining) {
		return errors.Wrapf(ErrLimitExceeded, "artifact size exceeds %d bytes at %q", budget.limits.MaxArtifactBytes, normRel)
	}

	// Read the regular file bytes and advance the cumulative byte budget.
	data, err := readOpsAll(ctx, ops, int64(size))
	if err != nil {
		return err
	}
	budget.totalBytes += int64(len(data))

	// Normalize the file permissions and record its SHA-256 entry metadata.
	perm, err := ops.GetPermissions(ctx)
	if err != nil {
		return err
	}
	permBits := perm.Perm()
	if permBits == 0 {
		permBits = 0o644
	}
	*out = append(*out, walkedFile{
		entry: &SandboxBuildEntry{
			Path:   normRel,
			Mode:   uint32(permBits),
			Size:   uint64(len(data)),
			Sha256: EntryDigest(data),
		},
		data: data,
	})
	return nil
}

// readCursorRegularFile looks up a named regular file in dirOps and reads it
// up to maxBytes.
func readCursorRegularFile(ctx context.Context, dirOps unixfs.FSCursorOps, name string, maxBytes int64) ([]byte, error) {
	// Look up the file cursor and guarantee release on every exit path.
	child, err := dirOps.Lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	defer child.Release()

	// Reject symlinks, directories, and files exceeding maxBytes.
	ops, err := child.GetCursorOps(ctx)
	if err != nil {
		return nil, err
	}
	if ops.GetIsSymlink() || !ops.GetIsFile() {
		return nil, errors.Wrapf(ErrSymlinkNotAllowed, "%s must be a regular file", name)
	}
	size, err := ops.GetSize(ctx)
	if err != nil {
		return nil, err
	}
	if maxBytes < 0 || size > math.MaxInt64 || size > uint64(maxBytes) {
		return nil, errors.Wrapf(ErrLimitExceeded, "%s size %d exceeds %d", name, size, maxBytes)
	}
	return readOpsAll(ctx, ops, int64(size))
}

// readOpsAll reads exactly size bytes from a regular file cursor.
func readOpsAll(ctx context.Context, ops unixfs.FSCursorOps, size int64) ([]byte, error) {
	// Return nil immediately for zero-length files without allocating a buffer.
	if size <= 0 {
		return nil, nil
	}

	// Read sequentially until the full declared byte count is consumed.
	buf := make([]byte, size)
	var offset int64
	for offset < size {
		n, err := ops.ReadAt(ctx, offset, buf[offset:])
		if n > 0 {
			offset += n
		}
		if err != nil {
			if errors.Is(err, io.EOF) && offset == size {
				break
			}
			return nil, err
		}
		if n == 0 {
			return nil, io.ErrUnexpectedEOF
		}
	}
	return buf, nil
}

// verifyEntryTable enforces strict 1:1 agreement between the declared entries
// in bundle.pb and the actual regular files walked from /out.
func verifyEntryTable(treeName string, declared []*SandboxBuildEntry, walked []walkedFile) error {
	// Require identical counts before comparing entries in canonical sorted order.
	if len(declared) != len(walked) {
		return errors.Wrapf(ErrInvalidBundle, "%s entry count mismatch: bundle has %d, directory has %d", treeName, len(declared), len(walked))
	}

	// Verify path normalization, byte length, mode bits, and SHA-256 digest per entry.
	for i, want := range declared {
		got := walked[i].entry
		normPath, err := NormalizeRelativePath(want.GetPath())
		if err != nil {
			return errors.Wrapf(err, "%s[%d]", treeName, i)
		}
		if normPath != got.GetPath() {
			return errors.Wrapf(ErrInvalidBundle, "%s[%d] path mismatch: bundle %q vs directory %q", treeName, i, normPath, got.GetPath())
		}
		if want.GetSize() != got.GetSize() {
			return errors.Wrapf(ErrInvalidBundle, "%s %q size mismatch: bundle %d vs directory %d", treeName, normPath, want.GetSize(), got.GetSize())
		}
		if want.GetMode()&0o777 != want.GetMode() {
			return errors.Wrapf(ErrInvalidBundle, "%s %q mode %o has disallowed bits", treeName, normPath, want.GetMode())
		}
		if want.GetMode() != got.GetMode() {
			return errors.Wrapf(ErrInvalidBundle, "%s %q mode mismatch: bundle %o vs directory %o", treeName, normPath, want.GetMode(), got.GetMode())
		}
		if len(want.GetSha256()) != sha256.Size || !bytes.Equal(want.GetSha256(), got.GetSha256()) {
			return errors.Wrapf(ErrDigestMismatch, "%s %q sha256 mismatch", treeName, normPath)
		}
	}
	return nil
}

// buildMemFS constructs a clean in-memory billy.Filesystem holding only the
// validated regular files.
func buildMemFS(files []walkedFile) (billy.Filesystem, error) {
	// Populate each validated regular file with masked permission bits.
	mfs := memfs.New()
	for _, wf := range files {
		rel := wf.entry.GetPath()
		if dir := path.Dir(rel); dir != "." && dir != "" {
			if err := mfs.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		perm := fs.FileMode(wf.entry.GetMode()) & 0o777
		if perm == 0 {
			perm = 0o644
		}
		f, err := mfs.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(wf.data); err != nil {
			_ = f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	return mfs, nil
}

// validateInputManifest validates and clones an untrusted InputManifest
// reported by the sandbox, rejecting unsafe file paths, unknown startup input
// kinds, empty keys, duplicates, and entry counts exceeding maxEntries.
func validateInputManifest(in *bldr_manifest_builder.InputManifest, maxEntries int) (*bldr_manifest_builder.InputManifest, error) {
	// Accept an omitted InputManifest without error.
	if in == nil {
		return nil, nil
	}
	if len(in.GetFiles())+len(in.GetStartupInputs()) > maxEntries {
		return nil, errors.Wrapf(ErrLimitExceeded, "input_manifest entry count exceeds %d", maxEntries)
	}

	// Validate each reported source file path against traversal and duplicates.
	out := &bldr_manifest_builder.InputManifest{
		Metadata:      slices.Clone(in.GetMetadata()),
		Files:         make([]*bldr_manifest_builder.InputManifest_File, 0, len(in.GetFiles())),
		StartupInputs: make([]*bldr_manifest_builder.InputManifest_StartupInput, 0, len(in.GetStartupInputs())),
	}
	seenFiles := make(map[string]struct{}, len(in.GetFiles()))
	for i, f := range in.GetFiles() {
		if f == nil {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest files[%d] is nil", i)
		}
		normPath, err := NormalizeRelativePath(f.GetPath())
		if err != nil {
			return nil, errors.Wrapf(err, "input_manifest files[%d]", i)
		}
		if _, dup := seenFiles[normPath]; dup {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest duplicate file %q", normPath)
		}
		seenFiles[normPath] = struct{}{}
		cloned := f.CloneVT()
		cloned.Path = normPath
		out.Files = append(out.Files, cloned)
	}

	// Validate startup inputs against unknown kinds, empty keys, and duplicates.
	type startupKey struct {
		kind bldr_manifest_builder.InputManifest_StartupInputKind
		key  string
	}
	seenStartup := make(map[startupKey]struct{}, len(in.GetStartupInputs()))
	for i, si := range in.GetStartupInputs() {
		if si == nil {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest startup_inputs[%d] is nil", i)
		}
		if si.GetKind() == bldr_manifest_builder.InputManifest_StartupInputKind_UNKNOWN {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest startup_inputs[%d] has unknown kind", i)
		}
		if si.GetKey() == "" {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest startup_inputs[%d] has empty key", i)
		}
		k := startupKey{kind: si.GetKind(), key: si.GetKey()}
		if _, dup := seenStartup[k]; dup {
			return nil, errors.Wrapf(ErrInvalidBundle, "input_manifest duplicate startup input %s:%q", si.GetKind().String(), si.GetKey())
		}
		seenStartup[k] = struct{}{}
		out.StartupInputs = append(out.StartupInputs, si.CloneVT())
	}

	// Run the canonical InputManifest validator before returning to the Worker.
	if err := out.Validate(); err != nil {
		return nil, errors.Wrap(ErrInvalidBundle, err.Error())
	}
	return out, nil
}
